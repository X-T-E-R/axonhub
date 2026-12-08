package biz

import (
	"context"
	"math"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xtime"
	"github.com/looplj/axonhub/llm"
)

const (
	ModelQuotaSourceAPIKey  = "api_key"
	ModelQuotaSourceProject = "project"
)

type quotaTokenBreakdown struct {
	uncachedInput int64
	output        int64
	cacheRead     int64
	cacheWrite    int64
}

func (b quotaTokenBreakdown) isZero() bool {
	return b.uncachedInput == 0 && b.output == 0 && b.cacheRead == 0 && b.cacheWrite == 0
}

func (b *quotaTokenBreakdown) add(other quotaTokenBreakdown) {
	b.uncachedInput += other.uncachedInput
	b.output += other.output
	b.cacheRead += other.cacheRead
	b.cacheWrite += other.cacheWrite
}

// extractTokenBreakdown splits llm.Usage into uncached input, output, cache read,
// and cache write buckets using the same semantics as ComputeUsageCost (PromptTokens
// includes CachedTokens and WriteCachedTokens, clamped at 0).
func extractTokenBreakdown(usage *llm.Usage) quotaTokenBreakdown {
	if usage == nil {
		return quotaTokenBreakdown{}
	}
	var cacheRead, cacheWrite int64
	if usage.PromptTokensDetails != nil {
		cacheRead = usage.PromptTokensDetails.CachedTokens
		cacheWrite = usage.PromptTokensDetails.WriteCachedTokens
	}
	uncached := usage.PromptTokens - cacheRead - cacheWrite
	if uncached < 0 {
		uncached = 0
	}
	return quotaTokenBreakdown{
		uncachedInput: uncached,
		output:        usage.CompletionTokens,
		cacheRead:     cacheRead,
		cacheWrite:    cacheWrite,
	}
}

func applyTokenWeights(b quotaTokenBreakdown, w *objects.APIKeyQuotaTokenWeights) int64 {
	if w == nil {
		return b.uncachedInput + b.output + b.cacheRead + b.cacheWrite
	}
	wIn := 1.0
	if w.Input != nil {
		wIn = *w.Input
	}
	wOut := 1.0
	if w.Output != nil {
		wOut = *w.Output
	}
	wCR := 1.0
	if w.CacheRead != nil {
		wCR = *w.CacheRead
	}
	wCW := 1.0
	if w.CacheWrite != nil {
		wCW = *w.CacheWrite
	}
	weighted := float64(b.uncachedInput)*wIn +
		float64(b.output)*wOut +
		float64(b.cacheRead)*wCR +
		float64(b.cacheWrite)*wCW
	return int64(math.Round(weighted))
}

// EffectiveQuotaWithBoost applies an active boost (unexpired at now) to base.
// Only dimensions already bounded on base are boosted; expired or nil boosts leave base unchanged.
func EffectiveQuotaWithBoost(base *objects.APIKeyQuota, boost *objects.APIKeyQuotaBoost, now time.Time) (*objects.APIKeyQuota, *time.Time) {
	if base == nil {
		return nil, nil
	}
	if boost == nil || (boost.ExpiresAt != nil && !now.Before(*boost.ExpiresAt)) {
		return base, nil
	}
	eff := base.Clone()
	if eff.Requests != nil && boost.Requests != nil {
		v := *eff.Requests + *boost.Requests
		eff.Requests = &v
	}
	if eff.TotalTokens != nil && boost.TotalTokens != nil {
		v := *eff.TotalTokens + *boost.TotalTokens
		eff.TotalTokens = &v
	}
	if eff.Cost != nil && boost.Cost != nil {
		v := eff.Cost.Add(*boost.Cost)
		eff.Cost = &v
	}
	var expiresAt *time.Time
	if boost.ExpiresAt != nil {
		t := *boost.ExpiresAt
		expiresAt = &t
	}
	return eff, expiresAt
}

// normalizeQuotaModelPatterns trims, lowercases for dedup, and sorts patterns for canonical keys.
func normalizeQuotaModelPatterns(patterns []string) []string {
	if len(patterns) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(patterns))
	out := make([]string, 0, len(patterns))
	for _, raw := range patterns {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		lower := strings.ToLower(p)
		if _, ok := seen[lower]; ok {
			continue
		}
		seen[lower] = struct{}{}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i]) < strings.ToLower(out[j])
	})
	return out
}

func hasBracketGlob(patterns []string) bool {
	for _, p := range patterns {
		if strings.ContainsAny(p, "[]") {
			return true
		}
	}
	return false
}

// matchModelQuotaPattern performs case-insensitive exact or glob matching.
// For patterns containing only '*' and '?' wildcards (no character classes),
// '*' matches any sequence of runes (including '/') and '?' matches any single rune,
// aligning 1:1 with SQL LOWER(model_id) LIKE ... ESCAPE '!'.
// Patterns with '[...]' fall back to path.Match.
func matchModelQuotaPattern(modelID, pattern string) bool {
	lowerID := strings.ToLower(strings.TrimSpace(modelID))
	lowerPat := strings.ToLower(strings.TrimSpace(pattern))
	if lowerID == "" || lowerPat == "" {
		return false
	}
	if !strings.ContainsAny(lowerPat, "*?[") {
		return lowerID == lowerPat
	}
	if strings.Contains(lowerPat, "[") {
		matched, err := path.Match(lowerPat, lowerID)
		return err == nil && matched
	}
	return matchWildcardRunes([]rune(lowerPat), []rune(lowerID))
}

func matchWildcardRunes(pattern, text []rune) bool {
	pi, ti := 0, 0
	starIdx, matchIdx := -1, 0
	for ti < len(text) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == text[ti]) {
			pi++
			ti++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = ti
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			ti = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func matchesModelQuotaPatterns(modelID string, patterns []string) bool {
	for _, p := range patterns {
		if matchModelQuotaPattern(modelID, p) {
			return true
		}
	}
	return false
}

func globToSQLLike(pattern string) string {
	lower := strings.ToLower(strings.TrimSpace(pattern))
	var b strings.Builder
	b.Grow(len(lower) + 4)
	for _, r := range lower {
		switch r {
		case '!':
			b.WriteString("!!")
		case '%':
			b.WriteString("!%")
		case '_':
			b.WriteString("!_")
		case '*':
			b.WriteByte('%')
		case '?':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// applyModelPatternsSQL appends a portable LOWER(col) IN / LIKE predicate to s.
// It returns true if any pattern uses character-class brackets ([...]) and therefore
// requires Go-side filtering via matchesModelQuotaPatterns.
func applyModelPatternsSQL(s *entsql.Selector, col string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	if hasBracketGlob(patterns) {
		return true
	}

	var exactLower []string
	var likePatterns []string
	for _, raw := range patterns {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		if strings.ContainsAny(p, "*?") {
			likePatterns = append(likePatterns, globToSQLLike(p))
		} else {
			exactLower = append(exactLower, p)
		}
	}

	colRef := s.C(col)
	var preds []*entsql.Predicate
	if len(exactLower) > 0 {
		vals := exactLower
		preds = append(preds, entsql.P(func(b *entsql.Builder) {
			b.WriteString("LOWER(").WriteString(colRef).WriteString(") IN (")
			for i, v := range vals {
				if i > 0 {
					b.WriteString(", ")
				}
				b.Arg(v)
			}
			b.WriteByte(')')
		}))
	}
	for _, lp := range likePatterns {
		likePat := lp
		preds = append(preds, entsql.P(func(b *entsql.Builder) {
			b.WriteString("LOWER(").WriteString(colRef).WriteString(") LIKE ").Arg(likePat).WriteString(" ESCAPE '!'")
		}))
	}
	if len(preds) == 1 {
		s.Where(preds[0])
	} else if len(preds) > 1 {
		s.Where(entsql.Or(preds...))
	}
	return false
}

// ResolveEffectiveModelQuotas returns the effective model quota rules governing modelID
// for apiKey using 2-level precedence:
//  1. If any rule in apiKey's active profile matches modelID, key-level rules take full
//     precedence over project-level defaults (and an unlimited:true match exempts modelID).
//  2. Otherwise, matching rules from apiKey.Edges.Project's active profile apply.
//  3. When no rule matches (or key-level exempts modelID), returns nil for zero-overhead pass-through.
func ResolveEffectiveModelQuotas(apiKey *ent.APIKey, modelID string) []objects.APIKeyModelQuota {
	if apiKey == nil || strings.TrimSpace(modelID) == "" {
		return nil
	}

	if keyProfile := apiKey.GetActiveProfile(); keyProfile != nil && len(keyProfile.ModelQuotas) > 0 {
		var matched []objects.APIKeyModelQuota
		keyMatched := false
		for _, rule := range keyProfile.ModelQuotas {
			if !matchesModelQuotaPatterns(modelID, rule.ModelIDs) {
				continue
			}
			keyMatched = true
			if rule.Unlimited {
				return nil
			}
			if rule.Quota != nil {
				matched = append(matched, rule)
			}
		}
		if keyMatched {
			return matched
		}
	}

	if projProfile := apiKey.Edges.Project.GetActiveProfile(); projProfile != nil && len(projProfile.ModelQuotas) > 0 {
		var matched []objects.APIKeyModelQuota
		for _, rule := range projProfile.ModelQuotas {
			if rule.Unlimited || rule.Quota == nil {
				continue
			}
			if matchesModelQuotaPatterns(modelID, rule.ModelIDs) {
				matched = append(matched, rule)
			}
		}
		return matched
	}

	return nil
}

// ModelQuotaUsage is the realtime quota usage for one effective per-model quota rule.
type ModelQuotaUsage struct {
	Source           string
	ProfileName      string
	Label            string
	Mode             objects.APIKeyQuotaMode
	ModelIDs         []string
	ExcludedModelIDs []string
	Quota            *objects.APIKeyQuota
	Window           QuotaWindow
	Usage            QuotaUsage
	BoostExpiresAt   *time.Time
}

func globLiteralPrefix(pattern string) string {
	idx := strings.IndexAny(pattern, "*?[")
	if idx < 0 {
		return pattern
	}
	return pattern[:idx]
}

// patternsMayIntersect reports whether two model patterns (exact or glob) could match a common model.
func patternsMayIntersect(a, b string) bool {
	if matchModelQuotaPattern(a, b) || matchModelQuotaPattern(b, a) {
		return true
	}
	la, lb := strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if la == "" || lb == "" {
		return false
	}
	if strings.ContainsAny(la, "*?[") && strings.ContainsAny(lb, "*?[") {
		pa, pb := globLiteralPrefix(la), globLiteralPrefix(lb)
		return strings.HasPrefix(pa, pb) || strings.HasPrefix(pb, pa)
	}
	return false
}

func collectExcludedModelPatterns(rulePatterns, keyOverridePatterns []string) []string {
	excluded := make([]string, 0)
	if len(keyOverridePatterns) == 0 || len(rulePatterns) == 0 {
		return excluded
	}
	seen := make(map[string]struct{}, len(keyOverridePatterns))
	for _, kp := range keyOverridePatterns {
		trimmed := strings.TrimSpace(kp)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			continue
		}
		for _, rp := range rulePatterns {
			if patternsMayIntersect(trimmed, rp) {
				seen[key] = struct{}{}
				excluded = append(excluded, trimmed)
				break
			}
		}
	}
	return excluded
}

// EffectiveModelQuotaUsages resolves all effective non-unlimited model quota rules
// for apiKey (combining active APIKeyProfile overrides with inherited ProjectProfile defaults)
// and computes realtime usage for each rule.
func (s *QuotaService) EffectiveModelQuotaUsages(ctx context.Context, apiKey *ent.APIKey) ([]ModelQuotaUsage, error) {
	if apiKey == nil {
		return nil, nil
	}

	proj := apiKey.Edges.Project
	if proj == nil && apiKey.ProjectID != 0 {
		loaded, err := authz.RunWithSystemBypass(ctx, "quota-effective-project", func(bypassCtx context.Context) (*ent.Project, error) {
			return s.ent.Project.Get(bypassCtx, apiKey.ProjectID)
		})
		if err != nil {
			if !ent.IsNotFound(err) {
				return nil, err
			}
		} else {
			proj = loaded
		}
	}

	now := xtime.UTCNow()
	var out []ModelQuotaUsage
	var keyOverridePatterns []string

	if keyProfile := apiKey.GetActiveProfile(); keyProfile != nil && len(keyProfile.ModelQuotas) > 0 {
		for _, rule := range keyProfile.ModelQuotas {
			keyOverridePatterns = append(keyOverridePatterns, rule.ModelIDs...)
		}
		for _, rule := range keyProfile.ModelQuotas {
			if rule.Unlimited || rule.Quota == nil {
				continue
			}
			effectiveQuota, boostExpiresAt := EffectiveQuotaWithBoost(rule.Quota, rule.Boost, now)
			res, err := s.GetModelQuota(ctx, apiKey.ID, rule.ModelIDs, effectiveQuota)
			if err != nil {
				return nil, err
			}
			out = append(out, ModelQuotaUsage{
				Source:           ModelQuotaSourceAPIKey,
				ProfileName:      keyProfile.Name,
				Label:            rule.Label,
				Mode:             rule.Mode.OrDefault(),
				ModelIDs:         slices.Clone(rule.ModelIDs),
				ExcludedModelIDs: make([]string, 0),
				Quota:            effectiveQuota,
				Window:           res.Window,
				Usage:            res.Usage,
				BoostExpiresAt:   boostExpiresAt,
			})
		}
	}

	if projProfile := proj.GetActiveProfile(); projProfile != nil && len(projProfile.ModelQuotas) > 0 {
		for _, rule := range projProfile.ModelQuotas {
			if rule.Unlimited || rule.Quota == nil {
				continue
			}
			remaining := make([]string, 0, len(rule.ModelIDs))
			for _, pat := range rule.ModelIDs {
				if len(keyOverridePatterns) > 0 && matchesModelQuotaPatterns(pat, keyOverridePatterns) {
					continue
				}
				remaining = append(remaining, pat)
			}
			if len(remaining) == 0 {
				continue
			}
			excluded := collectExcludedModelPatterns(remaining, keyOverridePatterns)
			effectiveQuota, boostExpiresAt := EffectiveQuotaWithBoost(rule.Quota, rule.Boost, now)
			res, err := s.GetModelQuota(ctx, apiKey.ID, remaining, effectiveQuota)
			if err != nil {
				return nil, err
			}
			out = append(out, ModelQuotaUsage{
				Source:           ModelQuotaSourceProject,
				ProfileName:      projProfile.Name,
				Label:            rule.Label,
				Mode:             rule.Mode.OrDefault(),
				ModelIDs:         remaining,
				ExcludedModelIDs: excluded,
				Quota:            effectiveQuota,
				Window:           res.Window,
				Usage:            res.Usage,
				BoostExpiresAt:   boostExpiresAt,
			})
		}
	}

	return out, nil
}
