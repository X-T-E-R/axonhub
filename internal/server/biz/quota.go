package biz

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xtime"
)

type QuotaWindow struct {
	Start        *time.Time
	End          *time.Time
	EndInclusive bool
}

type QuotaUsage struct {
	RequestCount int64
	TotalTokens  int64
	TotalCost    decimal.Decimal
}

type QuotaCheckResult struct {
	Allowed bool
	Message string
	Window  QuotaWindow
}

type QuotaResult struct {
	Window QuotaWindow
	Usage  QuotaUsage
}

type QuotaService struct {
	ent         *ent.Client
	system      *SystemService
	observation *ForwardingObservationWriter

	usageMu         sync.Mutex
	usageCache      map[string]quotaUsageCacheEntry
	dbDegradedUntil time.Time
}

type quotaUsageCacheEntry struct {
	usage    QuotaUsage
	window   QuotaWindow
	storedAt time.Time
	admitted map[int64]int64
}

const quotaUsageCacheMaxEntries = 8192
const quotaUsageDegradedBackoff = 15 * time.Second
const quotaUsageQueryTimeout = 1500 * time.Millisecond

func NewQuotaService(entClient *ent.Client, systemService *SystemService) *QuotaService {
	return &QuotaService{ent: entClient, system: systemService, usageCache: make(map[string]quotaUsageCacheEntry)}
}

func (s *QuotaService) CheckAPIKeyQuota(ctx context.Context, apiKeyID int, quota *objects.APIKeyQuota) (QuotaCheckResult, error) {
	if quota == nil {
		return QuotaCheckResult{Allowed: true}, nil
	}
	loc := s.system.TimeLocation(ctx)

	window, err := quotaWindow(xtime.UTCNow(), quota.Period, loc)
	if err != nil {
		return QuotaCheckResult{}, err
	}

	return s.checkAccountedQuotaForModels(ctx, apiKeyID, nil, "", quota, window, loc)
}

func (s *QuotaService) CheckAPIKeyModelQuota(ctx context.Context, apiKeyID int, modelIDs []string, quota *objects.APIKeyQuota) (QuotaCheckResult, error) {
	return s.CheckAPIKeyModelQuotaWithLabel(ctx, apiKeyID, modelIDs, quota, "")
}

func (s *QuotaService) CheckAPIKeyModelQuotaWithLabel(ctx context.Context, apiKeyID int, modelIDs []string, quota *objects.APIKeyQuota, label string) (QuotaCheckResult, error) {
	if quota == nil {
		return QuotaCheckResult{Allowed: true}, nil
	}
	normalizedModels := normalizeQuotaModelPatterns(modelIDs)
	loc := s.system.TimeLocation(ctx)

	window, err := quotaWindow(xtime.UTCNow(), quota.Period, loc)
	if err != nil {
		return QuotaCheckResult{}, err
	}

	return s.checkAccountedQuotaForModels(ctx, apiKeyID, normalizedModels, strings.TrimSpace(label), quota, window, loc)
}

func quotaDecision(quota *objects.APIKeyQuota, window QuotaWindow, usage QuotaUsage) QuotaCheckResult {
	return quotaDecisionForModels(quota, nil, "", window, time.UTC, usage)
}

func formatQuotaExceededMessage(metric, current, limit string, quota *objects.APIKeyQuota, modelIDs []string, label string, window QuotaWindow, loc *time.Location) string {
	var prefix string
	switch {
	case label != "":
		prefix = fmt.Sprintf("model quota %q ", label)
	case len(modelIDs) == 1:
		prefix = fmt.Sprintf("model %q ", modelIDs[0])
	case len(modelIDs) > 1:
		quoted := make([]string, len(modelIDs))
		for i, m := range modelIDs {
			quoted[i] = fmt.Sprintf("%q", m)
		}
		prefix = fmt.Sprintf("models [%s] ", strings.Join(quoted, ", "))
	}

	base := fmt.Sprintf("%s%s quota exceeded: %s/%s", prefix, metric, current, limit)
	scoped := label != "" || len(modelIDs) > 0

	switch quota.Period.Type {
	case objects.APIKeyQuotaPeriodTypeCalendarDuration:
		if quota.Period.CalendarDuration != nil {
			resetLoc := loc
			if resetLoc == nil {
				resetLoc = time.UTC
			}
			if window.End != nil {
				resetAt := window.End.In(resetLoc).Format(time.RFC3339)
				if scoped {
					return fmt.Sprintf("%s (calendar %s, resets at %s)", base, quota.Period.CalendarDuration.Unit, resetAt)
				}
				return fmt.Sprintf("%s (resets at %s)", base, resetAt)
			}
			if scoped {
				return fmt.Sprintf("%s (calendar %s)", base, quota.Period.CalendarDuration.Unit)
			}
		}
	case objects.APIKeyQuotaPeriodTypePastDuration:
		if scoped && quota.Period.PastDuration != nil {
			return fmt.Sprintf("%s (past %d %s)", base, quota.Period.PastDuration.Value, quota.Period.PastDuration.Unit)
		}
	case objects.APIKeyQuotaPeriodTypeAllTime:
		if scoped {
			return fmt.Sprintf("%s (all_time)", base)
		}
	}

	return base
}

func quotaDecisionForModels(quota *objects.APIKeyQuota, modelIDs []string, label string, window QuotaWindow, loc *time.Location, usage QuotaUsage) QuotaCheckResult {
	if quota.Requests != nil {
		reqCount := usage.RequestCount

		if reqCount >= *quota.Requests {
			return QuotaCheckResult{
				Allowed: false,
				Message: formatQuotaExceededMessage("requests", fmt.Sprintf("%d", reqCount), fmt.Sprintf("%d", *quota.Requests), quota, modelIDs, label, window, loc),
				Window:  window,
			}
		}
	}

	if quota.TotalTokens == nil && quota.Cost == nil {
		return QuotaCheckResult{
			Allowed: true,
			Window:  window,
		}
	}

	usageAgg := usage

	if quota.TotalTokens != nil && usageAgg.TotalTokens >= *quota.TotalTokens {
		return QuotaCheckResult{
			Allowed: false,
			Message: formatQuotaExceededMessage("total_tokens", fmt.Sprintf("%d", usageAgg.TotalTokens), fmt.Sprintf("%d", *quota.TotalTokens), quota, modelIDs, label, window, loc),
			Window:  window,
		}
	}

	if quota.Cost != nil && usageAgg.TotalCost.GreaterThanOrEqual(*quota.Cost) {
		return QuotaCheckResult{
			Allowed: false,
			Message: formatQuotaExceededMessage("cost", usageAgg.TotalCost.String(), quota.Cost.String(), quota, modelIDs, label, window, loc),
			Window:  window,
		}
	}

	return QuotaCheckResult{
		Allowed: true,
		Window:  window,
	}
}

func quotaDBUnavailable(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.EOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ETIMEDOUT) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (strings.HasPrefix(pgErr.Code, "08") || pgErr.Code == "57P01" || pgErr.Code == "57P02" || pgErr.Code == "57P03" || pgErr.Code == "53300") {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

func buildQuotaUsageCacheKey(apiKeyID int, modelIDs []string, quota *objects.APIKeyQuota) (string, error) {
	periodJSON, err := json.Marshal(quota.Period)
	if err != nil {
		return "", fmt.Errorf("marshal quota period: %w", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d", apiKeyID)
	if len(modelIDs) > 0 {
		modelsJSON, err := json.Marshal(modelIDs)
		if err != nil {
			return "", fmt.Errorf("marshal quota models: %w", err)
		}
		b.WriteString(":models=")
		b.Write(modelsJSON)
	}
	if quota.TokenWeights != nil {
		weightsJSON, err := json.Marshal(quota.TokenWeights)
		if err != nil {
			return "", fmt.Errorf("marshal quota token weights: %w", err)
		}
		b.WriteString(":weights=")
		b.Write(weightsJSON)
	}
	b.WriteByte(':')
	b.Write(periodJSON)
	return b.String(), nil
}

// checkAccountedQuotaForModels always reads live usage on healthy calls. While the
// breaker is open, serialize local request reservations against the last
// confirmed usage. Without a confirmed baseline this remains fail-open.
func (s *QuotaService) checkAccountedQuotaForModels(
	ctx context.Context,
	apiKeyID int,
	modelIDs []string,
	label string,
	quota *objects.APIKeyQuota,
	window QuotaWindow,
	loc *time.Location,
) (QuotaCheckResult, error) {
	if err := ctx.Err(); err != nil {
		return QuotaCheckResult{}, err
	}
	key, err := buildQuotaUsageCacheKey(apiKeyID, modelIDs, quota)
	if err != nil {
		return QuotaCheckResult{}, err
	}
	s.usageMu.Lock()
	if time.Now().Before(s.dbDegradedUntil) {
		decision, _ := s.degradedQuotaForModelsLocked(key, modelIDs, label, quota, window, loc, time.Now())
		s.usageMu.Unlock()
		return decision, nil
	}
	s.usageMu.Unlock()

	queryCtx, cancel := context.WithTimeout(ctx, quotaUsageQueryTimeout)
	defer cancel()
	usage, err := authz.RunWithSystemBypass(queryCtx, "quota-accounted-usage", func(bypassCtx context.Context) (QuotaUsage, error) {
		return s.accountedUsageForModels(bypassCtx, apiKeyID, modelIDs, quota.TokenWeights, window)
	})
	if err == nil {
		s.storeQuotaUsage(key, window, usage)
		return quotaDecisionForModels(quota, modelIDs, label, window, loc, usage), nil
	}
	if ctx.Err() != nil {
		return QuotaCheckResult{}, ctx.Err()
	}
	if !quotaDBUnavailable(err) {
		return QuotaCheckResult{}, err
	}
	s.usageMu.Lock()
	now := time.Now()
	tripped := !now.Before(s.dbDegradedUntil)
	if tripped {
		s.dbDegradedUntil = now.Add(quotaUsageDegradedBackoff)
	}
	decision, cached := s.degradedQuotaForModelsLocked(key, modelIDs, label, quota, window, loc, now)
	s.usageMu.Unlock()
	if tripped {
		log.Warn(ctx, "quota usage query degraded; serving cached usage", zap.Int("api_key_id", apiKeyID), zap.Strings("model_ids", modelIDs), zap.Bool("cached", cached), zap.Error(err))
	}
	return decision, nil
}

func (s *QuotaService) degradedQuotaLocked(key string, quota *objects.APIKeyQuota, window QuotaWindow, now time.Time) (QuotaCheckResult, bool) {
	return s.degradedQuotaForModelsLocked(key, nil, "", quota, window, time.UTC, now)
}

func (s *QuotaService) degradedQuotaForModelsLocked(key string, modelIDs []string, label string, quota *objects.APIKeyQuota, window QuotaWindow, loc *time.Location, now time.Time) (QuotaCheckResult, bool) {
	entry, ok := s.usageCache[key]
	if !ok {
		return QuotaCheckResult{Allowed: true, Window: window}, false
	}
	usage := entry.forWindow(quota.Period, window)
	// Second buckets bound the memory of rolling reservations by the number of
	// active seconds. Round the cutoff down so boundary use is not undercounted.
	if quota.Requests != nil {
		for second, count := range entry.admitted {
			if window.Start != nil && second < window.Start.Unix() {
				delete(entry.admitted, second)
				continue
			}
			usage.RequestCount += count
		}
	}
	decision := quotaDecisionForModels(quota, modelIDs, label, window, loc, usage)
	if decision.Allowed && quota.Requests != nil {
		bucket := now.Unix()
		switch quota.Period.Type {
		case objects.APIKeyQuotaPeriodTypeAllTime:
			bucket = 0
		case objects.APIKeyQuotaPeriodTypeCalendarDuration:
			bucket = window.Start.Unix()
		}
		if entry.admitted == nil {
			entry.admitted = make(map[int64]int64)
		}
		entry.admitted[bucket]++
		s.usageCache[key] = entry
	}
	return decision, true
}

func (e quotaUsageCacheEntry) forWindow(period objects.APIKeyQuotaPeriod, window QuotaWindow) QuotaUsage {
	if period.Type == objects.APIKeyQuotaPeriodTypeCalendarDuration &&
		(e.window.Start == nil || !e.window.Start.Equal(*window.Start) || !e.window.End.Equal(*window.End)) {
		return QuotaUsage{}
	}
	if period.Type == objects.APIKeyQuotaPeriodTypePastDuration &&
		(e.window.End == nil || window.Start.After(*e.window.End)) {
		return QuotaUsage{}
	}
	return e.usage
}

func (s *QuotaService) storeQuotaUsage(key string, window QuotaWindow, usage QuotaUsage) {
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	if s.usageCache == nil {
		s.usageCache = make(map[string]quotaUsageCacheEntry)
	}
	if _, exists := s.usageCache[key]; !exists && len(s.usageCache) >= quotaUsageCacheMaxEntries {
		var oldestKey string
		var oldest time.Time
		for candidate, entry := range s.usageCache {
			if oldestKey == "" || entry.storedAt.Before(oldest) {
				oldestKey, oldest = candidate, entry.storedAt
			}
		}
		delete(s.usageCache, oldestKey)
	}
	s.usageCache[key] = quotaUsageCacheEntry{usage: usage, window: window, storedAt: time.Now()}
}

// ProfileQuotaUsage is the per-profile quota usage of an API key, shared by the
// admin and OpenAPI GraphQL resolvers so the "iterate profiles → GetQuota" logic
// lives in one place.
type ProfileQuotaUsage struct {
	ProfileName string
	Quota       *objects.APIKeyQuota
	Window      QuotaWindow
	Usage       QuotaUsage
	ModelQuotas []ModelQuotaUsage
}

// ProfileQuotaUsages returns the realtime quota usage for every profile on the
// given API key that has a quota configured. The caller is responsible for
// loading the key (and thereby applying authorization); this method only reads
// usage aggregates for the key's id.
func (s *QuotaService) ProfileQuotaUsages(ctx context.Context, apiKey *ent.APIKey) ([]ProfileQuotaUsage, error) {
	if apiKey.Profiles == nil || len(apiKey.Profiles.Profiles) == 0 {
		return nil, nil
	}

	now := xtime.UTCNow()
	out := make([]ProfileQuotaUsage, 0, len(apiKey.Profiles.Profiles))

	for _, p := range apiKey.Profiles.Profiles {
		if p.Quota == nil {
			continue
		}

		res, err := s.GetQuota(ctx, apiKey.ID, p.Quota)
		if err != nil {
			return nil, err
		}

		var modelUsages []ModelQuotaUsage
		for _, mq := range p.ModelQuotas {
			if mq.Unlimited || mq.Quota == nil {
				continue
			}
			effectiveQuota, boostExpiresAt := EffectiveQuotaWithBoost(mq.Quota, mq.Boost, now)
			mres, err := s.GetModelQuota(ctx, apiKey.ID, mq.ModelIDs, effectiveQuota)
			if err != nil {
				return nil, err
			}
			modelUsages = append(modelUsages, ModelQuotaUsage{
				Source:         ModelQuotaSourceAPIKey,
				ProfileName:    p.Name,
				Label:          mq.Label,
				Mode:           mq.Mode.OrDefault(),
				ModelIDs:       slices.Clone(mq.ModelIDs),
				Quota:          effectiveQuota,
				Window:         mres.Window,
				Usage:          mres.Usage,
				BoostExpiresAt: boostExpiresAt,
			})
		}

		out = append(out, ProfileQuotaUsage{
			ProfileName: p.Name,
			Quota:       p.Quota,
			Window:      res.Window,
			Usage:       res.Usage,
			ModelQuotas: modelUsages,
		})
	}

	return out, nil
}

func (s *QuotaService) GetQuota(ctx context.Context, apiKeyID int, quota *objects.APIKeyQuota) (QuotaResult, error) {
	return s.GetModelQuota(ctx, apiKeyID, nil, quota)
}

func (s *QuotaService) GetModelQuota(ctx context.Context, apiKeyID int, modelIDs []string, quota *objects.APIKeyQuota) (QuotaResult, error) {
	if quota == nil {
		return QuotaResult{}, nil
	}

	normalizedModels := normalizeQuotaModelPatterns(modelIDs)
	loc := s.system.TimeLocation(ctx)

	window, err := quotaWindow(xtime.UTCNow(), quota.Period, loc)
	if err != nil {
		return QuotaResult{}, err
	}

	usage, err := authz.RunWithSystemBypass(ctx, "quota-accounted-usage", func(bypassCtx context.Context) (QuotaUsage, error) {
		return s.accountedUsageForModels(bypassCtx, apiKeyID, normalizedModels, quota.TokenWeights, window)
	})
	if err != nil {
		return QuotaResult{}, err
	}

	return QuotaResult{
		Window: window,
		Usage:  usage,
	}, nil
}

func quotaWindow(now time.Time, period objects.APIKeyQuotaPeriod, loc *time.Location) (QuotaWindow, error) {
	if loc == nil {
		loc = time.UTC
	}

	switch period.Type {
	case objects.APIKeyQuotaPeriodTypeAllTime:
		end := now
		return QuotaWindow{End: &end, EndInclusive: true}, nil
	case objects.APIKeyQuotaPeriodTypePastDuration:
		if period.PastDuration == nil {
			return QuotaWindow{}, fmt.Errorf("pastDuration is required")
		}

		if period.PastDuration.Value <= 0 {
			return QuotaWindow{}, fmt.Errorf("pastDuration.value must be positive")
		}

		var d time.Duration

		switch period.PastDuration.Unit {
		case objects.APIKeyQuotaPastDurationUnitMinute:
			d = time.Duration(period.PastDuration.Value) * time.Minute
		case objects.APIKeyQuotaPastDurationUnitHour:
			d = time.Duration(period.PastDuration.Value) * time.Hour
		case objects.APIKeyQuotaPastDurationUnitDay:
			d = time.Duration(period.PastDuration.Value) * 24 * time.Hour
		default:
			return QuotaWindow{}, fmt.Errorf("unknown pastDuration.unit: %s", period.PastDuration.Unit)
		}

		start := now.Add(-d)
		end := now

		return QuotaWindow{Start: &start, End: &end, EndInclusive: true}, nil
	case objects.APIKeyQuotaPeriodTypeCalendarDuration:
		if period.CalendarDuration == nil {
			return QuotaWindow{}, fmt.Errorf("calendarDuration is required")
		}

		switch period.CalendarDuration.Unit {
		case objects.APIKeyQuotaCalendarDurationUnitDay:
			nowLocal := now.In(loc)
			startLocal := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
			endLocal := startLocal.AddDate(0, 0, 1)
			start := startLocal.UTC()
			end := endLocal.UTC()

			return QuotaWindow{Start: &start, End: &end}, nil
		case objects.APIKeyQuotaCalendarDurationUnitWeek:
			nowLocal := now.In(loc)
			daysSinceMonday := (int(nowLocal.Weekday()) + 6) % 7
			startLocal := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -daysSinceMonday)
			endLocal := startLocal.AddDate(0, 0, 7)
			start := startLocal.UTC()
			end := endLocal.UTC()

			return QuotaWindow{Start: &start, End: &end}, nil
		case objects.APIKeyQuotaCalendarDurationUnitMonth:
			nowLocal := now.In(loc)
			startLocal := time.Date(nowLocal.Year(), nowLocal.Month(), 1, 0, 0, 0, 0, loc)
			endLocal := startLocal.AddDate(0, 1, 0)
			start := startLocal.UTC()
			end := endLocal.UTC()

			return QuotaWindow{Start: &start, End: &end}, nil
		default:
			return QuotaWindow{}, fmt.Errorf("unknown calendarDuration.unit: %s", period.CalendarDuration.Unit)
		}
	default:
		return QuotaWindow{}, fmt.Errorf("unknown period.type: %s", period.Type)
	}
}

func (s *QuotaService) requestCount(ctx context.Context, apiKeyID int, window QuotaWindow) (int64, error) {
	q := s.ent.UsageLog.Query().Where(usagelog.APIKeyIDEQ(apiKeyID))

	if window.Start != nil {
		q = q.Where(usagelog.CreatedAtGTE(*window.Start))
	}

	if window.End != nil {
		if window.EndInclusive {
			q = q.Where(usagelog.CreatedAtLTE(*window.End))
		} else {
			q = q.Where(usagelog.CreatedAtLT(*window.End))
		}
	}

	n, err := q.Count(ctx)
	if err != nil {
		return 0, err
	}

	return int64(n), nil
}

type usageAggResult struct {
	TotalTokens int64
	TotalCost   decimal.Decimal
	Breakdown   quotaTokenBreakdown
}

func (s *QuotaService) usageLogSummaryForModels(
	ctx context.Context,
	apiKeyID int,
	modelIDs []string,
	needBreakdown bool,
	window QuotaWindow,
) (int64, usageAggResult, error) {
	q := s.ent.UsageLog.Query().Where(usagelog.APIKeyIDEQ(apiKeyID))
	if window.Start != nil {
		q = q.Where(usagelog.CreatedAtGTE(*window.Start))
	}
	if window.End != nil {
		if window.EndInclusive {
			q = q.Where(usagelog.CreatedAtLTE(*window.End))
		} else {
			q = q.Where(usagelog.CreatedAtLT(*window.End))
		}
	}

	needGoFilter := len(modelIDs) > 0 && hasBracketGlob(modelIDs)
	applyFilter := func(sel *sql.Selector) {
		if len(modelIDs) > 0 && !needGoFilter {
			applyModelPatternsSQL(sel, usagelog.FieldModelID, modelIDs)
		}
	}

	uncachedExpr := func(sel *sql.Selector) string {
		diff := fmt.Sprintf("%s - COALESCE(%s, 0) - COALESCE(%s, 0)",
			sel.C(usagelog.FieldPromptTokens),
			sel.C(usagelog.FieldPromptCachedTokens),
			sel.C(usagelog.FieldPromptWriteCachedTokens),
		)
		return fmt.Sprintf("COALESCE(SUM(CASE WHEN %s > 0 THEN %s ELSE 0 END), 0)", diff, diff)
	}

	if needGoFilter {
		if needBreakdown {
			type row struct {
				ModelID       string  `json:"model_id"`
				RequestCount  int64   `json:"request_count"`
				UncachedInput int64   `json:"uncached_input"`
				OutputTokens  int64   `json:"output_tokens"`
				CacheRead     int64   `json:"cache_read"`
				CacheWrite    int64   `json:"cache_write"`
				TotalCost     float64 `json:"total_cost"`
			}
			var rows []row
			err := q.Modify(func(sel *sql.Selector) {
				sel.Select(
					sel.C(usagelog.FieldModelID),
					sql.As(sql.Count("*"), "request_count"),
					sql.As(uncachedExpr(sel), "uncached_input"),
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldCompletionTokens)), "output_tokens"),
					sql.As(fmt.Sprintf("COALESCE(SUM(COALESCE(%s, 0)), 0)", sel.C(usagelog.FieldPromptCachedTokens)), "cache_read"),
					sql.As(fmt.Sprintf("COALESCE(SUM(COALESCE(%s, 0)), 0)", sel.C(usagelog.FieldPromptWriteCachedTokens)), "cache_write"),
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldTotalCost)), "total_cost"),
				).GroupBy(sel.C(usagelog.FieldModelID))
			}).Scan(ctx, &rows)
			if err != nil {
				return 0, usageAggResult{}, err
			}
			var reqCount int64
			agg := usageAggResult{TotalCost: decimal.Zero}
			for _, r := range rows {
				if !matchesModelQuotaPatterns(r.ModelID, modelIDs) {
					continue
				}
				reqCount += r.RequestCount
				agg.Breakdown.add(quotaTokenBreakdown{
					uncachedInput: r.UncachedInput,
					output:        r.OutputTokens,
					cacheRead:     r.CacheRead,
					cacheWrite:    r.CacheWrite,
				})
				agg.TotalCost = agg.TotalCost.Add(decimal.NewFromFloat(r.TotalCost))
			}
			return reqCount, agg, nil
		}

		type row struct {
			ModelID      string  `json:"model_id"`
			RequestCount int64   `json:"request_count"`
			TotalTokens  int64   `json:"total_tokens"`
			TotalCost    float64 `json:"total_cost"`
		}
		var rows []row
		err := q.Modify(func(sel *sql.Selector) {
			sel.Select(
				sel.C(usagelog.FieldModelID),
				sql.As(sql.Count("*"), "request_count"),
				sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldTotalTokens)), "total_tokens"),
				sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldTotalCost)), "total_cost"),
			).GroupBy(sel.C(usagelog.FieldModelID))
		}).Scan(ctx, &rows)
		if err != nil {
			return 0, usageAggResult{}, err
		}
		var reqCount int64
		agg := usageAggResult{TotalCost: decimal.Zero}
		for _, r := range rows {
			if !matchesModelQuotaPatterns(r.ModelID, modelIDs) {
				continue
			}
			reqCount += r.RequestCount
			agg.TotalTokens += r.TotalTokens
			agg.TotalCost = agg.TotalCost.Add(decimal.NewFromFloat(r.TotalCost))
		}
		return reqCount, agg, nil
	}

	if needBreakdown {
		type row struct {
			RequestCount  int64   `json:"request_count"`
			UncachedInput int64   `json:"uncached_input"`
			OutputTokens  int64   `json:"output_tokens"`
			CacheRead     int64   `json:"cache_read"`
			CacheWrite    int64   `json:"cache_write"`
			TotalCost     float64 `json:"total_cost"`
		}
		var rows []row
		err := q.Modify(func(sel *sql.Selector) {
			applyFilter(sel)
			sel.Select(
				sql.As(sql.Count("*"), "request_count"),
				sql.As(uncachedExpr(sel), "uncached_input"),
				sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldCompletionTokens)), "output_tokens"),
				sql.As(fmt.Sprintf("COALESCE(SUM(COALESCE(%s, 0)), 0)", sel.C(usagelog.FieldPromptCachedTokens)), "cache_read"),
				sql.As(fmt.Sprintf("COALESCE(SUM(COALESCE(%s, 0)), 0)", sel.C(usagelog.FieldPromptWriteCachedTokens)), "cache_write"),
				sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldTotalCost)), "total_cost"),
			)
		}).Scan(ctx, &rows)
		if err != nil {
			return 0, usageAggResult{}, err
		}
		if len(rows) == 0 {
			return 0, usageAggResult{TotalCost: decimal.Zero}, nil
		}
		return rows[0].RequestCount, usageAggResult{
			TotalCost: decimal.NewFromFloat(rows[0].TotalCost),
			Breakdown: quotaTokenBreakdown{
				uncachedInput: rows[0].UncachedInput,
				output:        rows[0].OutputTokens,
				cacheRead:     rows[0].CacheRead,
				cacheWrite:    rows[0].CacheWrite,
			},
		}, nil
	}

	type row struct {
		RequestCount int64   `json:"request_count"`
		TotalTokens  int64   `json:"total_tokens"`
		TotalCost    float64 `json:"total_cost"`
	}
	var rows []row
	err := q.Modify(func(sel *sql.Selector) {
		applyFilter(sel)
		sel.Select(
			sql.As(sql.Count("*"), "request_count"),
			sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldTotalTokens)), "total_tokens"),
			sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldTotalCost)), "total_cost"),
		)
	}).Scan(ctx, &rows)
	if err != nil {
		return 0, usageAggResult{}, err
	}
	if len(rows) == 0 {
		return 0, usageAggResult{TotalCost: decimal.Zero}, nil
	}
	return rows[0].RequestCount, usageAggResult{
		TotalTokens: rows[0].TotalTokens,
		TotalCost:   decimal.NewFromFloat(rows[0].TotalCost),
	}, nil
}

func (s *QuotaService) usageAgg(ctx context.Context, apiKeyID int, window QuotaWindow, needTokens bool, needCost bool) (usageAggResult, error) {
	if !needTokens && !needCost {
		return usageAggResult{}, nil
	}

	queryAgg := func(q *ent.UsageLogQuery) (usageAggResult, error) {
		if window.Start != nil {
			q = q.Where(usagelog.CreatedAtGTE(*window.Start))
		}

		if window.End != nil {
			if window.EndInclusive {
				q = q.Where(usagelog.CreatedAtLTE(*window.End))
			} else {
				q = q.Where(usagelog.CreatedAtLT(*window.End))
			}
		}

		switch {
		case needTokens && needCost:
			type row struct {
				TotalTokens int64   `json:"total_tokens"`
				TotalCost   float64 `json:"total_cost"`
			}

			var rows []row

			err := q.Modify(func(s *sql.Selector) {
				s.Select(
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", s.C(usagelog.FieldTotalTokens)), "total_tokens"),
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", s.C(usagelog.FieldTotalCost)), "total_cost"),
				)
			}).Scan(ctx, &rows)
			if err != nil {
				return usageAggResult{}, err
			}

			if len(rows) == 0 {
				return usageAggResult{TotalCost: decimal.Zero}, nil
			}

			return usageAggResult{
				TotalTokens: rows[0].TotalTokens,
				TotalCost:   decimal.NewFromFloat(rows[0].TotalCost),
			}, nil
		case needTokens:
			type row struct {
				TotalTokens int64 `json:"total_tokens"`
			}

			var rows []row

			err := q.Modify(func(s *sql.Selector) {
				s.Select(
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", s.C(usagelog.FieldTotalTokens)), "total_tokens"),
				)
			}).Scan(ctx, &rows)
			if err != nil {
				return usageAggResult{}, err
			}

			if len(rows) == 0 {
				return usageAggResult{TotalCost: decimal.Zero}, nil
			}

			return usageAggResult{TotalTokens: rows[0].TotalTokens, TotalCost: decimal.Zero}, nil
		default:
			type row struct {
				TotalCost float64 `json:"total_cost"`
			}

			var rows []row

			err := q.Modify(func(s *sql.Selector) {
				s.Select(
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", s.C(usagelog.FieldTotalCost)), "total_cost"),
				)
			}).Scan(ctx, &rows)
			if err != nil {
				return usageAggResult{}, err
			}

			if len(rows) == 0 {
				return usageAggResult{TotalCost: decimal.Zero}, nil
			}

			return usageAggResult{TotalCost: decimal.NewFromFloat(rows[0].TotalCost)}, nil
		}
	}

	agg1, err := queryAgg(s.ent.UsageLog.Query().Where(usagelog.APIKeyIDEQ(apiKeyID)))
	if err != nil {
		return usageAggResult{}, err
	}

	//  Compatible with old usage log without api_key_id.
	//  DO NOT NEED FOR NOW.
	// agg2, err := queryAgg(s.ent.UsageLog.Query().Where(
	// 	usagelog.APIKeyIDIsNil(),
	// 	usagelog.HasRequestWith(request.APIKeyIDEQ(apiKeyID)),
	// ))
	// if err != nil {
	// 	return usageAggResult{}, err
	// }

	return usageAggResult{
		TotalTokens: agg1.TotalTokens, // + agg2.TotalTokens,
		TotalCost:   agg1.TotalCost,   // .Add(agg2.TotalCost),
	}, nil
}
