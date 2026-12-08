package biz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/metrics"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
)

// UsageLogService handles usage log operations.
type UsageLogService struct {
	*AbstractService

	SystemService  *SystemService
	ChannelService *ChannelService

	// OnUsageLogCreated is called after a usage log is successfully created.
	// Used to invalidate caches that depend on usage log data.
	OnUsageLogCreated func()

	afterManagedCoreInsertForTest func()
}

var (
	errUsageLogInsertStage = errors.New("usage log insert stage failed")
	errUsageLogMarkStage   = errors.New("usage log managed-group mark stage failed")
)

func (s *UsageLogService) computeUsageCost(ctx context.Context, channelID int, modelID string, usage *llm.Usage) ([]objects.CostItem, *float64, string) {
	if usage == nil {
		return nil, nil, ""
	}

	ch := s.ChannelService.GetEnabledChannel(channelID)
	if ch == nil {
		log.Warn(ctx, "channel not enabled for cost calculation",
			log.Int("channel_id", channelID),
			log.String("model_id", modelID),
		)

		return nil, nil, ""
	}

	if log.DebugEnabled(ctx) {
		log.Debug(ctx, "checking cached model price",
			log.Int("channel_id", channelID),
			log.String("model_id", modelID),
			log.Int("cached_price_count", len(ch.cachedModelPrices)),
		)
	}

	if modelPrice, ok := ch.cachedModelPrices[modelID]; ok {
		items, total := ComputeUsageCost(usage, modelPrice.Price)

		totalCost := total.InexactFloat64()
		if log.DebugEnabled(ctx) {
			log.Debug(ctx, "computed usage cost from cache",
				log.Int("channel_id", channelID),
				log.String("model_id", modelID),
				log.Float64("total_cost", totalCost),
				log.Int64("total_tokens", usage.TotalTokens),
				log.String("price_reference_id", modelPrice.ReferenceID),
			)
		}

		return items, lo.ToPtr(totalCost), modelPrice.ReferenceID
	}

	return nil, nil, ""
}

// NewUsageLogService creates a new UsageLogService.
func NewUsageLogService(ent *ent.Client, systemService *SystemService, channelService *ChannelService) *UsageLogService {
	return &UsageLogService{
		AbstractService: &AbstractService{
			db: ent,
		},
		SystemService:  systemService,
		ChannelService: channelService,
	}
}

// SetAfterManagedCoreInsertHookForTest installs a deterministic barrier after
// the core insert but before the managed-group mark and accounting delta.
func (s *UsageLogService) SetAfterManagedCoreInsertHookForTest(hook func()) {
	s.afterManagedCoreInsertForTest = hook
}

// CreateUsageLogParams represents the parameters for creating a usage log.
type CreateUsageLogParams struct {
	RequestID     int
	ProjectID     int
	ChannelID     int
	ActualModelID string // The channel actual model ID, not the request model ID.
	Usage         *llm.Usage
	Source        usagelog.Source
	Format        string
	APIKeyID      *int
}

// CreateUsageLog creates a new usage log record from LLM response usage data.
func (s *UsageLogService) CreateUsageLog(ctx context.Context, params CreateUsageLogParams) (*ent.UsageLog, error) {
	if params.Usage == nil {
		return nil, nil // No usage data to log
	}

	// Calculate cost if price is configured
	var (
		totalCost        *float64
		costItems        []objects.CostItem
		priceReferenceID string
	)

	if captured, ok := ctx.Value(observationUsageCostKey{}).(observationUsageCost); ok {
		costItems, totalCost, priceReferenceID = captured.items, captured.total, captured.referenceID
	} else {
		costItems, totalCost, priceReferenceID = s.computeUsageCost(ctx, params.ChannelID, params.ActualModelID, params.Usage)
	}

	saveUsageLog := func(saveCtx context.Context) (*ent.UsageLog, error) {
		client := s.entFromContext(saveCtx)
		mut := client.UsageLog.Create().
			SetRequestID(params.RequestID).
			SetProjectID(params.ProjectID).
			SetModelID(params.ActualModelID).
			SetChannelID(params.ChannelID).
			SetPromptTokens(params.Usage.PromptTokens).
			SetCompletionTokens(params.Usage.CompletionTokens).
			SetTotalTokens(params.Usage.TotalTokens).
			SetSource(params.Source).
			SetFormat(params.Format).
			SetNillableTotalCost(totalCost).
			SetCostItems(costItems)
		if capturedAt, ok := saveCtx.Value(observationUsageTimeKey{}).(time.Time); ok {
			mut.SetCreatedAt(capturedAt).SetUpdatedAt(capturedAt)
		}

		if params.APIKeyID != nil {
			mut = mut.SetAPIKeyID(*params.APIKeyID)
		} else if ctxAPIKey, ok := contexts.GetAPIKey(saveCtx); ok && ctxAPIKey != nil {
			mut = mut.SetAPIKeyID(ctxAPIKey.ID)
		}
		if params.Usage.PromptTokensDetails != nil {
			mut = mut.
				SetPromptAudioTokens(params.Usage.PromptTokensDetails.AudioTokens).
				SetPromptCachedTokens(params.Usage.PromptTokensDetails.CachedTokens).
				SetPromptWriteCachedTokens(params.Usage.PromptTokensDetails.WriteCachedTokens).
				SetPromptWriteCachedTokens5m(params.Usage.PromptTokensDetails.WriteCached5MinTokens).
				SetPromptWriteCachedTokens1h(params.Usage.PromptTokensDetails.WriteCached1HourTokens)
		}
		if params.Usage.CompletionTokensDetails != nil {
			mut = mut.
				SetCompletionAudioTokens(params.Usage.CompletionTokensDetails.AudioTokens).
				SetCompletionReasoningTokens(params.Usage.CompletionTokensDetails.ReasoningTokens).
				SetCompletionAcceptedPredictionTokens(params.Usage.CompletionTokensDetails.AcceptedPredictionTokens).
				SetCompletionRejectedPredictionTokens(params.Usage.CompletionTokensDetails.RejectedPredictionTokens)
		}
		if priceReferenceID != "" {
			mut = mut.SetCostPriceReferenceID(priceReferenceID)
		}
		return mut.Save(saveCtx)
	}

	// Managed Usage rows, their parent mark and their conservative delta share
	// the reconciliation state lock and one commit. This makes the GC projection
	// the serialization authority while allowing the compact row to soft-overrun.
	costBytes, _ := json.Marshal(costItems)
	var usageLog *ent.UsageLog
	managed, persistErr := s.SystemService.persistManagedObservabilityCore(
		ctx,
		"usage_log",
		managedUsageLogCharge(params.ActualModelID, params.Format, priceReferenceID, len(costBytes)),
		func(txCtx context.Context) error {
			if lockErr := lockRequestGroup(txCtx, s.entFromContext(txCtx), params.RequestID); lockErr != nil {
				return fmt.Errorf("%w: %w", errUsageLogMarkStage, lockErr)
			}
			return nil
		},
		func(txCtx context.Context, managed bool) error {
			var saveErr error
			usageLog, saveErr = saveUsageLog(txCtx)
			if saveErr != nil {
				return fmt.Errorf("%w: %w", errUsageLogInsertStage, saveErr)
			}
			if managed {
				if s.afterManagedCoreInsertForTest != nil {
					s.afterManagedCoreInsertForTest()
				}
				if _, markErr := s.entFromContext(txCtx).Request.UpdateOneID(params.RequestID).SetManagedObservability(true).Save(txCtx); markErr != nil {
					return fmt.Errorf("%w: %w", errUsageLogMarkStage, markErr)
				}
			}
			return nil
		},
	)
	if persistErr == nil && ent.TxFromContext(ctx) == nil {
		usageLog.Unwrap()
	}
	if persistErr != nil {
		if errors.Is(persistErr, errUsageLogInsertStage) {
			return nil, fmt.Errorf("failed to create usage log: %w", persistErr)
		}
		if !errors.Is(persistErr, errManagedCoreAccounting) && !errors.Is(persistErr, errUsageLogMarkStage) {
			return nil, fmt.Errorf("failed to commit usage log: %w", persistErr)
		}
		if ent.TxFromContext(ctx) != nil {
			return nil, fmt.Errorf("managed usage-log stage failed inside caller transaction: %w", persistErr)
		}

		component := "core_accounting:usage_log"
		if errors.Is(persistErr, errUsageLogMarkStage) {
			component = "usage_group_mark"
		}
		s.SystemService.RecordManagedObservabilityFailure(ctx, component, "failed")
		log.Warn(ctx, "Managed usage-log transaction degraded; preserving the core usage row", log.Cause(persistErr))

		var saveErr error
		usageLog, saveErr = saveUsageLog(ctx)
		if saveErr != nil {
			return nil, fmt.Errorf("failed to create usage log after managed accounting degradation: %w", saveErr)
		}
		if managed {
			if _, markErr := s.entFromContext(ctx).Request.UpdateOneID(params.RequestID).SetManagedObservability(true).Save(ctx); markErr != nil {
				s.SystemService.RecordManagedObservabilityFailure(ctx, "usage_group_mark", "failed")
				log.Warn(ctx, "Failed to mark degraded managed usage-log request group; core usage row was preserved", log.Cause(markErr))
			}
		}
	}

	if log.DebugEnabled(ctx) {
		log.Debug(ctx, "Created usage log",
			log.Int("usage_log_id", usageLog.ID),
			log.Int("request_id", params.RequestID),
			log.String("model_id", params.ActualModelID),
			log.Int64("total_tokens", params.Usage.TotalTokens),
		)
	}

	if s.OnUsageLogCreated != nil {
		s.OnUsageLogCreated()
	}

	return usageLog, nil
}

// CreateUsageLogFromRequest creates a usage log from request and response data.
func (s *UsageLogService) CreateUsageLogFromRequest(
	ctx context.Context,
	request *ent.Request,
	requestExec *ent.RequestExecution,
	usage *llm.Usage,
) (*ent.UsageLog, error) {
	if request == nil || usage == nil {
		return nil, nil
	}
	if scope := observationFromContext(ctx); scope != nil {
		// Serialize duplicate usage submissions before durable publication; the
		// existing per-generation submission marker remains the source of truth.
		scope.usageCaptureMu.Lock()
		defer scope.usageCaptureMu.Unlock()
		scope.writer.mu.Lock()
		alreadySubmitted := scope.usageSubmitted
		scope.writer.mu.Unlock()
		if alreadySubmitted {
			return nil, nil
		}
		if requestExec == nil {
			return nil, errors.New("usage observation requires an execution")
		}
		// Freeze values before returning to the response/stream owner.
		requestCopy := ent.Request{ID: request.ID, ProjectID: request.ProjectID, APIKeyID: request.APIKeyID, Source: request.Source, Format: request.Format, CreatedAt: request.CreatedAt, RequestHeaders: bytes.Clone(request.RequestHeaders)}
		if request.EvidenceDisposition != nil {
			disposition := *request.EvidenceDisposition
			requestCopy.EvidenceDisposition = &disposition
		}
		executionCopy := ent.RequestExecution{ChannelID: requestExec.ChannelID, ModelID: requestExec.ModelID}
		raw, err := json.Marshal(usage)
		if err != nil {
			return nil, err
		}
		var usageCopy llm.Usage
		if err := json.Unmarshal(raw, &usageCopy); err != nil {
			return nil, err
		}
		capturedAt := time.Now().UTC()
		// Prices are already held in the enabled-channel memory snapshot. Freeze
		// the cost now so a delayed write cannot reprice an earlier response.
		items, total, reference := s.computeUsageCost(ctx, executionCopy.ChannelID, executionCopy.ModelID, &usageCopy)
		scope.writer.mu.Lock()
		compactOnly := scope.compactOnly
		compactSvc := scope.writer.compact
		scope.writer.mu.Unlock()
		if compactOnly {
			var outbox *CompactAccountingOutbox
			if compactSvc != nil {
				outbox = compactSvc.Outbox()
			}
			scope.writer.mu.Lock()
			release := scope.compactRelease
			scope.compactRelease = nil
			degraded := scope.compactDegraded
			// One submission attempt per completed response, including a drop.
			scope.usageSubmitted = true
			scope.writer.mu.Unlock()
			if release != nil {
				release()
			}
			if degraded != nil || outbox == nil {
				if outbox != nil {
					outbox.recordDrop(ctx, degraded)
				} else {
					metrics.RecordManagedObservabilityFailure(ctx, "compact_accounting", "dropped")
					log.Warn(ctx, "Compact accounting unavailable; completed inference preserved")
				}
				return nil, nil
			}
			_, _ = outbox.Append(ctx, CompactUsageEvent{
				EventUUID:        scope.usageID,
				CapturedAt:       capturedAt,
				ProjectID:        requestCopy.ProjectID,
				APIKeyID:         requestCopy.APIKeyID,
				ChannelID:        executionCopy.ChannelID,
				ModelID:          executionCopy.ModelID,
				Source:           string(requestCopy.Source),
				Format:           requestCopy.Format,
				Usage:            usageCopy,
				TotalCost:        total,
				CostItems:        items,
				PriceReferenceID: reference,
			})
			return nil, nil
		}
		cost := observationUsageCost{items: items, total: total, referenceID: reference}
		pending := &observationPendingUsage{
			apiKeyID:  requestCopy.APIKeyID,
			modelID:   executionCopy.ModelID,
			createdAt: capturedAt,
			tokens:    usageCopy.TotalTokens,
			breakdown: extractTokenBreakdown(&usageCopy),
			cost:      total,
		}
		// Accounting owns explicit IDs and the frozen fact; it does not need
		// trace, routing, transport buffers or a selected provider credential.
		usageCtx := context.WithValue(context.Background(), observationPendingUsageKey{}, pending)
		costBytes, err := json.Marshal(items)
		if err != nil {
			return nil, err
		}
		pending.usageID = scope.usageID
		// Publication and handoff both belong to the bounded background writer.
		// No SQL or remote acknowledgement may hold up a provider response.
		// Once publication is acknowledged, retry only handoff: a missing pending
		// row means it was consumed, not that it needs insertion again.
		pendingAcknowledged := false
		err = scope.submitUsage(usageCtx, int64(len(raw)+len(costBytes)+len(reference)+len(requestCopy.Format)+len(requestCopy.RequestHeaders)+len(executionCopy.ModelID)), func(workerCtx context.Context) error {
			actualID, err := scope.resolve(requestCopy.ID)
			if scope.writer.node.Enabled {
				if !pendingAcknowledged {
					if err := scope.writer.publishPendingUsage(workerCtx, scope.usageID, &requestCopy, &executionCopy, usageCopy, capturedAt, cost); err != nil {
						return err
					}
					pendingAcknowledged = true
				}
				return scope.writer.handoffPendingUsage(workerCtx, scope.usageID, actualID, requestCopy.RequestHeaders)
			}
			if err != nil {
				// Standalone has no durable pending table contract, but its accepted
				// required job must also survive a lost optional parent. Reuse the
				// same nonce recovery in one transaction with the actual frozen usage.
				return s.RunInTransaction(workerCtx, func(txCtx context.Context) error {
					fact := &ent.PendingUsage{APIKeyID: requestCopy.APIKeyID, ProjectID: requestCopy.ProjectID,
						ChannelID: executionCopy.ChannelID, ModelID: executionCopy.ModelID, Source: string(requestCopy.Source),
						Format: requestCopy.Format, RequestCreatedAt: requestCopy.CreatedAt, CapturedAt: capturedAt,
						RequestObservationID: "usage:" + scope.usageID}
					if requestCopy.EvidenceDisposition != nil && requestCopy.EvidenceDisposition.ObservationID != "" {
						fact.RequestObservationID = requestCopy.EvidenceDisposition.ObservationID
					}
					id, err := scope.writer.recoverPendingRequest(txCtx, fact, requestCopy.RequestHeaders)
					if err != nil {
						return err
					}
					pending.requestID.Store(int64(id))
					exists, err := s.entFromContext(txCtx).UsageLog.Query().Where(usagelog.RequestIDEQ(id)).Exist(txCtx)
					if err != nil || exists {
						return err
					}
					txCtx = context.WithValue(txCtx, observationUsageTimeKey{}, capturedAt)
					txCtx = context.WithValue(txCtx, observationUsageCostKey{}, cost)
					_, err = s.CreateUsageLog(txCtx, CreateUsageLogParams{RequestID: id, ProjectID: fact.ProjectID,
						ChannelID: fact.ChannelID, ActualModelID: fact.ModelID, Usage: &usageCopy,
						Source: usagelog.Source(fact.Source), Format: fact.Format, APIKeyID: lo.ToPtr(fact.APIKeyID)})
					return err
				})
			}
			// A retry after an ambiguous commit observes the already-created row;
			pending.requestID.Store(int64(actualID))
			// this process-owned queue is the sole writer for this request handle.
			exists, err := s.entFromContext(workerCtx).UsageLog.Query().Where(usagelog.RequestIDEQ(actualID)).Exist(workerCtx)
			if err != nil || exists {
				if err == nil && s.OnUsageLogCreated != nil {
					s.OnUsageLogCreated()
				}
				return err
			}
			persistedRequest := requestCopy
			persistedRequest.ID = actualID
			workerCtx = context.WithValue(workerCtx, observationUsageTimeKey{}, capturedAt)
			workerCtx = context.WithValue(workerCtx, observationUsageCostKey{}, cost)
			_, err = s.CreateUsageLogFromRequest(workerCtx, &persistedRequest, &executionCopy, &usageCopy)
			return err
		})
		if err != nil {
			metrics.RecordManagedObservabilityFailure(ctx, "forwarding_accounting", "capture_not_admitted")
		}
		return nil, err
	}

	return s.CreateUsageLog(ctx, CreateUsageLogParams{
		RequestID:     request.ID,
		ProjectID:     request.ProjectID,
		ChannelID:     requestExec.ChannelID,
		ActualModelID: requestExec.ModelID,
		Usage:         usage,
		Source:        usagelog.Source(request.Source),
		Format:        request.Format,
		APIKeyID:      lo.ToPtr(request.APIKeyID),
	})
}

type (
	observationUsageTimeKey struct{}
	observationUsageCostKey struct{}
	observationUsageCost    struct {
		items       []objects.CostItem
		total       *float64
		referenceID string
	}
)
