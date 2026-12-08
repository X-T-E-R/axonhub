package biz

import (
	"context"
	"database/sql"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/shopspring/decimal"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/pendingusage"
	"github.com/looplj/axonhub/internal/objects"
)

func (s *QuotaService) durablePendingUsage(ctx context.Context, keyID int, window QuotaWindow) (QuotaUsage, error) {
	usage, _, err := s.durablePendingUsageForModels(ctx, keyID, nil, nil, window)
	return usage, err
}

func (s *QuotaService) durablePendingUsageForModels(
	ctx context.Context,
	keyID int,
	modelIDs []string,
	weights *objects.APIKeyQuotaTokenWeights,
	window QuotaWindow,
) (QuotaUsage, quotaTokenBreakdown, error) {
	q := s.ent.PendingUsage.Query().Where(pendingusage.APIKeyIDEQ(keyID))
	if window.Start != nil {
		q.Where(pendingusage.CapturedAtGTE(*window.Start))
	}
	if window.End != nil {
		if window.EndInclusive {
			q.Where(pendingusage.CapturedAtLTE(*window.End))
		} else {
			q.Where(pendingusage.CapturedAtLT(*window.End))
		}
	}

	needGoFilter := false
	if len(modelIDs) > 0 {
		if hasBracketGlob(modelIDs) {
			needGoFilter = true
		} else {
			q.Modify(func(sel *entsql.Selector) {
				applyModelPatternsSQL(sel, pendingusage.FieldModelID, modelIDs)
			})
		}
	}

	if weights != nil || needGoFilter {
		rows, err := q.Select(
			pendingusage.FieldModelID,
			pendingusage.FieldUsage,
			pendingusage.FieldTotalTokens,
			pendingusage.FieldTotalCost,
		).All(ctx)
		if err != nil {
			return QuotaUsage{}, quotaTokenBreakdown{}, err
		}
		var result QuotaUsage
		var breakdown quotaTokenBreakdown
		for _, row := range rows {
			if needGoFilter && !matchesModelQuotaPatterns(row.ModelID, modelIDs) {
				continue
			}
			result.RequestCount++
			if weights != nil {
				b := extractTokenBreakdown(&row.Usage)
				if b.isZero() && row.TotalTokens > 0 {
					b.uncachedInput = row.TotalTokens
				}
				breakdown.add(b)
			} else {
				result.TotalTokens += row.TotalTokens
			}
			if row.TotalCost != nil {
				result.TotalCost = result.TotalCost.Add(decimal.NewFromFloat(*row.TotalCost))
			}
		}
		return result, breakdown, nil
	}

	var pending []struct {
		Count  int64           `json:"count"`
		Tokens int64           `json:"tokens"`
		Cost   sql.NullFloat64 `json:"cost"`
	}
	err := q.Aggregate(ent.As(ent.Count(), "count"), func(sel *entsql.Selector) string {
		return entsql.As("COALESCE(SUM("+sel.C(pendingusage.FieldTotalTokens)+"),0)", "tokens")
	}, ent.As(ent.Sum(pendingusage.FieldTotalCost), "cost")).Scan(ctx, &pending)
	if err != nil || len(pending) == 0 {
		return QuotaUsage{}, quotaTokenBreakdown{}, err
	}
	result := QuotaUsage{RequestCount: pending[0].Count, TotalTokens: pending[0].Tokens}
	if pending[0].Cost.Valid {
		result.TotalCost = decimal.NewFromFloat(pending[0].Cost.Float64)
	}
	return result, quotaTokenBreakdown{}, nil
}
