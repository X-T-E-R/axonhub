package biz

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"entgo.io/ent/dialect"

	"github.com/google/uuid"
	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/metrics"
	"github.com/looplj/axonhub/internal/pkg/chunkbuffer"
	"github.com/looplj/axonhub/internal/server/cluster"
)

func NewRequestServiceWithObservationWriter(client *ent.Client, system *SystemService, usage *UsageLogService, storage *DataStorageService, live *LiveStreamRegistry, bodyWriter *ManagedRequestBodyWriter, writer *ForwardingObservationWriter) *RequestService {
	s := NewRequestServiceWithManagedRequestBodyWriter(client, system, usage, storage, live, bodyWriter)
	s.ObservationWriter = writer
	system.observationWriter = writer
	writer.system = system
	writer.payloadLane.system = system
	writer.primary = observationPrimaryClient(client)
	writer.node = usage.ChannelService.node
	writer.usageService = usage
	writer.payloadLane.primary = writer.primary
	return s
}

func NewQuotaServiceWithObservationWriter(client *ent.Client, system *SystemService, writer *ForwardingObservationWriter) *QuotaService {
	s := NewQuotaService(observationPrimaryClient(client), system)
	s.observation = writer
	return s
}

// This view routes nonce recovery and accounting snapshots to the write database.
// It does not own or close the shared driver.
func observationPrimaryClient(client *ent.Client) *ent.Client {
	if router, ok := client.Driver().(interface{ PrimaryDriver() dialect.Driver }); ok {
		return ent.NewClient(ent.Driver(router.PrimaryDriver()))
	}
	return client
}

func (s *RequestService) ForwardingObservationContext(ctx context.Context) context.Context {
	if s.ObservationWriter == nil {
		return ctx
	}
	return s.ObservationWriter.WithScope(ctx)
}

// CompactAccountingBypassMetadata reports whether thread/trace middlewares may
// skip remote PG row creation for this request.
func (s *TraceService) CompactAccountingBypassMetadata(ctx context.Context) bool {
	if s == nil || s.requestService == nil || s.requestService.ObservationWriter == nil {
		return false
	}
	return s.requestService.ObservationWriter.CompactAccountingActiveForContext(ctx)
}

func (s *ThreadService) CompactAccountingBypassMetadata(ctx context.Context) bool {
	if s == nil || s.traceService == nil {
		return false
	}
	return s.traceService.CompactAccountingBypassMetadata(ctx)
}

// SubmitRawHTTPMetadata queues raw request inventory without inventing usage.
func (w *ForwardingObservationWriter) SubmitRawHTTPMetadata(ctx context.Context, size int64, persist func(context.Context) error) error {
	ctx = w.WithScope(ctx)
	defer EndForwardingObservation(ctx)
	return observationFromContext(ctx).submitMetadata(ctx, size, persist)
}

// SetCompactAccountingService attaches the local SQLite outbox & syncer service.
func (w *ForwardingObservationWriter) SetCompactAccountingService(compact *CompactAccountingService) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.compact = compact
	w.mu.Unlock()
}

// CompactAccountingActiveForContext reports whether w has an active compact
// accounting outbox and ctx belongs to an eligible non-quota API request.
func (w *ForwardingObservationWriter) CompactAccountingActiveForContext(ctx context.Context) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	compact := w.compact
	w.mu.Unlock()
	return compact != nil && compact.Active() && CompactAccountingEligibleContext(ctx)
}

func (s *TraceService) ForwardingObservationContext(ctx context.Context) context.Context {
	// Legacy standalone trace readers can be constructed without request services.
	if s.requestService == nil {
		return ctx
	}
	return s.requestService.ForwardingObservationContext(ctx)
}

func (s *ThreadService) ForwardingObservationContext(ctx context.Context) context.Context {
	return s.traceService.ForwardingObservationContext(ctx)
}

// ForwardingObservationWriter serializes optional persistence independently of
// transport lifetimes. Queue accounting includes running work, not just queued
// work, so a blocked database cannot turn the queue into unbounded retention.
type ForwardingObservationWriter struct {
	config         ManagedRequestBodyWriterConfig
	mu             sync.Mutex
	jobs           chan observationJob
	bytes          int64
	items          int
	optionalItems  int
	optionalBytes  int64
	started        bool
	stopping       bool
	idle           chan struct{}
	done           chan struct{}
	ctx            context.Context
	cancel         context.CancelFunc
	nextID         atomic.Int64
	policy         atomic.Pointer[StoragePolicy]
	system         *SystemService
	primary        *ent.Client
	pendingRecords map[*observationPendingUsage]struct{}
	scopes         map[*observationScope]struct{}
	payloadLane    *ForwardingObservationWriter
	payloadOnly    bool
	node           cluster.Config
	usageService   *UsageLogService
	compact        *CompactAccountingService
}

type observationJob struct {
	ctx           context.Context
	kind          string
	taskIdentity  bool
	bytes         int64
	run           func(context.Context) error
	usage         *observationPendingUsage
	optionalItems int
	optionalBytes int64
}

type (
	observationContextKey         struct{}
	observationPolicyContextKey   struct{}
	observationPersistenceKey     struct{}
	observationPersistenceContext struct {
		writer   *ForwardingObservationWriter
		finished <-chan struct{}
	}
)

const (
	observationUsageReservationBytes    int64 = 8192
	observationTerminalReservationBytes int64 = 16384
)

var (
	errObservationParentUnavailable = errors.New("observation parent was not admitted")
	errObservationQueueUnavailable  = errors.New("forwarding observation queue unavailable or full")
)

// An observation scope owns its local-to-database ID map. Only the single
// persistence worker accesses ids; forwarding entities are never mutated by it.
type observationScope struct {
	writer            *ForwardingObservationWriter
	parent            *observationScope // Immutable transport association IDs, on the same FIFO worker.
	ids               map[int]int
	reservedCore      int
	reservedTerminal  int
	terminalCredits   map[int]bool
	executionChannels map[int]*Channel
	reservedUsage     bool
	taskIdentity      bool
	usageSubmitted    bool
	usageID           string
	usageCaptureMu    sync.Mutex
	compactOnly       bool
	compactDegraded   error
	compactRelease    func()
	lastUsageErr      error
	retained          int
	endRequested      bool
	ended             bool
	liveMu            sync.Mutex
	liveClosed        bool
	liveBindings      map[int]func(int) func()
	liveCleanup       []func()
	boundIDs          sync.Map
}

func NewForwardingObservationWriter(config ManagedRequestBodyWriterConfig) *ForwardingObservationWriter {
	payloadConfig := config
	// A forwarding scope normally reserves five lifecycle jobs before dispatch.
	// Under pressure the accounting credit can be admitted without history.
	if config.MaxItems <= 0 {
		config.MaxItems = 256
	}
	w := newForwardingObservationLane(config)
	w.payloadLane = newForwardingObservationLane(payloadConfig)
	w.payloadLane.payloadOnly = true
	return w
}

func newForwardingObservationLane(config ManagedRequestBodyWriterConfig) *ForwardingObservationWriter {
	config = config.withDefaults()
	idle := make(chan struct{})
	close(idle)
	return &ForwardingObservationWriter{config: config, jobs: make(chan observationJob, config.MaxItems), idle: idle, done: make(chan struct{}), pendingRecords: make(map[*observationPendingUsage]struct{}), scopes: make(map[*observationScope]struct{})}
}

func (w *ForwardingObservationWriter) Start(ctx context.Context) error {
	if w.primary != nil {
		ctx = ent.NewContext(ctx, w.primary)
	}
	if !w.payloadOnly && w.system != nil {
		policyCtx, cancel := context.WithTimeout(ctx, w.config.AttemptTimeout)
		_, err := w.refreshCapturePolicy(authz.WithSystemBypass(policyCtx, "forwarding-observation-startup"))
		cancel()
		if err != nil {
			log.Warn(ctx, "Forwarding observation starts without optional capture policy", log.Cause(err))
		}
	}
	if w.node.Enabled {
		if err := w.recoverPendingUsage(authz.WithSystemBypass(ctx, "cluster-accounting-recovery")); err != nil {
			return err
		}
	}
	if w.payloadLane != nil {
		if err := w.payloadLane.Start(context.Background()); err != nil {
			return err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started {
		return nil
	}
	if w.stopping {
		return errors.New("observation writer stopped")
	}
	w.started = true
	w.ctx, w.cancel = context.WithCancel(context.Background())
	go func() {
		defer close(w.done)
		defer w.abandonPending()
		defer func() {
			if p := recover(); p != nil {
				log.Error(context.Background(), "Observation worker panicked", log.Any("panic", p))
			}
		}()
		for {
			select {
			case <-w.ctx.Done():
				return
			case job := <-w.jobs:
				w.run(job)
			}
		}
	}()
	return nil
}

func (w *ForwardingObservationWriter) abandonPending() {
	var abandoned []*observationScope
	var compactReleases []func()
	defer func() {
		for _, release := range compactReleases {
			release()
		}
		for _, scope := range abandoned {
			scope.closeLive()
		}
	}()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopping = true
	for scope := range w.scopes {
		scope.ended = true
		abandoned = append(abandoned, scope)
		if scope.compactRelease != nil {
			compactReleases = append(compactReleases, scope.compactRelease)
			scope.compactRelease = nil
		}
		reserved := scope.reservedCore
		reservedBytes := int64(reserved) * 4096
		if scope.reservedUsage {
			reserved++
			reservedBytes += observationUsageReservationBytes
		}
		terminals := scope.reservedTerminal + len(scope.terminalCredits)
		reserved += terminals
		reservedBytes += int64(terminals) * observationTerminalReservationBytes
		w.items -= reserved
		w.bytes -= reservedBytes
		scope.reservedCore = 0
		scope.reservedUsage = false
		scope.reservedTerminal = 0
		clear(scope.terminalCredits)
		delete(w.scopes, scope)
	}
	for {
		select {
		case job := <-w.jobs:
			w.items--
			delete(w.pendingRecords, job.usage)
			w.bytes -= job.bytes
			w.optionalItems -= job.optionalItems
			w.optionalBytes -= job.optionalBytes
			metrics.RecordManagedObservabilityFailure(context.Background(), "forwarding_observation", "shutdown_abandoned")
		default:
			select {
			case <-w.idle:
			default:
				if w.items == 0 {
					close(w.idle)
				}
			}
			return
		}
	}
}

func (w *ForwardingObservationWriter) refreshCapturePolicy(ctx context.Context) (*StoragePolicy, error) {
	policy, err := w.system.StoragePolicyFresh(ctx)
	if err != nil {
		// Stop borrowing new payloads while capture policy is unknown. Retain
		// last verified capacity settings for accounting, not body permission.
		policy = storagePolicyWithoutCapture(w.policy.Load())
	}
	w.policy.Store(policy)
	return policy, err
}

func (w *ForwardingObservationWriter) run(job observationJob) {
	defer func() {
		w.mu.Lock()
		w.items--
		delete(w.pendingRecords, job.usage)
		w.bytes -= job.bytes
		w.optionalItems -= job.optionalItems
		w.optionalBytes -= job.optionalBytes
		if w.items == 0 {
			close(w.idle)
		}
		w.mu.Unlock()
	}()
	for attempt := 1; w.ctx.Err() == nil; attempt++ {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(job.ctx), w.config.AttemptTimeout)
		stop := context.AfterFunc(w.ctx, cancel)
		ctx = authz.WithSystemBypass(ctx, "forwarding-observation")
		ctx = context.WithValue(ctx, observationPolicyContextKey{}, (*StoragePolicy)(nil))
		var err error
		// Only optional evidence needs a fresh capture decision. Frozen usage
		// uses the verified capacity snapshot, never an extra remote policy read
		// before its atomic handoff. Quota remains an independent authoritative read.
		if job.kind == "usage" {
			ctx = context.WithValue(ctx, observationPolicyContextKey{}, w.policy.Load())
		} else if w.system != nil {
			policy, policyErr := w.refreshCapturePolicy(ctx)
			ctx = context.WithValue(ctx, observationPolicyContextKey{}, policy)
			if job.taskIdentity && policyErr != nil {
				log.Warn(ctx, "Omitting optional capture for video task identity", log.Cause(policyErr))
				// The optional query may have spent its whole attempt budget.
				// Persist task identity with capture off and a live context.
				stop()
				cancel()
				ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), w.config.AttemptTimeout)
				stop = context.AfterFunc(w.ctx, cancel)
			} else {
				err = policyErr
			}
		}
		finished := make(chan struct{})
		if !w.payloadOnly {
			ctx = context.WithValue(ctx, observationPersistenceKey{}, observationPersistenceContext{writer: w, finished: finished})
		}
		if err == nil {
			err = job.run(ctx)
		}
		close(finished)
		stop()
		if err != nil {
			metrics.RecordManagedObservabilityFailure(context.Background(), "forwarding_observation", "write_failed")
			log.Warn(ctx, "Forwarding observation persistence failed", log.String("job_kind", job.kind), log.Int("attempt", attempt), log.Cause(err))
		}
		cancel()
		if err == nil || (job.kind != "usage" && errors.Is(err, errObservationParentUnavailable)) {
			return
		}
		// An external write that already finished only retains a compact result
		// patch on the independent payload lane; it never owns the core FIFO.
		resultPending := w.payloadOnly && errors.Is(err, errObservationCompletionPending)
		if job.kind != "usage" && !job.taskIdentity && attempt >= w.config.MaxAttempts && !resultPending {
			metrics.RecordManagedObservabilityFailure(context.Background(), "forwarding_observation", "retry_exhausted")
			return
		}
		// The core lane retains required usage and task identity until commit
		// or shutdown, but optional metadata cannot monopolize that FIFO.
		timer := time.NewTimer(w.config.AttemptTimeout)
		select {
		case <-timer.C:
		case <-w.ctx.Done():
			timer.Stop()
			return
		}
	}
}

func (w *ForwardingObservationWriter) Stop(ctx context.Context) (err error) {
	if w.payloadLane != nil {
		defer func() { err = errors.Join(err, w.payloadLane.Stop(ctx)) }()
		// Payload completion patches return to the core FIFO. Drain both lanes
		// before closing core admission; otherwise healthy payloads lose markers.
		_ = w.Wait(ctx)
	}
	w.mu.Lock()
	w.stopping = true
	started, idle := w.started, w.idle
	w.mu.Unlock()
	if !started {
		return nil
	}
	select {
	case <-idle:
	case <-ctx.Done():
	}
	w.cancel()
	select {
	case <-w.done:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *ForwardingObservationWriter) WithScope(ctx context.Context) context.Context {
	if observationFromContext(ctx) != nil {
		return ctx
	}
	scope := &observationScope{writer: w, ids: make(map[int]int), terminalCredits: make(map[int]bool), usageID: uuid.NewString()}
	w.mu.Lock()
	reservationBytes := 2*4096 + observationUsageReservationBytes + 2*observationTerminalReservationBytes
	if w.started && !w.stopping && w.items+1 <= w.config.MaxItems && w.bytes+observationUsageReservationBytes <= int64(w.config.MaxBytesMiB)<<20 {
		if w.items == 0 {
			w.idle = make(chan struct{})
		}
		// Accounting admission is independent of the four optional lifecycle
		// credits. Failure to capture history must not consume its last slot.
		slots, bytes := 1, observationUsageReservationBytes
		if w.items+5 <= w.config.MaxItems && w.bytes+reservationBytes <= int64(w.config.MaxBytesMiB)<<20 {
			slots, bytes = 5, reservationBytes
			scope.reservedCore = 2
			scope.reservedTerminal = 2
		}
		w.items += slots
		w.bytes += bytes
		scope.reservedUsage = true
		w.scopes[scope] = struct{}{}
	}
	w.mu.Unlock()
	return context.WithValue(ctx, observationContextKey{}, scope)
}

// NewForwardingObservationScope gives one generation of a long-lived transport
// its own admission, usage deduplication and terminal lifecycle. The transport's
// metadata scope must be ended once thread/trace preparation is complete. Its
// pending association IDs remain resolvable on the same persistence FIFO; sibling
// generations never share their request/execution ID maps or lifecycle state.
// Without an inherited writer, the orchestrator establishes its usual scope.
func NewForwardingObservationScope(ctx context.Context) context.Context {
	parent := observationFromContext(ctx)
	if parent == nil {
		return ctx
	}
	ctx = parent.writer.WithScope(context.WithValue(ctx, observationContextKey{}, (*observationScope)(nil)))
	observationFromContext(ctx).parent = parent
	return ctx
}

func observationFromContext(ctx context.Context) *observationScope {
	scope, _ := ctx.Value(observationContextKey{}).(*observationScope)
	return scope
}

// Async task correlation is business state, not optional request history.
func (s *observationScope) admitTaskIdentity() bool {
	s.writer.mu.Lock()
	defer s.writer.mu.Unlock()
	if s.reservedCore < 2 || s.reservedTerminal < 2 {
		return false
	}
	s.taskIdentity = true
	return true
}

func (s *observationScope) newID() int { return -int(s.writer.nextID.Add(1)) }

func (s *observationScope) executionChannel(id int, channel *Channel) *Channel {
	if channel != nil {
		return channel
	}
	s.writer.mu.Lock()
	defer s.writer.mu.Unlock()
	return s.executionChannels[id]
}

func (s *observationScope) bindID(id, actual int) {
	s.ids[id] = actual
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	s.boundIDs.Store(id, actual)
	if bind := s.liveBindings[id]; bind != nil && !s.liveClosed {
		s.liveCleanup = append(s.liveCleanup, bind(actual))
		delete(s.liveBindings, id)
	}
}

func BindLiveObservation(ctx context.Context, localID int, registry *LiveStreamRegistry, buffer *chunkbuffer.Buffer, execution bool) {
	s := observationFromContext(ctx)
	if s == nil || localID >= 0 || buffer == nil {
		return
	}
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if s.liveClosed {
		return
	}
	bind := func(actual int) func() {
		if execution {
			registry.RegisterExecution(actual, buffer)
			return func() { registry.UnregisterExecution(actual) }
		}
		registry.RegisterRequest(actual, buffer)
		return func() { registry.UnregisterRequest(actual) }
	}
	if actual, ok := s.boundIDs.Load(localID); ok {
		actualID := actual.(int) //nolint:forcetypeassert // bindID stores only integer IDs in boundIDs.
		s.liveCleanup = append(s.liveCleanup, bind(actualID))
	} else {
		if s.liveBindings == nil {
			s.liveBindings = make(map[int]func(int) func())
		}
		s.liveBindings[localID] = bind
	}
}

func (s *observationScope) resolve(id int) (int, error) {
	if id >= 0 {
		return id, nil
	}
	if actual := s.ids[id]; actual != 0 {
		return actual, nil
	}
	if s.parent != nil {
		return s.parent.resolve(id)
	}
	return 0, errObservationParentUnavailable
}

func (s *observationScope) submit(ctx context.Context, byteLength int64, run func(context.Context) error, freeze ...func()) error {
	return s.submitJob(ctx, byteLength, 0, "", 0, run, freeze...)
}

func (s *observationScope) submitMetadata(ctx context.Context, byteLength int64, run func(context.Context) error) error {
	return s.submitJob(ctx, byteLength, 0, "metadata", 0, run)
}

func (s *observationScope) submitCore(ctx context.Context, id int, byteLength int64, run func(context.Context) error, freeze ...func()) error {
	return s.submitJob(ctx, byteLength, 0, "core", id, run, freeze...)
}

func (s *observationScope) submitCorePayload(ctx context.Context, id int, byteLength, optionalBytes int64, compact func() int64, run func(context.Context) error, freeze func()) error {
	if err := s.submitJob(ctx, byteLength, optionalBytes, "core", id, run, freeze); err == nil {
		return nil
	}
	byteLength = compact()
	if info := observationBodyInfoFromContext(ctx); info != nil {
		copy := *info
		copy.Unavailable = !copy.Omitted
		ctx = withObservationBodyInfo(ctx, &copy)
	}
	return s.submitCore(ctx, id, byteLength, run)
}

func (s *observationScope) submitUsage(ctx context.Context, byteLength int64, run func(context.Context) error) error {
	return s.submitJob(ctx, byteLength, 0, "usage", 0, run)
}

func (s *observationScope) submitTerminal(ctx context.Context, id int, byteLength int64, run func(context.Context) error) error {
	return s.submitJob(ctx, byteLength, 0, "terminal", id, run)
}

// Failed admission has not published the callback. Compact only optional bytes
// at that boundary, then consume the terminal credit reserved with the core.
func (s *observationScope) submitTerminalPayload(ctx context.Context, id int, byteLength, optionalBytes int64, compact func() int64, run func(context.Context) error, freeze ...func()) error {
	if err := s.submitJob(ctx, byteLength, optionalBytes, "terminal", id, run, freeze...); err == nil {
		return nil
	}
	byteLength = compact()
	if info := observationResponseBodyInfoFromContext(ctx); info != nil {
		copy := *info
		copy.Unavailable = !copy.Omitted
		ctx = withObservationResponseBodyInfo(ctx, &copy)
	}
	return s.submitTerminal(ctx, id, byteLength, run)
}

func (s *observationScope) submitJob(ctx context.Context, byteLength, optionalBytes int64, kind string, id int, run func(context.Context) error, freeze ...func()) error {
	w := s.writer
	// Only the request-creation core snapshot needs routing profiles. In
	// particular, reserved terminal/usage credits must not carry them again.
	if kind != "core" {
		ctx = context.WithValue(ctx, requestObservationProfilesKey{}, false)
	}
	ctx = detachedObservationContext(ctx)
	if w.primary != nil {
		ctx = ent.NewContext(ctx, w.primary)
	}
	byteLength += observationContextBytes(ctx)
	// Fixed metadata/closure overhead is charged even for empty payloads.
	byteLength += 4096
	w.mu.Lock()
	core, usage, terminal := kind == "core", kind == "usage", kind == "terminal"
	reserved := core && s.reservedCore > 0 || usage && s.reservedUsage || terminal && s.terminalCredits[id]
	additionalItems, additionalBytes := 1, byteLength
	if reserved {
		additionalItems = 0
		additionalBytes -= 4096
		if usage {
			additionalBytes -= observationUsageReservationBytes - 4096
		}
		if terminal {
			additionalBytes -= observationTerminalReservationBytes - 4096
		}
	}
	if core && !reserved {
		additionalItems++
		additionalBytes += observationTerminalReservationBytes
	}
	if usage && s.usageSubmitted {
		w.mu.Unlock()
		return nil
	}
	optionalItems := 0
	if w.payloadOnly {
		optionalBytes = 0
	} else if kind == "" {
		optionalItems = 1
		optionalBytes = byteLength
	}
	// Lifecycle callers identify actual optional bodies/headers/audio. Routing
	// profiles and other required metadata remain subject to the total bound,
	// never the optional pool, regardless of their size.
	// The default keeps the original 64 optional jobs, with 192 slots left
	// for five-credit lifecycles and their compact metadata patches.
	optionalFull := optionalItems > 0 && w.optionalItems+optionalItems > max(1, w.config.MaxItems/4) || optionalBytes > 0 && w.optionalBytes+optionalBytes > w.optionalByteLimit()
	if !w.started || w.stopping || s.ended || optionalFull || w.items+additionalItems > w.config.MaxItems || byteLength > int64(w.config.MaxBytesMiB)<<20 || w.bytes+additionalBytes > int64(w.config.MaxBytesMiB)<<20 {
		w.mu.Unlock()
		metrics.RecordManagedObservabilityAdmissionSkippedComponent(context.Background(), "async_capacity", "forwarding_observation")
		return errObservationQueueUnavailable
	}
	if w.items == 0 {
		w.idle = make(chan struct{})
	}
	w.items += additionalItems
	w.bytes += additionalBytes
	w.optionalItems += optionalItems
	w.optionalBytes += optionalBytes
	if reserved && core {
		s.reservedCore--
		s.reservedTerminal--
	}
	if core {
		s.terminalCredits[id] = true
		// A scope initially rejected at capacity can admit a core later. Stop
		// must also own the terminal credit allocated by that late admission.
		w.scopes[s] = struct{}{}
	}
	if terminal && reserved {
		delete(s.terminalCredits, id)
	}
	if reserved && usage {
		s.reservedUsage = false
	}
	usageKey := 0
	var pending *observationPendingUsage
	if usage {
		s.usageSubmitted = true
		pending, _ = ctx.Value(observationPendingUsageKey{}).(*observationPendingUsage)
		if key, ok := contexts.GetAPIKey(ctx); ok && key != nil {
			usageKey = key.ID
		}
		if pending == nil {
			pending = &observationPendingUsage{apiKeyID: usageKey, createdAt: time.Now().UTC()}
		}
		w.pendingRecords[pending] = struct{}{}
	}
	w.mu.Unlock()

	// The in-flight job now owns one item and byteLength bytes independently of
	// the scope's remaining credits. End/Stop may reclaim credits or queued jobs,
	// but only this owner can release an unpublished capture, after freezing ends.
	published := false
	defer func() {
		if !published {
			w.mu.Lock()
			w.items--
			w.bytes -= byteLength
			w.optionalItems -= optionalItems
			w.optionalBytes -= optionalBytes
			delete(w.pendingRecords, pending)
			if w.items == 0 {
				close(w.idle)
			}
			w.mu.Unlock()
		}
	}()
	for _, capture := range freeze {
		capture()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopping || s.ended {
		return errObservationQueueUnavailable
	}
	// Remove only the submission marker; keep captured authorization/project
	// values. The callback must invoke synchronous service methods on this context.
	ctx = context.WithValue(context.WithoutCancel(ctx), observationContextKey{}, (*observationScope)(nil))
	taskIdentity := s.taskIdentity && (core || terminal || kind == "metadata")
	w.jobs <- observationJob{ctx: ctx, kind: kind, taskIdentity: taskIdentity, bytes: byteLength, run: run, usage: pending, optionalItems: optionalItems, optionalBytes: optionalBytes}
	published = true
	return nil
}

func (w *ForwardingObservationWriter) optionalByteLimit() int64 {
	limit := int64(w.config.MaxBytesMiB) << 20
	// A five-slot scope reserves two core jobs, usage, and two terminals.
	// Keep that metadata allowance per group of slots (rounding up), capped
	// at a quarter of small byte budgets. The existing total bound still holds.
	scopes := (int64(w.config.MaxItems) + 4) / 5
	reservationBytes := 2*4096 + observationUsageReservationBytes + 2*observationTerminalReservationBytes
	return limit - min(limit/4, scopes*reservationBytes)
}

// RetainForwardingObservation keeps admission and live bindings available to an
// asynchronous owner after the HTTP handler ends. Acquire before launching the
// goroutine; release after its final persistence submissions. It does not wait
// for the writer or reserve additional queue capacity.
func RetainForwardingObservation(ctx context.Context) func() {
	s := observationFromContext(ctx)
	if s == nil {
		return func() {}
	}
	w := s.writer
	w.mu.Lock()
	if s.ended || w.stopping {
		w.mu.Unlock()
		return func() {}
	}
	s.retained++
	w.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			w.mu.Lock()
			s.retained--
			end := s.endRequested && s.retained == 0
			w.mu.Unlock()
			if end {
				s.end()
			}
		})
	}
}

func (s *observationScope) closeLive() {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if !s.liveClosed {
		s.liveClosed = true
		for _, cleanup := range s.liveCleanup {
			cleanup()
		}
		s.liveCleanup = nil
		s.liveBindings = nil
	}
}

func EndForwardingObservation(ctx context.Context) {
	if s := observationFromContext(ctx); s != nil {
		s.end()
	}
}

func (s *observationScope) end() {
	w := s.writer
	w.mu.Lock()
	s.endRequested = true
	if s.ended || s.retained != 0 {
		w.mu.Unlock()
		return
	}
	s.ended = true
	delete(w.scopes, s)
	compactRelease := s.compactRelease
	s.compactRelease = nil
	release := s.reservedCore
	releaseBytes := int64(release) * 4096
	if s.reservedUsage {
		release++
		releaseBytes += observationUsageReservationBytes
	}
	terminals := s.reservedTerminal + len(s.terminalCredits)
	release += terminals
	releaseBytes += int64(terminals) * observationTerminalReservationBytes
	s.reservedCore = 0
	s.reservedTerminal = 0
	clear(s.terminalCredits)
	s.reservedUsage = false
	w.items -= release
	w.bytes -= releaseBytes
	if release > 0 && w.items == 0 {
		close(w.idle)
	}
	w.mu.Unlock()
	if compactRelease != nil {
		compactRelease()
	}
	s.closeLive()
}

func (s *observationScope) isCompactOnly() bool {
	if s == nil {
		return false
	}
	s.writer.mu.Lock()
	defer s.writer.mu.Unlock()
	return s.compactOnly
}

func (s *observationScope) admitCompactAccounting(ctx context.Context) {
	w := s.writer
	w.mu.Lock()
	compact := w.compact
	w.mu.Unlock()
	if compact == nil || !compact.Active() || !CompactAccountingEligibleContext(ctx) {
		return
	}
	outbox := compact.Outbox()
	releaseOutbox, err := outbox.Reserve()
	if err != nil {
		log.Warn(ctx, "Compact accounting admission degraded; inference continues", log.Cause(err))
	}

	w.mu.Lock()
	if s.ended || w.stopping {
		w.mu.Unlock()
		if releaseOutbox != nil {
			releaseOutbox()
		}
		return
	}
	// Release the pre-reserved observation queue credits now that this request
	// is bound to local SQLite compact accounting rather than remote observation.
	release := s.reservedCore
	releaseBytes := int64(release) * 4096
	if s.reservedUsage {
		release++
		releaseBytes += observationUsageReservationBytes
	}
	terminals := s.reservedTerminal + len(s.terminalCredits)
	release += terminals
	releaseBytes += int64(terminals) * observationTerminalReservationBytes
	s.reservedCore = 0
	s.reservedTerminal = 0
	clear(s.terminalCredits)
	s.reservedUsage = false
	w.items -= release
	w.bytes -= releaseBytes
	if release > 0 && w.items == 0 {
		close(w.idle)
	}
	s.compactOnly = true
	s.compactDegraded = err
	s.compactRelease = releaseOutbox
	w.scopes[s] = struct{}{}
	w.mu.Unlock()
}

// LastForwardingAccountingError returns an ExecutedAccountingError if the active
// forwarding scope encountered a post-execution durable accounting failure.
func LastForwardingAccountingError(ctx context.Context) error {
	s := observationFromContext(ctx)
	if s == nil {
		return nil
	}
	s.usageCaptureMu.Lock()
	defer s.usageCaptureMu.Unlock()
	return s.lastUsageErr
}

// Wait is an explicit diagnostic/test drain; forwarding never calls it.
func (w *ForwardingObservationWriter) Wait(ctx context.Context) error {
	for {
		w.mu.Lock()
		idle := w.idle
		w.mu.Unlock()
		select {
		case <-idle:
			if w.payloadLane != nil {
				if err := w.payloadLane.Wait(ctx); err != nil {
					return err
				}
				w.mu.Lock()
				empty := w.items == 0
				w.mu.Unlock()
				if !empty {
					continue
				}
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
