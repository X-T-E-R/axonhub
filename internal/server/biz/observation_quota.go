package biz

import (
	"context"
	"database/sql"
	"slices"
	"sync/atomic"
	"time"

	"entgo.io/ent/dialect"
	"github.com/shopspring/decimal"

	"github.com/looplj/axonhub/internal/ent/pendingusage"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/objects"
)

type (
	observationPendingUsageKey struct{}
	observationPendingUsage    struct {
		usageID   string
		apiKeyID  int
		modelID   string
		createdAt time.Time
		tokens    int64
		breakdown quotaTokenBreakdown
		cost      *float64
		requestID atomic.Int64
	}
)

func (u *observationPendingUsage) effectiveBreakdown() quotaTokenBreakdown {
	if u.breakdown.isZero() && u.tokens > 0 {
		return quotaTokenBreakdown{uncachedInput: u.tokens}
	}
	return u.breakdown
}

func (s *QuotaService) accountedUsage(ctx context.Context, apiKeyID int, window QuotaWindow) (QuotaUsage, error) {
	return s.accountedUsageForModels(ctx, apiKeyID, nil, nil, window)
}

func (s *QuotaService) accountedUsageForModels(
	ctx context.Context,
	apiKeyID int,
	modelIDs []string,
	weights *objects.APIKeyQuotaTokenWeights,
	window QuotaWindow,
) (QuotaUsage, error) {
	var local []*observationPendingUsage
	clustered := s.observation != nil && s.observation.node.Enabled
	if s.observation != nil {
		s.observation.mu.Lock()
		for item := range s.observation.pendingRecords {
			if item.apiKeyID != apiKeyID {
				continue
			}
			if len(modelIDs) > 0 && !matchesModelQuotaPatterns(item.modelID, modelIDs) {
				continue
			}
			if window.Start != nil && item.createdAt.Before(*window.Start) ||
				window.End != nil && (item.createdAt.After(*window.End) || !window.EndInclusive && item.createdAt.Equal(*window.End)) {
				continue
			}
			local = append(local, item)
		}
		s.observation.mu.Unlock()
	}
	reader := s
	if clustered || len(local) > 0 {
		opts := &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}
		if s.ent.Driver().Dialect() == dialect.SQLite {
			opts.Isolation = sql.LevelSerializable
		}
		tx, err := s.ent.BeginTx(ctx, opts)
		if err != nil {
			return QuotaUsage{}, err
		}
		defer func() { _ = tx.Rollback() }()
		reader = &QuotaService{ent: tx.Client(), system: s.system}
	}

	count, agg, err := reader.usageLogSummaryForModels(ctx, apiKeyID, modelIDs, weights != nil, window)
	if err != nil {
		return QuotaUsage{}, err
	}
	result := QuotaUsage{RequestCount: count, TotalTokens: agg.TotalTokens, TotalCost: agg.TotalCost}
	totalBreakdown := agg.Breakdown

	if clustered {
		pending, pendingBreakdown, err := reader.durablePendingUsageForModels(ctx, apiKeyID, modelIDs, weights, window)
		if err != nil {
			return QuotaUsage{}, err
		}
		result.RequestCount += pending.RequestCount
		result.TotalTokens += pending.TotalTokens
		result.TotalCost = result.TotalCost.Add(pending.TotalCost)
		totalBreakdown.add(pendingBreakdown)
	}
	// Keep local facts captured before opening the SQL snapshot, even if their
	// writer finishes meanwhile. Check both durable forms in that same snapshot
	// so a fact moving from memory to pending to final is counted exactly once.
	var published []string
	var written []int
	requestIDs := make([]int, len(local))
	var usageIDs []string
	for i, fact := range local {
		if clustered && fact.usageID != "" {
			usageIDs = append(usageIDs, fact.usageID)
		}
		if id := int(fact.requestID.Load()); id != 0 {
			requestIDs[i] = id
			written = append(written, id)
		}
	}
	if len(usageIDs) > 0 {
		published, err = reader.ent.PendingUsage.Query().Where(pendingusage.IDIn(usageIDs...)).IDs(ctx)
		if err != nil {
			return QuotaUsage{}, err
		}
	}
	var persisted []int
	if len(written) > 0 {
		if err := reader.ent.UsageLog.Query().Where(usagelog.APIKeyIDEQ(apiKeyID), usagelog.RequestIDIn(written...)).Select(usagelog.FieldRequestID).Scan(ctx, &persisted); err != nil {
			return QuotaUsage{}, err
		}
	}
	for i, fact := range local {
		if slices.Contains(published, fact.usageID) || slices.Contains(persisted, requestIDs[i]) {
			continue
		}
		result.RequestCount++
		if weights != nil {
			totalBreakdown.add(fact.effectiveBreakdown())
		} else {
			result.TotalTokens += fact.tokens
		}
		if fact.cost != nil {
			result.TotalCost = result.TotalCost.Add(decimal.NewFromFloat(*fact.cost))
		}
	}
	if weights != nil {
		result.TotalTokens = applyTokenWeights(totalBreakdown, weights)
	}
	return result, nil
}
