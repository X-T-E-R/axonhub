package biz

import (
	"context"
	"fmt"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcontext"
)

func (svc *ChannelService) markChannelUnavailable(ctx context.Context, channelID int, responseStatusCode int, threshold int, actualCount int) {
	ctx, cancel := xcontext.DetachWithTimeout(ctx, 10*time.Second)
	defer cancel()

	// Only disable channels that are currently enabled to avoid repeated disabling
	// of the same channel under sustained error traffic, which would keep resetting
	// the cache debounce timer and prevent the cache from ever refreshing.
	affected, err := svc.db.Channel.Update().
		Where(
			channel.ID(channelID),
			channel.StatusEQ(channel.StatusEnabled),
		).
		SetStatus(channel.StatusDisabled).
		SetErrorMessage(deriveErrorMessage(responseStatusCode)).
		Save(ctx)
	if err != nil {
		log.Error(ctx, "Failed to disable channel on unrecoverable error",
			log.Int("channel_id", channelID),
			log.Int("error_code", responseStatusCode),
			log.Cause(err),
		)

		return
	}

	if affected == 0 {
		log.Debug(ctx, "Channel already disabled, skipping",
			log.Int("channel_id", channelID),
			log.Int("error_code", responseStatusCode),
		)

		// Another instance may have already disabled the channel in DB while this
		// instance still serves it from a stale in-memory cache. Force a local
		// refresh so candidate selection stops using the channel immediately.
		if err := svc.enabledChannelsCache.Load(ctx, true); err != nil {
			log.Warn(ctx, "Failed to refresh local cache for already-disabled channel",
				log.Int("channel_id", channelID),
				log.Cause(err),
			)
		}

		return
	}

	log.Warn(ctx, "Channel disabled due to unrecoverable error",
		log.Int("channel_id", channelID),
		log.Int("error_code", responseStatusCode),
	)

	// Fetch the updated channel for webhook notification
	updatedChannel, err := svc.db.Channel.Get(ctx, channelID)
	if err != nil {
		log.Error(ctx, "Failed to fetch disabled channel for webhook notification",
			log.Int("channel_id", channelID),
			log.Cause(err),
		)
	} else {
		notifyCtx := context.WithoutCancel(ctx)
		go svc.WebhookNotifier.NotifyChannelAutoDisabled(notifyCtx, ChannelAutoDisabledEvent{
			ChannelID:       updatedChannel.ID,
			ChannelName:     updatedChannel.Name,
			ChannelProvider: updatedChannel.Type.String(),
			ChannelBaseURL:  updatedChannel.BaseURL,
			ChannelStatus:   updatedChannel.Status.String(),
			StatusCode:      responseStatusCode,
			Threshold:       threshold,
			ActualCount:     actualCount,
			Reason:          deriveErrorMessage(responseStatusCode),
			OccurredAt:      time.Now(),
		})
	}

	// Synchronously reload the local cache to immediately stop selecting this channel.
	// This avoids the debounce delay that could keep the disabled channel in the candidate pool.
	if err := svc.enabledChannelsCache.Load(ctx, true); err != nil {
		log.Warn(ctx, "Failed to synchronously reload channels after auto-disable",
			log.Int("channel_id", channelID),
			log.Cause(err),
		)
	}

	// Also notify other instances via the watcher for cross-instance cache invalidation.
	svc.asyncReloadChannels()
}

// checkAndHandleChannelError checks if the channel should be disabled based on the error status code.
func (svc *ChannelService) checkAndHandleChannelError(ctx context.Context, perf *PerformanceRecord, policy *RetryPolicy) bool {
	for _, statusConfig := range policy.AutoDisableChannel.Statuses {
		if statusConfig.Status != perf.ResponseStatusCode {
			continue
		}

		svc.channelErrorCountsLock.Lock()

		if svc.channelErrorCounts[perf.ChannelID] == nil {
			svc.channelErrorCounts[perf.ChannelID] = make(map[int]int)
		}

		svc.channelErrorCounts[perf.ChannelID][perf.ResponseStatusCode]++
		count := svc.channelErrorCounts[perf.ChannelID][perf.ResponseStatusCode]
		svc.channelErrorCountsLock.Unlock()

		if count >= statusConfig.Times {
			svc.markChannelUnavailable(ctx, perf.ChannelID, perf.ResponseStatusCode, statusConfig.Times, count)
			svc.channelErrorCountsLock.Lock()
			delete(svc.channelErrorCounts, perf.ChannelID)
			svc.channelErrorCountsLock.Unlock()

			return true
		}
	}

	return false
}

// checkAndHandleAPIKeyError checks if the API key should be disabled based on the error status code.
// Returns true if the API key was disabled.
func (svc *ChannelService) checkAndHandleAPIKeyError(ctx context.Context, perf *PerformanceRecord, policy *RetryPolicy) bool {
	ownerID := perf.CredentialOwnerID
	if ownerID == 0 {
		ownerID = perf.ChannelID
		if ch := svc.GetEnabledChannel(perf.ChannelID); ch != nil {
			ownerID = ch.CredentialOwnerID()
		}
	}
	for _, statusConfig := range policy.AutoDisableChannel.Statuses {
		if statusConfig.Status != perf.ResponseStatusCode {
			continue
		}

		count := svc.incrementAPIKeyFailureCount(ownerID, perf.APIKey, perf.ResponseStatusCode)

		if count >= statusConfig.Times {
			reason := fmt.Sprintf("Auto-disabled after %d consecutive errors with status %d", count, perf.ResponseStatusCode)
			if err := svc.DisableAPIKey(ctx, ownerID, perf.APIKey, perf.ResponseStatusCode, reason); err != nil {
				log.Error(ctx, "Failed to disable API key",
					log.Int("channel_id", perf.ChannelID),
					log.Int("error_code", perf.ResponseStatusCode),
					log.Cause(err),
				)

				return false
			}

			svc.apiKeyErrorCountsLock.Lock()
			delete(svc.apiKeyErrorCounts[ownerID], perf.APIKey)
			svc.apiKeyErrorCountsLock.Unlock()

			return true
		}
	}

	return false
}

func (svc *ChannelService) handleRequestFailurePolicy(ctx context.Context, perf *PerformanceRecord, policy *RetryPolicy) bool {
	if perf == nil || policy == nil || perf.ResponseStatusCode == 0 {
		return false
	}
	if perf.KeyTargetOnly && perf.APIKey == "" {
		return false
	}

	channelCount := 0
	if !perf.KeyTargetOnly {
		channelCount = svc.incrementChannelFailureCount(perf.ChannelID, perf.ResponseStatusCode)
	}
	ch, err := svc.entFromContext(ctx).Channel.Get(ctx, perf.ChannelID)
	if err != nil {
		log.Warn(ctx, "failed to load channel for failure policy",
			log.Int("channel_id", perf.ChannelID),
			log.Cause(err),
		)

		return false
	}

	effective := resolveEffectiveFailurePolicy(policy, ch.Settings, !perf.KeyTargetOnly && perf.APIKey == "")
	if len(effective.KeyProfiles) == 0 && (perf.KeyTargetOnly || len(effective.ChannelProfiles) == 0) {
		return false
	}

	now := time.Now()
	routingChanged := false
	if perf.APIKey != "" {
		ownerID := perf.CredentialOwnerID
		if ownerID == 0 {
			ownerID = credentialOwnerID(ch)
		}
		keyProfiles := effective.KeyProfiles
		if perf.KeyTargetOnly && perf.RequireExprMatch && ownerID != perf.ChannelID {
			// Route-local classified 403 rules on a dependent channel must not
			// mutate a shared credential owner unless the owner itself explicitly
			// authorizes that rule.
			ownerRow, ownerErr := svc.entFromContext(ctx).Channel.Get(ctx, ownerID)
			if ownerErr != nil || ownerRow == nil {
				keyProfiles = nil
			} else {
				keyProfiles = resolveEffectiveFailurePolicy(policy, ownerRow.Settings, false).KeyProfiles
			}
		}
		keyID := objects.ChannelAPIKeyFingerprint(perf.APIKey)
		svc.credentialRecoveryMu.RLock()
		stale := svc.credentialRuntime.isStaleAfterRecovery(ownerID, keyID, perf.StartTime, perf.HasRecoveryGen, perf.RecoveryGen)
		keyCount := 0
		if !stale && len(keyProfiles) > 0 {
			keyCount = svc.incrementAPIKeyFailureCount(ownerID, perf.APIKey, perf.ResponseStatusCode)
		}
		svc.credentialRecoveryMu.RUnlock()
		if !stale && len(keyProfiles) > 0 {
			keyEvent := failurePolicyEvent{
				Source:         objects.FailurePolicyEventSourceRequestFailure,
				Target:         objects.FailurePolicyTargetKey,
				ChannelID:      ownerID,
				Key:            perf.APIKey,
				StatusCode:     perf.ResponseStatusCode,
				RequestMethod:  perf.RequestMethod,
				RequestPath:    perf.RequestPath,
				ErrorTag:       perf.ErrorTag,
				ErrorCode:      perf.ErrorCode,
				ErrorType:      perf.ErrorType,
				KeyTargetOnly:  perf.KeyTargetOnly,
				StartedAt:      perf.StartTime,
				HasRecoveryGen: perf.HasRecoveryGen,
				RecoveryGen:    perf.RecoveryGen,
				FailureCount:   keyCount,
				Reason:         deriveErrorMessage(perf.ResponseStatusCode),
				CheckedAt:      now,
			}
			matches := evaluateFailurePolicyProfilesWithOptions(keyProfiles, keyEvent, perf.RequireExprMatch, false)
			if len(matches) > 0 {
				changed, err := svc.applyFailurePolicyActions(ctx, keyEvent, summarizeFailurePolicyMatches(matches), matchesToFailurePolicyActions(matches), true)
				if err != nil {
					log.Error(ctx, "failed to apply key failure policy",
						log.Int("channel_id", perf.ChannelID),
						log.Int("error_code", perf.ResponseStatusCode),
						log.Cause(err),
					)
				}
				routingChanged = routingChanged || changed
				if changed {
					svc.apiKeyErrorCountsLock.Lock()
					delete(svc.apiKeyErrorCounts[ownerID], perf.APIKey)
					svc.apiKeyErrorCountsLock.Unlock()
				}
			}
		}
	}

	if !perf.KeyTargetOnly {
		channelEvent := failurePolicyEvent{
			Source:        objects.FailurePolicyEventSourceRequestFailure,
			Target:        objects.FailurePolicyTargetChannel,
			ChannelID:     perf.ChannelID,
			StatusCode:    perf.ResponseStatusCode,
			RequestMethod: perf.RequestMethod,
			RequestPath:   perf.RequestPath,
			ErrorTag:      perf.ErrorTag,
			ErrorCode:     perf.ErrorCode,
			ErrorType:     perf.ErrorType,
			FailureCount:  channelCount,
			Reason:        deriveErrorMessage(perf.ResponseStatusCode),
			CheckedAt:     now,
		}
		matches := evaluateFailurePolicyProfiles(effective.ChannelProfiles, channelEvent)
		if len(matches) > 0 {
			changed, err := svc.applyFailurePolicyActions(ctx, channelEvent, summarizeFailurePolicyMatches(matches), matchesToFailurePolicyActions(matches), true)
			if err != nil {
				log.Error(ctx, "failed to apply channel failure policy",
					log.Int("channel_id", perf.ChannelID),
					log.Int("error_code", perf.ResponseStatusCode),
					log.Cause(err),
				)
			}
			routingChanged = routingChanged || changed
			if changed {
				svc.channelErrorCountsLock.Lock()
				delete(svc.channelErrorCounts, perf.ChannelID)
				svc.channelErrorCountsLock.Unlock()
			}
		}
	}

	if routingChanged {
		reloadCtx, cancel := xcontext.DetachWithTimeout(ctx, 10*time.Second)
		if err := svc.enabledChannelsCache.Load(reloadCtx, true); err != nil {
			log.Warn(reloadCtx, "failed to synchronously reload channels after request failure policy",
				log.Int("channel_id", perf.ChannelID),
				log.Int("error_code", perf.ResponseStatusCode),
				log.Cause(err),
			)
		}
		cancel()

		svc.asyncReloadChannels()
	}

	return routingChanged
}

// ApplyInlineRequestFailurePolicy leaves distributed inference's policy writes
// to the background performance queue. Credential selection already excludes
// failed attempts locally before retrying.
func (svc *ChannelService) ApplyInlineRequestFailurePolicy(ctx context.Context, perf *PerformanceRecord) bool {
	if svc.executionSnapshotActive.Load() && svc.node.Enabled {
		return false
	}
	return svc.ApplyRequestFailurePolicy(ctx, perf)
}

func (svc *ChannelService) RecordRawHTTPFailure(ctx context.Context, perf *PerformanceRecord) {
	if svc.executionSnapshotActive.Load() && svc.node.Enabled {
		svc.AsyncRecordPerformance(ctx, perf)
		return
	}
	svc.ApplyRequestFailurePolicy(ctx, perf)
}

// ApplyRequestFailurePolicy evaluates request-time failure policy exactly once
// for a failed provider attempt. It is safe to call before asynchronous metrics
// recording so routing mutations are visible to retry selection immediately.
func (svc *ChannelService) ApplyRequestFailurePolicy(ctx context.Context, perf *PerformanceRecord) bool {
	if svc == nil || perf == nil || perf.Success || perf.Canceled || perf.ResponseStatusCode == 0 {
		return false
	}
	if perf.FailurePolicyHandled {
		return perf.FailurePolicyRoutingChanged
	}

	policyCtx, cancel := xcontext.DetachWithTimeout(ctx, 10*time.Second)
	defer cancel()
	policyCtx = authz.WithSystemBypass(policyCtx, "channel-request-failure-policy")
	policy := &RetryPolicy{}
	if svc.SystemService != nil {
		policy = svc.SystemService.RetryPolicyOrDefault(policyCtx)
	}
	perf.FailurePolicyRoutingChanged = svc.handleRequestFailurePolicy(policyCtx, perf, policy)
	perf.FailurePolicyHandled = true

	return perf.FailurePolicyRoutingChanged
}

func (svc *ChannelService) incrementChannelFailureCount(channelID int, status int) int {
	svc.channelErrorCountsLock.Lock()
	defer svc.channelErrorCountsLock.Unlock()

	if svc.channelErrorCounts[channelID] == nil {
		svc.channelErrorCounts[channelID] = make(map[int]int)
	}
	svc.channelErrorCounts[channelID][status]++

	return svc.channelErrorCounts[channelID][status]
}

func (svc *ChannelService) incrementAPIKeyFailureCount(channelID int, apiKey string, status int) int {
	svc.apiKeyErrorCountsLock.Lock()
	defer svc.apiKeyErrorCountsLock.Unlock()

	if svc.apiKeyErrorCounts[channelID] == nil {
		svc.apiKeyErrorCounts[channelID] = make(map[string]map[int]int)
	}
	if svc.apiKeyErrorCounts[channelID][apiKey] == nil {
		svc.apiKeyErrorCounts[channelID][apiKey] = make(map[int]int)
	}
	svc.apiKeyErrorCounts[channelID][apiKey][status]++

	return svc.apiKeyErrorCounts[channelID][apiKey][status]
}
