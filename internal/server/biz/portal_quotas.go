package biz

import (
	"context"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/objects"
)

var canonicalDurationWindowRe = regexp.MustCompile(`^[1-9][0-9]{0,2}[mhd]$`)

// PoolQuotas returns cropped, desensitized model-series availability and real
// rolling percentage windows for projectID. It reads strictly from the cached
// channel view and stored quota snapshots (zero live upstream probes, single
// batched Model/Quota lookup) and never exposes raw channel names, USD wallet
// balances, upstream key counts, or raw probe error strings.
func (s *PortalService) PoolQuotas(ctx context.Context, projectID int) ([]*objects.PortalSeriesQuota, error) {
	key, err := s.modelCatalogKey(ctx, projectID, nil)
	if err != nil {
		return nil, err
	}
	if key == nil {
		return []*objects.PortalSeriesQuota{}, nil
	}
	return s.PoolQuotasForKey(ctx, key)
}

// PoolQuotasForKey returns cropped, desensitized model-series availability,
// live channel-derived apiFormats, and real rolling percentage windows for an
// already-authenticated APIKey (e.g., Portal GraphQL or GET /v1/kiki/quota).
func (s *PortalService) PoolQuotasForKey(ctx context.Context, key *ent.APIKey) ([]*objects.PortalSeriesQuota, error) {
	if key == nil {
		return []*objects.PortalSeriesQuota{}, nil
	}

	bypassCtx := authz.WithSystemBypass(ctx, "portal-pool-quotas")
	settings, err := s.system.PortalSettings(bypassCtx)
	if err != nil {
		return nil, err
	}

	modelCtx := authz.WithSystemBypass(contexts.WithAPIKey(ctx, key), "portal-pool-quota-channels")
	available, err := s.models.ListEnabledModels(modelCtx)
	if err != nil {
		return nil, err
	}
	if len(available) == 0 {
		return []*objects.PortalSeriesQuota{}, nil
	}

	// Single batched Model query + in-memory channel matching (zero N+1 DB lookups).
	authorizedIDs, authorizedMeta, channelsByModel, allChannelsByID, err := s.resolveAuthorizedModelsAndChannelsBatch(modelCtx, key, available)
	if err != nil {
		return nil, err
	}

	type seriesDraft struct {
		slug           string
		title          string
		subtitle       string
		badge          string
		whenToUse      string
		expectedQuota  string
		statusOverride string
		autoDiscovered bool
		models         []string
		channels       []*Channel
	}

	matchedModelIDs := make(map[string]struct{})
	drafts := make([]seriesDraft, 0, len(settings.ModelSeries))

	for _, rule := range settings.ModelSeries {
		if rule == nil {
			continue
		}
		var seriesModels []string
		seenCh := make(map[int]struct{})
		var seriesChannels []*Channel

		// Always record classification across all configured rules (published or
		// unpublished) so unpublishing a series never republishes its models as
		// auto-discovered cards.
		for _, mid := range authorizedIDs {
			if !matchesAnyModelPattern(mid, rule.ModelPatterns) {
				continue
			}
			matchedModelIDs[mid] = struct{}{}
			if !rule.Published {
				continue
			}
			seriesModels = append(seriesModels, mid)
			for _, ch := range channelsByModel[mid] {
				if ch == nil || ch.Channel == nil {
					continue
				}
				if _, exists := seenCh[ch.ID]; !exists {
					seenCh[ch.ID] = struct{}{}
					seriesChannels = append(seriesChannels, ch)
				}
			}
		}
		if !rule.Published {
			continue
		}
		statusOverride := strings.TrimSpace(strings.ToLower(rule.StatusOverride))
		if len(seriesModels) == 0 && statusOverride != "maintenance" {
			continue
		}

		drafts = append(drafts, seriesDraft{
			slug:           rule.Slug,
			title:          rule.Title,
			subtitle:       rule.Subtitle,
			badge:          rule.Badge,
			whenToUse:      rule.WhenToUse,
			expectedQuota:  rule.ExpectedQuota,
			statusOverride: statusOverride,
			autoDiscovered: false,
			models:         seriesModels,
			channels:       seriesChannels,
		})
	}

	if settings.AutoIncludeUnmatchedModels {
		for _, mid := range authorizedIDs {
			if _, matched := matchedModelIDs[mid]; matched {
				continue
			}
			meta := authorizedMeta[mid]
			title := meta.name
			if strings.TrimSpace(title) == "" {
				title = mid
			}
			dev := meta.developer
			if strings.TrimSpace(dev) == "" {
				dev = inferPortalModelDeveloper(mid, collectSeriesAPIFormats(channelsByModel[mid]))
			}
			subtitle := familyDisplayName(dev)
			if strings.Contains(strings.ToLower(mid), "jev") && strings.TrimSpace(meta.developer) == "" {
				subtitle = "Kiki 权限审查与记忆排序专用决策模型"
			} else if meta.contextLength > 0 {
				subtitle = fmt.Sprintf("%s · %dk", subtitle, meta.contextLength/1000)
			}
			drafts = append(drafts, seriesDraft{
				slug:           "auto-" + sanitizeSeriesSlug(mid),
				title:          title,
				subtitle:       subtitle,
				badge:          "自动发现",
				whenToUse:      "",
				expectedQuota:  "",
				statusOverride: "",
				autoDiscovered: true,
				models:         []string{mid},
				channels:       channelsByModel[mid],
			})
		}
	}

	// Single bulk preload of ProviderQuotaStatus and credential owners across all matched channels.
	entChannels := make([]*ent.Channel, 0, len(allChannelsByID))
	for _, entCh := range allChannelsByID {
		entChannels = append(entChannels, entCh)
	}
	var batch *ChannelQuotaOverviewBatch
	if s.models != nil && s.models.channelService != nil && len(entChannels) > 0 {
		batch = s.models.channelService.PreloadChannelQuotaOverviewBatch(bypassCtx, entChannels)
	}
	overviewCtx := WithChannelQuotaOverviewBatch(bypassCtx, batch)

	now := time.Now().UTC()
	out := make([]*objects.PortalSeriesQuota, 0, len(drafts))
	for _, draft := range drafts {
		models := draft.models
		if models == nil {
			models = []string{}
		}
		var overviews []*ChannelQuotaOverview
		if s.models != nil && s.models.channelService != nil {
			for _, ch := range draft.channels {
				if ch == nil || ch.Channel == nil {
					continue
				}
				ov := s.models.channelService.ResolveChannelQuotaOverview(overviewCtx, ch.Channel, s.providerQuota)
				if ov != nil {
					overviews = append(overviews, ov)
				}
			}
		}

		windows, nextResetAt, updatedAt := aggregateDesensitizedWindows(overviews, now)
		availability := deriveSeriesAvailability(draft.statusOverride, len(draft.channels), overviews, windows)
		apiFormats := collectSeriesAPIFormats(draft.channels)

		out = append(out, &objects.PortalSeriesQuota{
			Slug:           draft.slug,
			Title:          draft.title,
			Subtitle:       draft.subtitle,
			Badge:          draft.badge,
			Models:         models,
			APIFormats:     apiFormats,
			WhenToUse:      draft.whenToUse,
			ExpectedQuota:  draft.expectedQuota,
			Availability:   availability,
			AutoDiscovered: draft.autoDiscovered,
			Windows:        windows,
			NextResetAt:    nextResetAt,
			UpdatedAt:      updatedAt,
		})
	}
	return out, nil
}

func collectSeriesAPIFormats(channels []*Channel) []string {
	formats := make([]string, 0, 2)
	for _, ch := range channels {
		if ch == nil || ch.Channel == nil {
			continue
		}
		if IsRawHTTPChannel(ch.Channel) && !slices.Contains(formats, "http/raw") {
			formats = append(formats, "http/raw")
		}
		for _, ep := range ch.ResolveEndpoints() {
			if ep.APIFormat != "" && !slices.Contains(formats, ep.APIFormat) {
				formats = append(formats, ep.APIFormat)
			}
		}
	}
	sort.Strings(formats)
	return formats
}

type portalQuotaModelMeta struct {
	name          string
	developer     string
	contextLength int
}

func (s *PortalService) resolveAuthorizedModelsAndChannelsBatch(
	ctx context.Context,
	key *ent.APIKey,
	available []ModelFacade,
) ([]string, map[string]portalQuotaModelMeta, map[string][]*Channel, map[int]*ent.Channel, error) {
	authorizedIDs := make([]string, 0, len(available))
	authorizedMeta := make(map[string]portalQuotaModelMeta, len(available))
	byModel := make(map[string][]*Channel, len(available))
	allChannelsByID := make(map[int]*ent.Channel)
	if s.models == nil || s.models.channelService == nil || len(available) == 0 {
		return authorizedIDs, authorizedMeta, byModel, allChannelsByID, nil
	}

	enabledChannels := lo.Filter(s.models.channelService.GetEnabledChannels(), func(ch *Channel, _ int) bool {
		return ch != nil && ch.Channel != nil && ch.Status == channel.StatusEnabled && KeyAllowsChannel(key, ch.ID, ch.Tags)
	})
	enabledByID := make(map[int]*Channel, len(enabledChannels))
	for _, ch := range enabledChannels {
		enabledByID[ch.ID] = ch
	}

	queryIDSet := make(map[string]struct{}, len(available)*2)
	queryIDs := make([]string, 0, len(available)*2)
	for _, facade := range available {
		for _, id := range []string{facade.ID, KeyMappedModel(key, facade.ID)} {
			if _, ok := queryIDSet[id]; !ok {
				queryIDSet[id] = struct{}{}
				queryIDs = append(queryIDs, id)
			}
		}
	}

	configuredModels, err := s.entFromContext(ctx).Model.Query().
		Where(model.ModelIDIn(queryIDs...), model.StatusEQ(model.StatusEnabled)).
		All(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	modelByID := lo.SliceToMap(configuredModels, func(m *ent.Model) (string, *ent.Model) {
		return m.ModelID, m
	})
	modelSettings := s.models.modelSettingsOrDefault(ctx)

	for _, facade := range available {
		mid := facade.ID
		if !KeyAllowsModel(key, mid) {
			continue
		}
		target := KeyMappedModel(key, mid)
		if !GroupAllowsModel(key, target) {
			continue
		}

		// Skip raw HTTP utility resources from LLM model series cards.
		isRawOnly := false
		for _, ch := range enabledChannels {
			if IsRawHTTPChannel(ch.Channel) && ch.Settings.RawHTTP != nil && ch.Settings.RawHTTP.Resource == mid {
				isRawOnly = true
				break
			}
		}

		var conns []*ModelChannelConnection
		if m := modelByID[target]; m != nil {
			conns = MatchConnections(EffectiveModelAssociations(modelSettings, m), enabledChannels)
		} else if modelSettings.FallbackToChannelsOnModelNotFound {
			for _, ch := range enabledChannels {
				if IsRawHTTPChannel(ch.Channel) {
					continue
				}
				if entry, ok := ch.GetModelEntries()[target]; ok {
					conns = append(conns, &ModelChannelConnection{Channel: ch.Channel, Models: []ChannelModelEntry{entry}})
				}
			}
		}

		matched := make([]*Channel, 0, len(conns))
		seen := make(map[int]struct{}, len(conns))
		for _, conn := range conns {
			if conn == nil || conn.Channel == nil {
				continue
			}
			ch := enabledByID[conn.Channel.ID]
			if ch == nil || IsRawHTTPChannel(ch.Channel) {
				continue
			}
			// Enforce per-entry GroupAllowsModel authorization matching modelConnectionsForKey
			// so forbidden associations can never contribute quota or health to the portal.
			hasAuthorizedEntry := false
			for _, entry := range conn.Models {
				if GroupAllowsModel(key, entry.RequestModel) {
					hasAuthorizedEntry = true
					break
				}
			}
			if !hasAuthorizedEntry {
				continue
			}
			if _, dup := seen[ch.ID]; dup {
				continue
			}
			seen[ch.ID] = struct{}{}
			matched = append(matched, ch)
			allChannelsByID[ch.ID] = ch.Channel
		}
		if isRawOnly && len(matched) == 0 {
			continue
		}

		meta := portalQuotaModelMeta{name: facade.DisplayName}
		if m := modelByID[target]; m != nil {
			meta.developer = m.Developer
			if m.ModelCard != nil && m.ModelCard.Limit.Context > 0 {
				meta.contextLength = m.ModelCard.Limit.Context
			}
		}
		if alias := modelByID[mid]; alias != nil && strings.TrimSpace(alias.Name) != "" {
			meta.name = alias.Name
		}

		authorizedIDs = append(authorizedIDs, mid)
		authorizedMeta[mid] = meta
		byModel[mid] = matched
	}

	sort.Strings(authorizedIDs)
	return authorizedIDs, authorizedMeta, byModel, allChannelsByID, nil
}

func matchesAnyModelPattern(modelID string, patterns []string) bool {
	lowerID := strings.ToLower(strings.TrimSpace(modelID))
	if lowerID == "" {
		return false
	}
	for _, raw := range patterns {
		pat := strings.ToLower(strings.TrimSpace(raw))
		if pat == "" {
			continue
		}
		if pat == lowerID {
			return true
		}
		if strings.HasSuffix(pat, "*") && !strings.ContainsAny(pat[:len(pat)-1], "*?[") {
			if strings.HasPrefix(lowerID, pat[:len(pat)-1]) {
				return true
			}
		}
		if matched, err := path.Match(pat, lowerID); err == nil && matched {
			return true
		}
	}
	return false
}

func sanitizeSeriesSlug(raw string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(raw) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		default:
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 60 {
			break
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "model"
	}
	return res
}

type windowBucket struct {
	key        string
	label      string
	ratioSum   float64
	ratioCount int
	resetAt    *time.Time
}

func aggregateDesensitizedWindows(overviews []*ChannelQuotaOverview, now time.Time) ([]*objects.PortalQuotaWindow, *time.Time, *time.Time) {
	buckets := make(map[string]*windowBucket)
	var nextResetAt, latestUpdatedAt *time.Time

	trackReset := func(t *time.Time) {
		if t == nil || t.IsZero() || !t.After(now) {
			return
		}
		if nextResetAt == nil || t.Before(*nextResetAt) {
			cp := *t
			nextResetAt = &cp
		}
	}
	trackUpdated := func(t *time.Time) {
		if t == nil || t.IsZero() {
			return
		}
		if latestUpdatedAt == nil || t.After(*latestUpdatedAt) {
			cp := *t
			latestUpdatedAt = &cp
		}
	}

	for _, ov := range overviews {
		if ov == nil {
			continue
		}
		trackUpdated(ov.CheckedAt)
		trackReset(ov.NextResetAt)
		for _, w := range ov.Windows {
			key, label, ok := normalizePortalRollingWindow(w, now)
			if !ok {
				continue
			}
			ratio := clampRatio(*w.UsageRatio)
			b := buckets[key]
			if b == nil {
				b = &windowBucket{key: key, label: label}
				buckets[key] = b
			}
			b.ratioSum += ratio
			b.ratioCount++
			if w.ResetAt != nil && w.ResetAt.After(now) {
				if b.resetAt == nil || w.ResetAt.Before(*b.resetAt) {
					cp := *w.ResetAt
					b.resetAt = &cp
				}
				trackReset(w.ResetAt)
			}
		}
	}

	if len(buckets) == 0 {
		return []*objects.PortalQuotaWindow{}, nextResetAt, latestUpdatedAt
	}

	preferred := []string{"5h", "24h", "7d", "30d"}
	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		pi := slices.Index(preferred, keys[i])
		pj := slices.Index(preferred, keys[j])
		if pi >= 0 && pj >= 0 {
			return pi < pj
		}
		if pi >= 0 {
			return true
		}
		if pj >= 0 {
			return false
		}
		return keys[i] < keys[j]
	})

	windows := make([]*objects.PortalQuotaWindow, 0, len(keys))
	for _, k := range keys {
		b := buckets[k]
		avgRatio := clampRatio(b.ratioSum / float64(b.ratioCount))
		remPct := math.Round((1.0-avgRatio)*1000.0) / 10.0
		if remPct < 0 {
			remPct = 0
		}
		if remPct > 100 {
			remPct = 100
		}
		windows = append(windows, &objects.PortalQuotaWindow{
			Key:              b.key,
			Label:            b.label,
			UsageRatio:       math.Round(avgRatio*10000.0) / 10000.0,
			RemainingPercent: remPct,
			ResetAt:          b.resetAt,
		})
	}
	return windows, nextResetAt, latestUpdatedAt
}

// normalizePortalRollingWindow projects only verified rolling-window meters onto
// server-owned canonical keys and labels. It rejects raw currency units, expired
// windows, non-finite ratios, and arbitrary upstream labels/keys.
func normalizePortalRollingWindow(w objects.ChannelQuotaWindow, now time.Time) (string, string, bool) {
	if w.UsageRatio == nil {
		return "", "", false
	}
	r := *w.UsageRatio
	if math.IsNaN(r) || math.IsInf(r, 0) {
		return "", "", false
	}
	// Expired windows are inactive rather than surfaced as stale bars.
	if w.ResetAt != nil && !w.ResetAt.After(now) {
		return "", "", false
	}
	// Reject raw currency units so USD/CNY wallet balances are never turned into portal bars.
	switch strings.ToUpper(strings.TrimSpace(w.Unit)) {
	case "USD", "CNY", "EUR", "GBP", "JPY", "KRW", "CAD", "AUD", "CHF":
		return "", "", false
	}

	rawKey := strings.ToLower(strings.TrimSpace(w.Key))
	switch rawKey {
	case "5h", "5hour", "5hours", "5_hour", "five_hour":
		return "5h", "5h", true
	case "24h", "1d", "daily", "day", "24hour", "24_hour":
		return "24h", "24h", true
	case "7d", "weekly", "week", "7day", "7_day":
		return "7d", "7d", true
	case "30d", "monthly", "month", "30day", "30_day":
		return "30d", "30d", true
	}
	// Allow canonical duration keys (e.g. "1h", "12h", "14d") only when backed
	// by an observed future reset timestamp, always using the canonical key as
	// the server-owned label rather than forwarding arbitrary upstream text.
	if canonicalDurationWindowRe.MatchString(rawKey) && w.ResetAt != nil && w.ResetAt.After(now) {
		return rawKey, rawKey, true
	}
	return "", "", false
}

func deriveSeriesAvailability(statusOverride string, channelCount int, overviews []*ChannelQuotaOverview, windows []*objects.PortalQuotaWindow) string {
	switch statusOverride {
	case "abundant", "healthy", "limited", "maintenance", "unavailable":
		return statusOverride
	}
	if channelCount == 0 {
		return "unavailable"
	}

	var (
		exhaustedCount   int
		warningCount     int
		errorCount       int
		unknownCount     int
		unlimitedCount   int
		healthyCount     int
		unsupportedCount int
	)
	for _, ov := range overviews {
		if ov == nil {
			continue
		}
		switch ov.State {
		case ChannelQuotaStateExhausted:
			exhaustedCount++
		case ChannelQuotaStateWarning:
			warningCount++
		case ChannelQuotaStateError:
			errorCount++
		case ChannelQuotaStateUnknown:
			unknownCount++
		case ChannelQuotaStateUnlimited:
			unlimitedCount++
			healthyCount++
		case ChannelQuotaStateAvailable, ChannelQuotaStateFreeTier:
			healthyCount++
		case ChannelQuotaStateUnsupported:
			unsupportedCount++
		}
	}

	if len(overviews) > 0 && exhaustedCount == len(overviews) {
		return "unavailable"
	}
	if len(overviews) > 0 && healthyCount == 0 && unsupportedCount == 0 && warningCount == 0 {
		if errorCount > 0 {
			return "maintenance"
		}
		if unknownCount > 0 {
			return "unknown"
		}
	}

	worstRatio := 0.0
	for _, w := range windows {
		if w != nil && w.UsageRatio > worstRatio {
			worstRatio = w.UsageRatio
		}
	}
	if worstRatio >= 0.99 {
		return "unavailable"
	}
	if exhaustedCount > 0 || warningCount > 0 || errorCount > 0 || worstRatio >= 0.80 {
		return "limited"
	}
	if unlimitedCount > 0 || (len(windows) > 0 && worstRatio < 0.40) {
		return "abundant"
	}
	if healthyCount > 0 || unsupportedCount > 0 || channelCount > 0 {
		return "healthy"
	}
	return "unavailable"
}

func clampRatio(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
