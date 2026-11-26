package biz

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/samber/lo"
	"go.uber.org/fx"
	"golang.org/x/sync/singleflight"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/watcher"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xcache/live"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/cluster"
	"github.com/looplj/axonhub/internal/server/scheduler"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

// ChannelModelEntry represents a model that the channel can handle.
type ChannelModelEntry struct {
	// RequestModel is the model name that can be used in requests
	RequestModel string

	// ActualModel is the model that will be sent to the provider
	ActualModel string

	// Source indicates how this model is supported
	Source string // "direct", "prefix", "auto_trim", "mapping"
}

type Channel struct {
	*ent.Channel
	// RemoteOwner is set only by server configuration, never request headers.
	RemoteOwner string

	// Outbound is the primary outbound transformer for the channel.
	// The primary outbound corresponds to the channel's primary default endpoint.
	// DEPRECATED: Use Outbounds[key] for multi-endpoint channels.
	// For backward compatibility, this holds the first resolved default endpoint's outbound.
	Outbound transformer.Outbound

	// Outbounds maps default endpoint API formats to their corresponding outbound transformers.
	// Populated from the channel's resolved default endpoints. Keyed by api_format string value.
	Outbounds map[string]transformer.Outbound

	// HTTPClient is the custom HTTP client for this channel with proxy support
	HTTPClient *httpclient.HttpClient

	startTokenProvider func()
	stopTokenProvider  func()

	// cachedOverrideOps stores the parsed override operations to avoid repeated JSON parsing
	cachedOverrideOps []objects.OverrideOperation

	// cachedOverrideHeaders stores the parsed override headers to avoid repeated JSON parsing
	cachedOverrideHeaders []objects.OverrideOperation

	// cachedModelEntries caches GetModelEntries results
	// RequestModel -> Entry
	cachedModelEntries map[string]ChannelModelEntry

	// cachedModelPrices caches model prices per request model id
	// RequestModel -> ChannelModelPrice entity (contains Price and ReferenceID)
	cachedModelPrices map[string]*ent.ChannelModelPrice

	// cachedEnabledAPIKeys caches enabled API keys (computed once when channel is loaded)
	cachedEnabledAPIKeys []string

	// cachedDisabledKeySet caches disabled key lookup set for O(1) check
	cachedDisabledKeySet map[string]struct{}

	// cachedAllowRequestFormats and cachedDenyRequestFormats pre-index configured format gate policies
	// for zero-allocation O(1) hot-path checks when non-empty.
	cachedAllowRequestFormats map[string]struct{}
	cachedDenyRequestFormats  map[string]struct{}

	// apiKeyOverride, if non-empty, forces all outbound transformers to use this key
	// instead of the channel's normal key selection. Used by the channel key test flow.
	apiKeyOverride string

	// globalKeySelection is the system default used when a channel follows global key routing.
	globalKeySelection        *objects.ChannelKeySelection
	credentialRuntime         *credentialRuntime
	credentialEgress          *ChannelService
	credentialSourceUpdatedAt time.Time
	sessionAffinityStore      *SessionAffinityStore
	compiledSessionAffinity   *CompiledSessionAffinity
	compiledIDRewrite         *CompiledIDRewritePlan
}

func (c *Channel) SessionAffinityStore() *SessionAffinityStore {
	if c == nil {
		return nil
	}
	if c.sessionAffinityStore == nil {
		c.sessionAffinityStore = NewSessionAffinityStore()
	}
	return c.sessionAffinityStore
}

func (c *Channel) CompiledSessionAffinity() *CompiledSessionAffinity {
	if c == nil {
		return nil
	}
	if c.compiledSessionAffinity != nil {
		return c.compiledSessionAffinity
	}
	if c.Settings != nil && c.Settings.SessionAffinity != nil {
		compiled, _ := CompileChannelSessionAffinity(c.Settings.SessionAffinity)
		c.compiledSessionAffinity = compiled
		return compiled
	}
	return nil
}

func (c *Channel) CompiledIDRewritePlan() *CompiledIDRewritePlan {
	if c == nil {
		return nil
	}
	if c.compiledIDRewrite != nil {
		return c.compiledIDRewrite
	}
	if c.Settings != nil && len(c.Settings.IDRewriteRules) > 0 {
		compiled, _ := CompileChannelIDRewriteRules(c.Settings.IDRewriteRules)
		c.compiledIDRewrite = compiled
		return compiled
	}
	return nil
}

type ChannelServiceParams struct {
	fx.In

	Node            cluster.Config `optional:"true"`
	CacheConfig     xcache.Config
	Ent             *ent.Client
	SystemService   *SystemService
	WebhookNotifier *WebhookNotifier
	HttpClient      *httpclient.HttpClient
}

func NewChannelService(params ChannelServiceParams) *ChannelService {
	svc := &ChannelService{
		AbstractService: &AbstractService{
			db: params.Ent,
		},
		node:               params.Node.WithRuntime(),
		SystemService:      params.SystemService,
		WebhookNotifier:    params.WebhookNotifier,
		httpClient:         params.HttpClient,
		sessionAffinity:    NewSessionAffinityStore(),
		channelPerfMetrics: make(map[int]*channelMetrics),
		channelErrorCounts: make(map[int]map[int]int),
		apiKeyErrorCounts:  make(map[int]map[string]map[int]int),
		perfCh:             make(chan *PerformanceRecord, 1024),
	}
	watcherMode := params.CacheConfig.Mode
	if watcherMode == "" {
		watcherMode = xcache.ModeMemory
	}

	if watcherMode == xcache.ModeTwoLevel {
		watcherMode = watcher.ModeRedis
	}

	notifier, err := watcher.NewWatcherFromConfig[live.CacheEvent[struct{}]](watcher.Config{
		Mode:  watcherMode,
		Redis: params.CacheConfig.Redis,
	}, watcher.WatcherFromConfigOptions{
		RedisChannel: params.CacheConfig.WatcherChannel("channels"),
		Buffer:       32,
	})
	if err != nil {
		panic(fmt.Errorf("channel watcher init failed: %w", err))
	}

	svc.channelNotifier = notifier

	svc.enabledChannelsCache = live.NewCache(live.Options[[]*Channel]{
		Name:            "axonhub:enabled_channels",
		InitialValue:    []*Channel{},
		RefreshInterval: time.Minute,
		RefreshFunc:     svc.onCacheRefreshed,
		OnSwap:          svc.onEnabledChannelsSwap,
		Watcher:         svc.channelNotifier,
	})
	xerrors.NoErr(svc.enabledChannelsCache.Load(context.Background(), true))

	// Start performance metrics background flush
	go svc.startPerformanceProcess()

	return svc
}

func (svc *ChannelService) Stop() {
	svc.executionSnapshotActive.Store(false)
	svc.enabledChannelsCache.Stop()
	svc.transportPool.CloseIdleConnections()
}

type ChannelService struct {
	*AbstractService
	node cluster.Config

	SystemService   *SystemService
	WebhookNotifier *WebhookNotifier

	httpClient        *httpclient.HttpClient
	credentialRuntime credentialRuntime
	sessionAffinity   *SessionAffinityStore
	quotaProbeCoord   quotaProbeCoordinator
	idRewriteSecretMu sync.RWMutex
	idRewriteSecret   []byte
	oauthRefresh      singleflight.Group
	transportPool     UpstreamTransportPool
	outboundProxies   outboundProxySnapshot

	keyHealthCheckTester ChannelKeyHealthCheckTester

	// Raw routes share the channel refresh and preserve key provider counters.
	executionSnapshotActive atomic.Bool
	rawHTTPRoutes           atomic.Pointer[rawHTTPRouteSnapshot]
	rawHTTPKeyProviders     sync.Map // channel ID -> *rawHTTPKeyProvider

	enabledChannelsCache *live.Cache[[]*Channel]
	quotaChannels        atomic.Pointer[[]*Channel]
	channelNotifier      watcher.Notifier[live.CacheEvent[struct{}]]

	// limiterForgetter is invoked after channel mutations so the orchestrator's
	// ChannelLimiterManager can drop the limiter entry for the affected channel.
	// Optional: when nil, mutations skip the call (used in tests / before wiring).
	limiterForgetter ChannelLimiterForgetter

	// perfWindowSeconds is the configurable sliding window size for performance metrics (in seconds)
	// If not set (0), uses defaultPerformanceWindowSize (600 seconds = 10 minutes)
	perfWindowSeconds int64

	// channelPerfMetrics stores the performance metrics for each channel
	// protected by channelPerfMetricsLock
	channelPerfMetrics     map[int]*channelMetrics
	channelPerfMetricsLock sync.RWMutex

	// channelErrorCounts stores the error counts for each channel and status code
	// channelID -> statusCode -> count
	channelErrorCounts     map[int]map[int]int
	channelErrorCountsLock sync.Mutex

	// apiKeyErrorCounts stores the error counts for each API key and status code
	// channelID -> apiKey -> statusCode -> count
	apiKeyErrorCounts     map[int]map[string]map[int]int
	apiKeyErrorCountsLock sync.Mutex

	// credentialRecoveryMu fences administrative key recovery (Lock) against
	// request-time key failure mutations (RLock) so pre-recovery failures cannot
	// commit after EnableAPIKey resets counters and runtime state.
	credentialRecoveryMu sync.RWMutex

	modelSyncMu sync.Mutex

	lastModelSyncExecutionTime time.Time

	// cacheVersion is incremented each time the enabled channels cache data is swapped.
	// Used by external caches (e.g., association cache) to detect cache refreshes.
	cacheVersion atomic.Int64

	// loadedPlacementVersion tracks providers, independently of the latest owner map.
	loadedPlacementVersion atomic.Int64

	// perfCh is the channel for performance records for async processing.
	perfCh chan *PerformanceRecord
}

func (svc *ChannelService) RegisterScheduledTasks(ctx context.Context, s *scheduler.Scheduler) error {
	if err := s.Register(ctx, scheduler.TaskSpec{
		Name:        "channel-model-sync",
		Description: "Sync channel models every hour",
		CronExpr:    "11 * * * *",
		Timezone:    "UTC",
	}, svc.runSyncChannelModelsPeriodically); err != nil {
		return err
	}

	return s.Register(ctx, scheduler.TaskSpec{
		Name:        "channel-key-health-check",
		Description: "Check channel credential API key health",
		FixRate:     time.Minute,
	}, svc.runChannelKeyHealthChecksScheduled)
}

func (svc *ChannelService) reloadEnabledChannels(ctx context.Context, current []*Channel, lastUpdate time.Time, placementChanged bool) ([]*Channel, time.Time, bool, error) {
	if err := svc.validateExecutionIdentities(ctx); err != nil {
		return current, lastUpdate, false, err
	}
	// Credential changes must be visible to execution immediately after commit.
	db := observationPrimaryClient(svc.entFromContext(ctx))
	// Query latest updated channel including soft-deleted ones to detect deletions.
	latestUpdatedChannel, err := db.Channel.Query().
		Order(ent.Desc(channel.FieldUpdatedAt)).
		First(schematype.SkipSoftDelete(ctx))
	if err != nil && !ent.IsNotFound(err) {
		return current, lastUpdate, false, err
	}

	if !placementChanged {
		if latestUpdatedChannel == nil {
			if lastUpdate.IsZero() && len(current) == 0 {
				return current, time.Time{}, false, nil
			}
		} else if !latestUpdatedChannel.UpdatedAt.After(lastUpdate) {
			log.Debug(ctx, "no new channels updated")
			return current, lastUpdate, false, nil
		}
	}

	entities, err := db.Channel.Query().
		Order(ent.Desc(channel.FieldOrderingWeight)).
		All(ctx)
	if err != nil {
		return current, lastUpdate, false, err
	}

	rawRoutes := make(map[int]rawHTTPRoute)
	sources := make(map[int]*ent.Channel)
	for _, row := range entities {
		if IsRawHTTPChannel(row) {
			rawRoutes[row.ID] = rawHTTPRoute{row: row}
		}
		if row.Status != channel.StatusEnabled {
			continue
		}
		if id := credentialSourceID(row.Settings); id != 0 {
			sources[id] = nil
		}
	}
	if len(sources) != 0 {
		rows, err := db.Channel.Query().
			Where(channel.IDIn(lo.Keys(sources)...), channel.DeletedAtEQ(0), channel.StatusNEQ(channel.StatusArchived)).All(ctx)
		if err != nil {
			return current, lastUpdate, false, fmt.Errorf("load credential source channels: %w", err)
		}
		for _, row := range rows {
			if credentialSourceID(row.Settings) == 0 {
				sources[row.ID] = row
			}
		}
	}

	var channels []*Channel
	var quotaChannels []*Channel
	var unchanged map[int]*Channel
	// A placement-only update should not restart unrelated providers.
	if placementChanged && !lastUpdate.IsZero() && latestUpdatedChannel != nil && !latestUpdatedChannel.UpdatedAt.After(lastUpdate) {
		unchanged = make(map[int]*Channel, len(current))
		for _, ch := range current {
			unchanged[ch.ID] = ch
		}
	}

	for _, c := range entities {
		if c.Status != channel.StatusEnabled {
			continue
		}
		owner := svc.node.Owner(c.ID)
		if svc.node.Enabled && owner == "" {
			// A legacy unassigned channel cannot run, but other channels still load.
			continue
		}
		source := c
		var sourceUpdatedAt time.Time
		if id := credentialSourceID(c.Settings); id != 0 {
			source = sources[id]
			if source == nil {
				log.Warn(ctx, "credential source unavailable", log.Int("channel_id", c.ID), log.Int("source_channel_id", id))
				continue
			}
			sourceUpdatedAt = source.UpdatedAt
		}
		if previous := unchanged[c.ID]; previous != nil && c.UpdatedAt.Equal(previous.UpdatedAt) && sourceUpdatedAt.Equal(previous.credentialSourceUpdatedAt) {
			remoteOwner := owner
			if remoteOwner == svc.node.NodeID {
				remoteOwner = ""
			}
			if previous.RemoteOwner == remoteOwner {
				channels = append(channels, previous)
				quotaChannels = append(quotaChannels, previous)
				continue
			}
		}
		eff := withEffectiveCredentials(c, source)
		channel, err := svc.buildChannelWithOutbounds(eff)
		if err != nil {
			if qch := svc.buildExhaustedQuotaChannel(eff, sourceUpdatedAt); qch != nil {
				quotaChannels = append(quotaChannels, qch)
			}
			log.Warn(ctx, "failed to build channel",
				log.String("channel", c.Name),
				log.String("type", c.Type.String()),
				log.Cause(err),
			)

			continue
		}

		channel.credentialSourceUpdatedAt = sourceUpdatedAt

		// Preload override parameters
		overrideParams := channel.GetBodyOverrideOperations()
		if log.DebugEnabled(ctx) {
			log.Debug(ctx, "created outbound transformer",
				log.String("channel", c.Name),
				log.String("type", c.Type.String()),
				log.Any("override_params", overrideParams),
			)
		}

		// Preload model prices
		svc.preloadModelPrices(ctx, channel)

		channels = append(channels, channel)
		quotaChannels = append(quotaChannels, channel)
		if route, ok := rawRoutes[c.ID]; ok {
			route.provider = channel
			rawRoutes[c.ID] = route
		}
	}
	svc.rawHTTPRoutes.Store(&rawHTTPRouteSnapshot{routes: rawRoutes})
	svc.quotaChannels.Store(&quotaChannels)

	log.Info(ctx, "loaded channels", log.Int("count", len(channels)))

	updateTime := time.Time{}
	if latestUpdatedChannel != nil {
		updateTime = latestUpdatedChannel.UpdatedAt
	}

	return channels, updateTime, true, nil
}

func (svc *ChannelService) onEnabledChannelsSwap(old, new []*Channel) {
	svc.cacheVersion.Add(1)

	retained := make(map[*Channel]bool, len(new))
	previous := make(map[*Channel]bool, len(old))
	for _, ch := range old {
		previous[ch] = true
	}
	for _, ch := range new {
		retained[ch] = true
		if ch != nil && !previous[ch] && ch.startTokenProvider != nil {
			ch.startTokenProvider()
		}
	}

	var retired []*Channel
	for _, ch := range old {
		if !retained[ch] {
			retired = append(retired, ch)
		}
	}
	if len(retired) > 0 {
		go svc.cleanupSwappedChannels(retired)
	}
}

func (svc *ChannelService) cleanupSwappedChannels(channels []*Channel) {
	defer func() {
		if r := recover(); r != nil {
			log.Error(context.Background(), "channel cache cleanup panicked", log.Any("panic", r))
		}
	}()

	for _, ch := range channels {
		if ch != nil && ch.stopTokenProvider != nil {
			ch.stopTokenProvider()
		}
		stopChannelOutbounds(ch)
		if ch != nil && ch.HTTPClient != nil && ch.HTTPClient != svc.httpClient {
			ch.HTTPClient.CloseIdleConnections()
		}
	}
}

type stoppableOutbound interface {
	Stop()
}

func stopChannelOutbounds(ch *Channel) {
	if ch == nil {
		return
	}

	seen := map[stoppableOutbound]struct{}{}
	stopOutbound := func(out transformer.Outbound) {
		stoppable, ok := out.(stoppableOutbound)
		if !ok || stoppable == nil {
			return
		}
		if _, ok := seen[stoppable]; ok {
			return
		}
		seen[stoppable] = struct{}{}
		stoppable.Stop()
	}

	stopOutbound(ch.Outbound)
	for _, out := range ch.Outbounds {
		stopOutbound(out)
	}
}

// GetCacheVersion returns the current cache version counter.
// This is incremented on every enabled channels cache swap and can be used
// by external caches to detect when the underlying channel data has changed.
func (svc *ChannelService) GetCacheVersion() int64 {
	return svc.cacheVersion.Load()
}

// GetEnabledChannels returns all enabled channels.
// This method hides the internal field and provides a stable interface.
//
// WARNING: The returned slice and its elements are internal cached state.
// DO NOT modify the returned slice or any of its Channel elements.
// Modifications will not persist and may cause data inconsistency.
func (svc *ChannelService) GetEnabledChannels() []*Channel {
	return svc.enabledChannelsCache.GetData()
}

// GetQuotaChannels returns enabled channels eligible for downstream quota
// exposure, including enabled local-owner channels whose configured API keys
// are all currently disabled/exhausted (matching non-owner node parity) while
// keeping GetEnabledChannels strictly routable-only.
func (svc *ChannelService) GetQuotaChannels() []*Channel {
	if p := svc.quotaChannels.Load(); p != nil {
		return *p
	}
	return svc.GetEnabledChannels()
}

func (svc *ChannelService) buildExhaustedQuotaChannel(c *ent.Channel, sourceUpdatedAt time.Time) *Channel {
	if c == nil || c.Status != channel.StatusEnabled {
		return nil
	}
	if len(c.Credentials.GetAllAPIKeys()) == 0 && !c.Credentials.IsOAuth() {
		return nil
	}
	if IsRawHTTPChannel(c) {
		if err := ValidateRawHTTPChannel(c.BaseURL, c.SupportedModels, c.Settings); err != nil {
			return nil
		}
	}
	ch := buildChannel(c, nil)
	ch.credentialSourceUpdatedAt = sourceUpdatedAt
	return ch
}

// GetEnabledChannel returns the enabled channel by id, or nil if not found.
func (svc *ChannelService) GetEnabledChannel(id int) *Channel {
	for _, ch := range svc.GetEnabledChannels() {
		if ch.ID == id {
			return ch
		}
	}

	return nil
}

func (svc *ChannelService) SetEnabledChannelsForTest(channels []*Channel) {
	svc.quotaChannels.Store(nil)
	svc.enabledChannelsCache.Stop()

	svc.enabledChannelsCache = live.NewCache(live.Options[[]*Channel]{
		Name:            "enabled_channels_test",
		InitialValue:    channels,
		RefreshInterval: 24 * time.Hour,
		RefreshFunc: func(ctx context.Context, current []*Channel, lastUpdate time.Time) ([]*Channel, time.Time, bool, error) {
			return current, lastUpdate, false, nil
		},
	})
}

// GetChannel retrieves a specific channel by ID for testing purposes,
// including disabled channels. This bypasses the normal enabled-only filtering.
func (svc *ChannelService) GetChannel(ctx context.Context, channelID int) (*Channel, error) {
	// Get the channel entity from database (including disabled ones)
	entity, err := observationPrimaryClient(svc.entFromContext(ctx)).Channel.Get(ctx, channelID)
	if err != nil {
		return nil, fmt.Errorf("channel not found: %w", err)
	}

	return svc.buildChannelWithCredentialSource(ctx, entity)
}

// GetChannelWithKey returns a channel with the outbound transformer's API key
// forced to the given key. This is used by the channel key test flow to test
// a specific key. Each call creates a fresh channel instance, so the override
// does not affect other requests.
func (svc *ChannelService) GetChannelWithKey(ctx context.Context, channelID int, apiKey string) (*Channel, error) {
	entity, err := observationPrimaryClient(svc.entFromContext(ctx)).Channel.Get(ctx, channelID)
	if err != nil {
		return nil, fmt.Errorf("channel not found: %w", err)
	}

	return svc.buildChannelWithCredentialSource(ctx, entity, apiKey)
}

// ListModelsInput represents the input for listing models with filters.
type ListModelsInput struct {
	StatusIn                []channel.Status
	IncludeAllChannelModels bool
	IncludeMapping          bool
	IncludePrefix           bool
}

// ModelIdentityWithStatus represents a model with its status.
type ModelIdentityWithStatus struct {
	ID     string
	Status channel.Status
}

// SaveChannelEndpointsInput represents input for saving channel endpoints.
type SaveChannelEndpointsInput struct {
	ChannelID objects.GUID `json:"channelID"`
	// Endpoints are user-configured endpoint overrides.
	// Default endpoints are resolved dynamically from the channel type and are read-only.
	Endpoints []objects.ChannelEndpoint `json:"endpoints"`
}

var statusPriority = map[channel.Status]int{
	channel.StatusEnabled:  3,
	channel.StatusDisabled: 2,
	channel.StatusArchived: 1,
}

// setModelStatus updates the model status in the map with priority logic
// Priority: enabled > disabled > archived.
func setModelStatus(models map[string]channel.Status, modelID string, newStatus channel.Status) {
	if existingStatus, exists := models[modelID]; !exists || statusPriority[newStatus] > statusPriority[existingStatus] {
		models[modelID] = newStatus
	}
}

// ListModels returns all unique models across channels matching the filter criteria.
// It supports filtering by status and optionally including model mappings and prefixes.
func (svc *ChannelService) ListModels(ctx context.Context, input ListModelsInput) ([]*ModelIdentityWithStatus, error) {
	// Build query for channels
	query := svc.entFromContext(ctx).Channel.Query()

	// Apply status filter if provided, otherwise default to enabled
	if len(input.StatusIn) > 0 {
		query = query.Where(channel.StatusIn(input.StatusIn...))
	} else {
		query = query.Where(channel.StatusEQ(channel.StatusEnabled))
	}

	// Get all channels matching the filter
	channels, err := query.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query channels: %w", err)
	}

	// Collect all unique models from channels with their status
	modelMap := make(map[string]channel.Status)

	for _, ch := range channels {
		if input.IncludeAllChannelModels {
			// Use GetModelEntries to get all model entries (including mapping, prefix, auto_trim)
			bizCh := &Channel{Channel: ch}

			entries := bizCh.GetModelEntries()
			for requestModel := range entries {
				setModelStatus(modelMap, requestModel, ch.Status)
			}
		} else {
			// Add all supported models
			for _, modelID := range ch.SupportedModels {
				setModelStatus(modelMap, modelID, ch.Status)
			}

			// Add model mappings if requested
			if input.IncludeMapping && ch.Settings != nil {
				for _, mapping := range ch.Settings.ModelMappings {
					// Only add the mapping if the target model is supported
					if slices.Contains(ch.SupportedModels, mapping.To) {
						setModelStatus(modelMap, mapping.From, ch.Status)
					}
				}
			}

			// Add models with extra prefix if requested
			if input.IncludePrefix && ch.Settings != nil && ch.Settings.ExtraModelPrefix != "" {
				for _, modelID := range ch.SupportedModels {
					prefixedModel := ch.Settings.ExtraModelPrefix + "/" + modelID
					setModelStatus(modelMap, prefixedModel, ch.Status)
				}
			}
		}
	}

	// Convert map to slice
	models := make([]*ModelIdentityWithStatus, 0, len(modelMap))
	for modelID, status := range modelMap {
		models = append(models, &ModelIdentityWithStatus{
			ID:     modelID,
			Status: status,
		})
	}

	return models, nil
}

// createChannel creates a new channel without triggering a reload.
// This is useful for batch operations where reload should happen once at the end.
func (svc *ChannelService) createChannel(ctx context.Context, input ent.CreateChannelInput) (*ent.Channel, error) {
	settings := mergeChannelSettingsForUpdate(nil, input.Settings)
	if err := svc.validateCredentialSource(ctx, 0, settings); err != nil {
		return nil, err
	}
	if err := ValidateRawHTTPChannel(lo.FromPtr(input.BaseURL), input.SupportedModels, settings); err != nil {
		return nil, err
	}
	if input.Settings != nil {
		if settings.BodyOverrideOperations != nil {
			if err := ValidateBodyOverrideOperations(settings.BodyOverrideOperations); err != nil {
				return nil, fmt.Errorf("invalid body override operations: %w", err)
			}
		}

		if settings.HeaderOverrideOperations != nil {
			if err := ValidateOverrideHeaders(settings.HeaderOverrideOperations); err != nil {
				return nil, fmt.Errorf("invalid header override operations: %w", err)
			}
		}

		if err := ValidateRateLimit(settings.RateLimit); err != nil {
			return nil, fmt.Errorf("invalid rate limit: %w", err)
		}

		if err := NormalizeRetryableStatusCodes(settings); err != nil {
			return nil, err
		}

		if err := NormalizeRetryableErrorPatterns(settings); err != nil {
			return nil, err
		}

		if err := ValidateSSEKeepAliveSettings(settings.SSEKeepAlive); err != nil {
			return nil, fmt.Errorf("invalid SSE keep-alive settings: %w", err)
		}

		if err := ValidateChannelKeySettings(settings); err != nil {
			return nil, fmt.Errorf("invalid channel key settings: %w", err)
		}
		if err := svc.validateIDRewriteSecretRequirement(ctx, input.Settings); err != nil {
			return nil, err
		}
		if err := validateChannelKeyHealthCheckURLsForBaseURL(lo.FromPtr(input.BaseURL), settings); err != nil {
			return nil, fmt.Errorf("invalid channel key settings: %w", err)
		}
		if err := svc.applyBalanceProbeSecretWrite(ctx, nil, settings); err != nil {
			return nil, fmt.Errorf("invalid balance probe secret: %w", err)
		}
	}

	if input.Endpoints != nil {
		if err := ValidateEndpoints(input.Endpoints); err != nil {
			return nil, fmt.Errorf("invalid endpoints: %w", err)
		}
	}

	if err := validateCredentialPolicies(settings, input.Credentials); err != nil {
		return nil, err
	}
	if err := svc.validateCredentialBindings(ctx, 0, settings); err != nil {
		return nil, err
	}

	createBuilder := svc.entFromContext(ctx).Channel.Create().
		SetType(input.Type).
		SetNillableBaseURL(input.BaseURL).
		SetNillableRemark(input.Remark).
		SetName(input.Name).
		SetCredentials(input.Credentials).
		SetSupportedModels(input.SupportedModels).
		SetManualModels(input.ManualModels).
		SetDefaultTestModel(input.DefaultTestModel).
		SetNillableAutoSyncSupportedModels(input.AutoSyncSupportedModels).
		SetNillableAutoSyncModelPattern(input.AutoSyncModelPattern).
		SetSettings(settings)

	if input.Endpoints != nil {
		createBuilder.SetEndpoints(input.Endpoints)
	}

	if input.Tags != nil {
		createBuilder.SetTags(input.Tags)
	}

	if input.Policies != nil {
		policies := *input.Policies
		if err := NormalizeChannelPolicies(&policies); err != nil {
			return nil, err
		}
		createBuilder.SetPolicies(policies)
	}

	channel, err := createBuilder.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create channel: %w", err)
	}

	return channel, nil
}

// CreateChannel creates a new channel with the provided input.
func (svc *ChannelService) CreateChannel(ctx context.Context, input ent.CreateChannelInput) (*ent.Channel, error) {
	// Check if a channel with the same name already exists
	existing, err := svc.entFromContext(ctx).Channel.Query().
		Where(channel.Name(input.Name)).
		First(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, fmt.Errorf("failed to check channel name: %w", err)
	}

	if existing != nil {
		return nil, xerrors.DuplicateNameError("channel", input.Name)
	}

	var created *ent.Channel
	err = svc.credentialPolicyTransaction(input.Settings)(ctx, func(ctx context.Context) error {
		channel, err := svc.createChannel(ctx, input)
		if err != nil {
			return err
		}

		if _, err := svc.ensureChannelModelPrices(ctx, channel.ID, input.SupportedModels); err != nil {
			return err
		}

		created = channel

		return nil
	})
	if err != nil {
		return nil, err
	}
	if ent.TxFromContext(ctx) == nil {
		created.Unwrap()
	}

	svc.reloadChannelsAfterCommit(ctx)

	return created, nil
}

// NormalizeRetryableStatusCodes validates, deduplicates, and sorts additional
// retryable HTTP status codes configured on a channel.
func NormalizeRetryableStatusCodes(settings *objects.ChannelSettings) error {
	if settings == nil || len(settings.RetryableStatusCodes) == 0 {
		return nil
	}

	codes := slices.Clone(settings.RetryableStatusCodes)
	for _, code := range codes {
		if code < 400 || code > 599 {
			return fmt.Errorf("invalid retryable status code %d: must be between 400 and 599", code)
		}
	}

	slices.Sort(codes)
	settings.RetryableStatusCodes = slices.Compact(codes)

	return nil
}

// NormalizeRetryableErrorPatterns validates, deduplicates, and trims additional
// retryable error text matchers configured on a channel.
func NormalizeRetryableErrorPatterns(settings *objects.ChannelSettings) error {
	if settings == nil || len(settings.RetryableErrorPatterns) == 0 {
		return nil
	}

	patterns := make([]objects.RetryableErrorPattern, 0, len(settings.RetryableErrorPatterns))
	seen := make(map[string]struct{}, len(settings.RetryableErrorPatterns))

	for _, pattern := range settings.RetryableErrorPatterns {
		pattern.Pattern = strings.TrimSpace(pattern.Pattern)
		if pattern.Pattern == "" {
			continue
		}

		if pattern.Regex {
			if _, err := regexp.Compile(pattern.Pattern); err != nil {
				return fmt.Errorf("invalid retryable error regex %q: %w", pattern.Pattern, err)
			}
		}

		key := fmt.Sprintf("%t\x00%s", pattern.Regex, pattern.Pattern)
		if _, ok := seen[key]; ok {
			continue
		}

		seen[key] = struct{}{}
		patterns = append(patterns, pattern)
	}

	settings.RetryableErrorPatterns = patterns

	return nil
}

// ValidateSSEKeepAliveSettings validates channel overrides while allowing each
// field to inherit independently from the server-wide policy.
func ValidateSSEKeepAliveSettings(settings *objects.ChannelSSEKeepAlive) error {
	if settings == nil || settings.IntervalSeconds == nil {
		return nil
	}
	if *settings.IntervalSeconds <= 0 {
		return errors.New("intervalSeconds must be greater than zero")
	}
	return nil
}

// UpdateChannel updates an existing channel with the provided input.
func (svc *ChannelService) UpdateChannel(ctx context.Context, id int, input *ent.UpdateChannelInput) (*ent.Channel, error) {
	log.Debug(ctx, "UpdateChannel", log.Int("id", id))
	if authz.HasScope(ctx, scopes.ScopeWriteChannels) {
		ctx = authz.WithScopeDecision(ctx, scopes.ScopeWriteChannels)
	}

	// Check if name is being updated and if it conflicts with existing channels
	if input.Name != nil {
		existing, err := svc.entFromContext(ctx).Channel.Query().
			Where(
				channel.Name(*input.Name),
				channel.IDNEQ(id),
			).
			First(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return nil, fmt.Errorf("failed to check channel name: %w", err)
		}

		if existing != nil {
			return nil, xerrors.DuplicateNameError("channel", *input.Name)
		}
	}

	var current *ent.Channel
	if input.Settings != nil || input.Policies != nil || input.Credentials != nil || input.BaseURL != nil || input.SupportedModels != nil {
		var err error
		current, err = svc.entFromContext(ctx).Channel.Get(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("failed to get channel for update merge: %w", err)
		}
	}

	policies := input.Policies
	if policies != nil && current != nil {
		policies = mergeChannelPoliciesForUpdate(current.Policies, policies)
	}
	if policies != nil {
		if err := NormalizeChannelPolicies(policies); err != nil {
			return nil, err
		}
	}

	settings := input.Settings
	if settings != nil {
		settings = mergeChannelSettingsForUpdate(current.Settings, settings)
		baseURL := lo.FromPtr(input.BaseURL)
		if baseURL == "" && current != nil {
			baseURL = current.BaseURL
		}

		// Always normalize and validate override settings.
		if settings.BodyOverrideOperations != nil {
			if err := ValidateBodyOverrideOperations(settings.BodyOverrideOperations); err != nil {
				return nil, fmt.Errorf("invalid body override operations: %w", err)
			}
		}

		if settings.HeaderOverrideOperations != nil {
			if err := ValidateOverrideHeaders(settings.HeaderOverrideOperations); err != nil {
				return nil, fmt.Errorf("invalid header override operations: %w", err)
			}
		}

		if err := ValidateRateLimit(settings.RateLimit); err != nil {
			return nil, fmt.Errorf("invalid rate limit: %w", err)
		}

		if err := NormalizeRetryableStatusCodes(settings); err != nil {
			return nil, err
		}

		if err := NormalizeRetryableErrorPatterns(settings); err != nil {
			return nil, err
		}

		if err := ValidateSSEKeepAliveSettings(settings.SSEKeepAlive); err != nil {
			return nil, fmt.Errorf("invalid SSE keep-alive settings: %w", err)
		}

		if err := ValidateChannelKeySettings(settings); err != nil {
			return nil, fmt.Errorf("invalid channel key settings: %w", err)
		}
		if err := svc.validateIDRewriteSecretRequirement(ctx, input.Settings); err != nil {
			return nil, err
		}
		if err := validateChannelKeyHealthCheckURLsForBaseURL(baseURL, settings); err != nil {
			return nil, fmt.Errorf("invalid channel key settings: %w", err)
		}
		var currentSettings *objects.ChannelSettings
		if current != nil {
			currentSettings = current.Settings
		}
		if err := svc.applyBalanceProbeSecretWrite(ctx, currentSettings, settings); err != nil {
			return nil, fmt.Errorf("invalid balance probe secret: %w", err)
		}
	}

	if input.Credentials != nil && current != nil && current.Settings != nil {
		if settings == nil {
			settings = cloneChannelSettings(current.Settings)
		}
		credentials := mergeArchivedChannelCredentials(current.Credentials, *input.Credentials, channelArchivedAPIKeys(current.Settings))
		pruneCredentialPolicies(settings, credentials)
	}

	if input.Endpoints != nil {
		if err := ValidateEndpoints(input.Endpoints); err != nil {
			return nil, fmt.Errorf("invalid endpoints: %w", err)
		}
	}

	if current != nil {
		effectiveSettings, baseURL, models := current.Settings, current.BaseURL, current.SupportedModels
		if settings != nil {
			effectiveSettings = settings
		}
		if input.BaseURL != nil {
			baseURL = *input.BaseURL
		}
		if input.SupportedModels != nil {
			models = input.SupportedModels
		}
		if err := ValidateRawHTTPChannel(baseURL, models, effectiveSettings); err != nil {
			return nil, err
		}
	}

	var updated *ent.Channel
	err := svc.credentialPolicyTransaction(input.Settings)(ctx, func(ctx context.Context) error {
		db := svc.entFromContext(ctx)
		if input.Settings != nil {
			if err := svc.validateCredentialSource(ctx, id, settings); err != nil {
				return err
			}
		}
		if input.Settings != nil && input.Settings.CredentialPolicies != nil {
			credentials := current.Credentials
			if input.Credentials != nil {
				credentials = mergeArchivedChannelCredentials(credentials, *input.Credentials, channelArchivedAPIKeys(current.Settings))
			}
			if err := validateCredentialPolicies(settings, credentials); err != nil {
				return err
			}
			if err := svc.validateCredentialBindings(ctx, id, settings); err != nil {
				return err
			}
		}
		mut := db.Channel.UpdateOneID(id).
			SetNillableType(input.Type).
			SetNillableBaseURL(input.BaseURL).
			SetNillableName(input.Name).
			SetNillableDefaultTestModel(input.DefaultTestModel).
			SetNillableOrderingWeight(input.OrderingWeight).
			SetNillableAutoSyncSupportedModels(input.AutoSyncSupportedModels)
		if current != nil {
			mut.Where(channel.UpdatedAtEQ(current.UpdatedAt))
		}

		if input.SupportedModels != nil {
			mut.SetSupportedModels(input.SupportedModels)
		}

		if input.ManualModels != nil {
			mut.SetManualModels(input.ManualModels)
		}

		if input.Tags != nil {
			mut.SetTags(input.Tags)
		}

		if settings != nil {
			mut.SetSettings(settings)
		}

		if policies != nil {
			mut.SetPolicies(*policies)
		}

		if input.Credentials != nil {
			mut.SetCredentials(mergeArchivedChannelCredentials(current.Credentials, *input.Credentials, channelArchivedAPIKeys(current.Settings)))
		}

		if input.Remark != nil {
			mut.SetRemark(*input.Remark)
		}

		if input.ClearRemark {
			mut.ClearRemark()
		}

		if input.ClearAutoSyncModelPattern {
			mut.ClearAutoSyncModelPattern()
		} else if input.AutoSyncModelPattern != nil {
			mut.SetAutoSyncModelPattern(*input.AutoSyncModelPattern)
		}

		if input.Endpoints != nil {
			mut.SetEndpoints(input.Endpoints)
		}

		if input.ClearErrorMessage {
			mut.ClearErrorMessage()
		}

		channel, err := mut.Save(ctx)
		if err != nil {
			return fmt.Errorf("failed to update channel: %w", err)
		}

		if input.SupportedModels != nil {
			if _, err := svc.ensureChannelModelPrices(ctx, id, input.SupportedModels); err != nil {
				return err
			}
		}

		updated = channel

		return nil
	})
	if err != nil {
		return nil, err
	}
	if ent.TxFromContext(ctx) == nil {
		updated.Unwrap()
	}

	// Intentionally NO forgetLimiter call: ChannelLimiterManager.GetOrCreate
	// already detects rate-limit changes via cfg equality and rebuilds on the
	// next request. Calling Forget on every update (including unrelated
	// settings) would orphan in-flight slots and let the next batch of
	// requests transiently exceed MaxConcurrent.
	svc.reloadChannelsAfterCommit(ctx)

	return updated, nil
}

// UpdateChannelStatus updates the status of a channel.
func (svc *ChannelService) UpdateChannelStatus(ctx context.Context, id int, status channel.Status) (*ent.Channel, error) {
	if status == channel.StatusEnabled {
		if err := svc.requireExecutionPlacement(ctx, id); err != nil {
			return nil, err
		}
	}
	var updated *ent.Channel
	err := svc.RunInTransaction(ctx, func(ctx context.Context) error {
		if err := svc.validateCredentialStatusChange(ctx, []int{id}, status); err != nil {
			return err
		}
		var err error
		updated, err = svc.entFromContext(ctx).Channel.UpdateOneID(id).SetStatus(status).Save(ctx)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("failed to update channel status: %w", err)
	}
	if ent.TxFromContext(ctx) == nil {
		updated.Unwrap()
	}

	svc.reloadChannelsAfterCommit(ctx)

	return updated, nil
}

// For test, disable async reload.
var asyncReloadDisabled = false

func (svc *ChannelService) asyncReloadChannels() {
	if asyncReloadDisabled {
		return
	}

	if err := svc.channelNotifier.Notify(context.Background(), live.NewForceRefreshEvent[struct{}]()); err != nil {
		log.Warn(context.Background(), "channel cache watcher notify failed", log.Cause(err))
	}
}

// reloadChannelsAfterCommit waits for a caller-owned Ent transaction, including
// the GraphQL Transactioner, before publishing the channel cache refresh.
func (svc *ChannelService) reloadChannelsAfterCommit(ctx context.Context) {
	svc.afterCommit(ctx, svc.asyncReloadChannels)
}

func (svc *ChannelService) afterCommit(ctx context.Context, fn func()) {
	tx := ent.TxFromContext(ctx)
	if tx == nil {
		fn()

		return
	}

	tx.OnCommit(func(next ent.Committer) ent.Committer {
		return ent.CommitFunc(func(ctx context.Context, tx *ent.Tx) error {
			if err := next.Commit(ctx, tx); err != nil {
				return err
			}

			fn()

			return nil
		})
	})
}

// SaveChannelEndpoints updates the endpoints field for a channel.
// Validates user-configured endpoint overrides before storing them. Runtime
// endpoint resolution merges matching api_format entries with defaults.
func (svc *ChannelService) SaveChannelEndpoints(ctx context.Context, input SaveChannelEndpointsInput) (*ent.Channel, error) {
	if err := ValidateEndpoints(input.Endpoints); err != nil {
		return nil, fmt.Errorf("invalid endpoints: %w", err)
	}

	ch, err := svc.entFromContext(ctx).Channel.Get(ctx, input.ChannelID.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get channel: %w", err)
	}

	ch, err = svc.entFromContext(ctx).Channel.UpdateOne(ch).
		SetEndpoints(input.Endpoints).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to update channel endpoints: %w", err)
	}

	svc.asyncReloadChannels()

	return ch, nil
}

// DeleteChannel deletes a channel by ID.
func (svc *ChannelService) DeleteChannel(ctx context.Context, id int) error {
	if err := svc.RunInTransaction(ctx, func(ctx context.Context) error {
		if err := svc.lockCredentialTopology(ctx, id); err != nil {
			return err
		}
		if err := svc.requireNoCredentialDependents(ctx, id); err != nil {
			return err
		}
		return svc.entFromContext(ctx).Channel.DeleteOneID(id).Exec(ctx)
	}); err != nil {
		return fmt.Errorf("failed to delete channel: %w", err)
	}

	svc.forgetLimiter(id)
	svc.rawHTTPKeyProviders.Delete(id)
	svc.reloadChannelsAfterCommit(ctx)

	return nil
}

// GetEnabledAPIKeys returns cached enabled API keys.
func (c *Channel) GetEnabledAPIKeys() []string {
	return c.cachedEnabledAPIKeys
}

// IsAPIKeyDisabled checks if a key is disabled (O(1) lookup).
func (c *Channel) IsAPIKeyDisabled(key string) bool {
	_, ok := c.cachedDisabledKeySet[key]
	return ok
}
