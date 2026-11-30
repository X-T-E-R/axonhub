package biz

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/pkg/xtime"
	"github.com/looplj/axonhub/internal/scopes"
)

var (
	ErrPortalUsageForbidden     = errors.New("permission denied")
	ErrInvalidPortalUsagePeriod = errors.New("invalid statistics period")
)

const (
	PortalUsageKindPortalUser = "portal_user"
	PortalUsageKindRawKey     = "raw_key"

	PortalUsageBucketPortalMember = "portal_member"
	PortalUsageBucketExternalRaw  = "external_raw"
	PortalUsageBucketSelfRaw      = "self_raw"
)

// PortalAdminUsageWindow describes the resolved query time window in system timezone.
type PortalAdminUsageWindow struct {
	Period         string     `json:"period"`
	Timezone       string     `json:"timezone"`
	StartAt        *time.Time `json:"startAt,omitempty"`
	EndAt          time.Time  `json:"endAt"`
	DailyRangeDays int        `json:"dailyRangeDays"`
}

// PortalAdminModelUsage is one per-model token/request breakdown row.
type PortalAdminModelUsage struct {
	ModelID             string   `json:"modelId"`
	Requests            int64    `json:"requests"`
	UncachedInputTokens int64    `json:"uncachedInputTokens"`
	CachedInputTokens   int64    `json:"cachedInputTokens"`
	OutputTokens        int64    `json:"outputTokens"`
	TotalTokens         int64    `json:"totalTokens"`
	CacheHitRate        float64  `json:"cacheHitRate"`
	Cost                *float64 `json:"cost,omitempty"`
}

// PortalAdminUsageItem represents one registered portal member (aggregated across their
// portal-managed keys, including 0-request active members) or one non-portal raw API key.
// It intentionally NEVER carries plaintext API key material.
type PortalAdminUsageItem struct {
	ID                  string                   `json:"id"`
	Kind                string                   `json:"kind"`
	DefaultBucket       string                   `json:"defaultBucket"`
	DisplayName         string                   `json:"displayName"`
	Subtitle            string                   `json:"subtitle"`
	Cohort              string                   `json:"cohort,omitempty"`
	GroupLabel          string                   `json:"groupLabel"`
	Status              string                   `json:"status"`
	KeyID               *int                     `json:"keyId,omitempty"`
	UserID              *int                     `json:"userId,omitempty"`
	KeyCount            int                      `json:"keyCount"`
	Requests            int64                    `json:"requests"`
	UncachedInputTokens int64                    `json:"uncachedInputTokens"`
	CachedInputTokens   int64                    `json:"cachedInputTokens"`
	OutputTokens        int64                    `json:"outputTokens"`
	TotalTokens         int64                    `json:"totalTokens"`
	CacheHitRate        float64                  `json:"cacheHitRate"`
	Cost                *float64                 `json:"cost,omitempty"`
	LastActiveAt        *time.Time               `json:"lastActiveAt,omitempty"`
	Models              []*PortalAdminModelUsage `json:"models"`
}

// PortalAdminDailyPoint is one day's usage split across portal members, external raw keys,
// and default self-use raw keys.
type PortalAdminDailyPoint struct {
	Date                    string `json:"date"`
	PortalRequests          int64  `json:"portalRequests"`
	PortalTokens            int64  `json:"portalTokens"`
	PortalOutputTokens      int64  `json:"portalOutputTokens"`
	ExternalRawRequests     int64  `json:"externalRawRequests"`
	ExternalRawTokens       int64  `json:"externalRawTokens"`
	ExternalRawOutputTokens int64  `json:"externalRawOutputTokens"`
	SelfRawRequests         int64  `json:"selfRawRequests"`
	SelfRawTokens           int64  `json:"selfRawTokens"`
	SelfRawOutputTokens     int64  `json:"selfRawOutputTokens"`
}

// PortalAdminRawKeyDailyPoint lets the admin UI instantaneously re-bucket any raw key
// between self-excluded and external comparison without re-querying the backend.
type PortalAdminRawKeyDailyPoint struct {
	Date         string `json:"date"`
	KeyID        int    `json:"keyId"`
	Requests     int64  `json:"requests"`
	OutputTokens int64  `json:"outputTokens"`
	TotalTokens  int64  `json:"totalTokens"`
}

// PortalAdminUsageResponse is the complete JSON payload for GET /admin/portal/usage-stats.
type PortalAdminUsageResponse struct {
	Window         PortalAdminUsageWindow         `json:"window"`
	MembersAndKeys []*PortalAdminUsageItem        `json:"membersAndKeys"`
	DailySeries    []*PortalAdminDailyPoint       `json:"dailySeries"`
	RawKeyDaily    []*PortalAdminRawKeyDailyPoint `json:"rawKeyDaily"`
	ModelTotals    []*PortalAdminModelUsage       `json:"modelTotals"`
}

func requirePortalUsageAdmin(ctx context.Context) error {
	u, ok := contexts.GetUser(ctx)
	if !ok || u == nil || u.Status != user.StatusActivated || u.AccessMode == user.AccessModePortal {
		return ErrPortalUsageForbidden
	}
	if !u.IsOwner &&
		!scopes.HasSystemScope(u, scopes.ScopeReadDashboard) &&
		!scopes.HasSystemScope(u, scopes.ScopeReadUsers) {
		return ErrPortalUsageForbidden
	}
	return nil
}

// isDefaultSelfRawKey classifies high-volume owner/internal raw keys so the admin UI
// can exclude them by default without hiding shared external raw keys like "付费key1".
func isDefaultSelfRawKey(k *ent.APIKey) bool {
	if k == nil || k.PortalManaged {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(k.Name))
	if name == "" {
		return false
	}
	if name == "付费key" {
		return true
	}
	if strings.HasPrefix(name, "wuhan") || strings.Contains(name, "wuhan-") {
		return true
	}
	if strings.HasPrefix(name, "decision-and-search") || strings.Contains(name, "decision-and-search") {
		return true
	}
	return false
}

func resolvePortalUsagePeriod(period string, now time.Time, loc *time.Location) (
	normalized string,
	startAt *time.Time,
	endAt time.Time,
	strictEnd bool,
	dailyDays int,
	err error,
) {
	p := strings.ToLower(strings.TrimSpace(period))
	if p == "" {
		p = "2d"
	}
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	switch p {
	case "today":
		s := todayStart
		return p, &s, now, false, 7, nil
	case "yesterday":
		s := todayStart.AddDate(0, 0, -1)
		return p, &s, todayStart, true, 7, nil
	case "2d":
		s := todayStart.AddDate(0, 0, -1)
		return p, &s, now, false, 7, nil
	case "7d":
		s := todayStart.AddDate(0, 0, -6)
		return p, &s, now, false, 7, nil
	case "30d":
		s := todayStart.AddDate(0, 0, -29)
		return p, &s, now, false, 30, nil
	case "all":
		return p, nil, now, false, 30, nil
	default:
		return "", nil, time.Time{}, false, 0, fmt.Errorf("%w: %q", ErrInvalidPortalUsagePeriod, period)
	}
}

func computeCacheHitRate(promptTokens, cachedTokens int64) float64 {
	if promptTokens <= 0 || cachedTokens <= 0 {
		return 0
	}
	rate := float64(cachedTokens) / float64(promptTokens)
	if rate > 1 {
		return 1
	}
	return rate
}

func computeUncachedInput(promptTokens, cachedTokens int64) int64 {
	if promptTokens <= cachedTokens {
		return 0
	}
	return promptTokens - cachedTokens
}

func parseSQLTimestamp(raw any) *time.Time {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case time.Time:
		if v.IsZero() {
			return nil
		}
		t := v.UTC()
		return &t
	case *time.Time:
		if v == nil || v.IsZero() {
			return nil
		}
		t := v.UTC()
		return &t
	case []byte:
		return parseSQLTimestampString(string(v))
	case string:
		return parseSQLTimestampString(v)
	default:
		return parseSQLTimestampString(fmt.Sprint(v))
	}
}

func parseSQLTimestampString(raw string) *time.Time {
	s := strings.TrimSpace(raw)
	if s == "" || s == "<nil>" {
		return nil
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999+00:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, s); err == nil {
			t := parsed.UTC()
			return &t
		}
	}
	return nil
}

func buildUsageDateExpr(dialectName, col string, offsetSeconds int, locName string) string {
	switch dialectName {
	case dialect.SQLite:
		return fmt.Sprintf("strftime('%%Y-%%m-%%d', datetime(substr(%s, 1, 19), '%+d seconds'))", col, offsetSeconds)
	case dialect.MySQL:
		offsetStr := xtime.FormatUTCOffset(offsetSeconds)
		return fmt.Sprintf("DATE_FORMAT(CONVERT_TZ(%s, '+00:00', '%s'), '%%Y-%%m-%%d')", col, offsetStr)
	case dialect.Postgres:
		return fmt.Sprintf("to_char(%s AT TIME ZONE '%s', 'YYYY-MM-DD')", col, locName)
	default:
		return fmt.Sprintf("DATE(%s)", col)
	}
}

func groupLabelFromCohortOrProject(cohort, projectName string) string {
	switch strings.ToLower(strings.TrimSpace(cohort)) {
	case "ren-group":
		return "任老师组"
	case "cao-group":
		return "曹老师组"
	case "lab-core":
		return "课题组核心池"
	}
	if trimmed := strings.TrimSpace(cohort); trimmed != "" {
		return trimmed
	}
	if trimmed := strings.TrimSpace(projectName); trimmed != "" {
		return trimmed
	}
	return "门户组员"
}

func maxTimePtr(a, b *time.Time) *time.Time {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if b.After(*a) {
		return b
	}
	return a
}

// AdminUsageStats aggregates lab-wide per-member (portal users) and raw API key usage
// directly from usage_logs using batch GROUP BY queries (zero N+1, zero plaintext key reads).
func (s *PortalService) AdminUsageStats(ctx context.Context, period string) (*PortalAdminUsageResponse, error) {
	if err := requirePortalUsageAdmin(ctx); err != nil {
		return nil, err
	}

	loc := s.system.TimeLocation(ctx)
	nowLocal := time.Now().In(loc)
	normalizedPeriod, startAt, endAt, strictEnd, dailyDays, err := resolvePortalUsagePeriod(period, nowLocal, loc)
	if err != nil {
		return nil, err
	}

	bypassCtx := authz.WithSystemBypass(schematype.SkipSoftDelete(ctx), "admin-portal-usage-stats")
	client := s.entFromContext(bypassCtx)

	// 1. Metadata loads (projects, users, API keys WITHOUT selecting api_keys.key).
	projects, err := client.Project.Query().
		Select(project.FieldID, project.FieldName).
		All(bypassCtx)
	if err != nil {
		return nil, fmt.Errorf("load projects: %w", err)
	}
	projectNames := make(map[int]string, len(projects))
	for _, p := range projects {
		projectNames[p.ID] = p.Name
	}

	users, err := client.User.Query().
		Select(
			user.FieldID,
			user.FieldEmail,
			user.FieldFirstName,
			user.FieldLastName,
			user.FieldAccessMode,
			user.FieldCohort,
			user.FieldStatus,
			user.FieldIsOwner,
			user.FieldDeletedAt,
		).
		All(bypassCtx)
	if err != nil {
		return nil, fmt.Errorf("load users: %w", err)
	}
	usersByID := make(map[int]*ent.User, len(users))
	for _, u := range users {
		usersByID[u.ID] = u
	}

	userProjects, err := client.UserProject.Query().
		Select(userproject.FieldUserID, userproject.FieldProjectID).
		All(bypassCtx)
	if err != nil {
		return nil, fmt.Errorf("load user projects: %w", err)
	}
	userFirstProjectName := make(map[int]string, len(userProjects))
	for _, up := range userProjects {
		if _, exists := userFirstProjectName[up.UserID]; !exists {
			if name := projectNames[up.ProjectID]; name != "" {
				userFirstProjectName[up.UserID] = name
			}
		}
	}

	// SECURITY: explicitly omit apikey.FieldKey so plaintext secrets never enter memory.
	keys, err := client.APIKey.Query().
		Select(
			apikey.FieldID,
			apikey.FieldUserID,
			apikey.FieldProjectID,
			apikey.FieldName,
			apikey.FieldPortalManaged,
			apikey.FieldType,
			apikey.FieldStatus,
			apikey.FieldDeletedAt,
		).
		All(bypassCtx)
	if err != nil {
		return nil, fmt.Errorf("load api keys: %w", err)
	}
	keysByID := make(map[int]*ent.APIKey, len(keys))
	portalKeyMetaByUser := make(map[int]struct {
		count     int
		primaryID int
		hasActive bool
		projectID int
	})
	for _, k := range keys {
		keysByID[k.ID] = k
		if k.PortalManaged && k.UserID > 0 {
			meta := portalKeyMetaByUser[k.UserID]
			meta.count++
			isActive := k.DeletedAt == 0 && k.Status == apikey.StatusEnabled
			if meta.primaryID == 0 || (isActive && !meta.hasActive) || (isActive == meta.hasActive && k.ID > meta.primaryID) {
				meta.primaryID = k.ID
				meta.hasActive = isActive
				meta.projectID = k.ProjectID
			}
			portalKeyMetaByUser[k.UserID] = meta
		}
	}

	// 2. Batch Query A: Windowed usage_logs grouped by (api_key_id, model_id).
	// Keep api_key_id unwrapped (nullable *int) so composite indexes remain usable across dialects.
	type keyModelRow struct {
		APIKeyID     *int     `json:"api_key_id"`
		ModelID      string   `json:"model_id"`
		Requests     int64    `json:"requests"`
		PromptTokens int64    `json:"prompt_tokens"`
		CachedTokens int64    `json:"cached_tokens"`
		OutputTokens int64    `json:"output_tokens"`
		TotalTokens  int64    `json:"total_tokens"`
		Cost         *float64 `json:"cost"`
		PricedCount  int64    `json:"priced_count"`
		LastActive   any      `json:"last_active"`
	}
	var keyModelRows []keyModelRow
	uq := client.UsageLog.Query()
	if startAt != nil {
		uq = uq.Where(usagelog.CreatedAtGTE(startAt.UTC()))
	}
	if strictEnd {
		uq = uq.Where(usagelog.CreatedAtLT(endAt.UTC()))
	}
	err = uq.Modify(func(sel *sql.Selector) {
		keyCol := sel.C(usagelog.FieldAPIKeyID)
		modelCol := sel.C(usagelog.FieldModelID)
		sel.Select(
			sql.As(keyCol, "api_key_id"),
			sql.As(modelCol, "model_id"),
			sql.As(sql.Count("*"), "requests"),
			sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldPromptTokens)), "prompt_tokens"),
			sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldPromptCachedTokens)), "cached_tokens"),
			sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldCompletionTokens)), "output_tokens"),
			sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldTotalTokens)), "total_tokens"),
			sql.As(sql.Sum(sel.C(usagelog.FieldTotalCost)), "cost"),
			sql.As(sql.Count(sel.C(usagelog.FieldTotalCost)), "priced_count"),
			sql.As(sql.Max(sel.C(usagelog.FieldCreatedAt)), "last_active"),
		).GroupBy(keyCol, modelCol)
	}).Scan(bypassCtx, &keyModelRows)
	if err != nil {
		return nil, fmt.Errorf("aggregate usage logs by key and model: %w", err)
	}

	// 3. Batch Query B: Global last active timestamp per api_key_id.
	// GROUP BY raw api_key_id (no COALESCE wrapper) so SQLite/MySQL/Postgres can use
	// the covering composite index usage_logs_by_api_key_id_created_at.
	type keyLastActiveRow struct {
		APIKeyID   *int `json:"api_key_id"`
		LastActive any  `json:"last_active"`
	}
	var lastActiveRows []keyLastActiveRow
	err = client.UsageLog.Query().Modify(func(sel *sql.Selector) {
		keyCol := sel.C(usagelog.FieldAPIKeyID)
		sel.Select(
			sql.As(keyCol, "api_key_id"),
			sql.As(sql.Max(sel.C(usagelog.FieldCreatedAt)), "last_active"),
		).GroupBy(keyCol)
	}).Scan(bypassCtx, &lastActiveRows)
	if err != nil {
		return nil, fmt.Errorf("query global last active timestamps: %w", err)
	}
	globalLastActiveByKey := make(map[int]*time.Time, len(lastActiveRows))
	for _, r := range lastActiveRows {
		kid := 0
		if r.APIKeyID != nil {
			kid = *r.APIKeyID
		}
		if ts := parseSQLTimestamp(r.LastActive); ts != nil {
			globalLastActiveByKey[kid] = maxTimePtr(globalLastActiveByKey[kid], ts)
		}
	}

	// 4. Batch Query C: Daily series grouped by (local date, api_key_id).
	todayStartLocal := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	dailyStartLocal := todayStartLocal.AddDate(0, 0, -(dailyDays - 1))
	_, offsetSeconds := nowLocal.Zone()

	type dailyKeyRow struct {
		Date         string `json:"date"`
		APIKeyID     *int   `json:"api_key_id"`
		Requests     int64  `json:"requests"`
		OutputTokens int64  `json:"output_tokens"`
		TotalTokens  int64  `json:"total_tokens"`
	}
	var dailyKeyRows []dailyKeyRow
	err = client.UsageLog.Query().
		Where(usagelog.CreatedAtGTE(dailyStartLocal.UTC())).
		Modify(func(sel *sql.Selector) {
			dateExpr := buildUsageDateExpr(sel.Dialect(), sel.C(usagelog.FieldCreatedAt), offsetSeconds, loc.String())
			keyCol := sel.C(usagelog.FieldAPIKeyID)
			sel.Select(
				sql.As(dateExpr, "date"),
				sql.As(keyCol, "api_key_id"),
				sql.As(sql.Count("*"), "requests"),
				sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldCompletionTokens)), "output_tokens"),
				sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", sel.C(usagelog.FieldTotalTokens)), "total_tokens"),
			).GroupBy(dateExpr, keyCol)
		}).Scan(bypassCtx, &dailyKeyRows)
	if err != nil {
		return nil, fmt.Errorf("aggregate daily usage series: %w", err)
	}

	// Build accumulators for items and models.
	type modelAcc struct {
		requests     int64
		promptTokens int64
		cachedTokens int64
		outputTokens int64
		totalTokens  int64
		cost         float64
		pricedCount  int64
	}
	type itemAcc struct {
		item         *PortalAdminUsageItem
		promptTokens int64
		cost         float64
		pricedCount  int64
		models       map[string]*modelAcc
	}

	itemsByID := make(map[string]*itemAcc)
	ensurePortalUserItem := func(u *ent.User) *itemAcc {
		id := fmt.Sprintf("user:%d", u.ID)
		if existing, ok := itemsByID[id]; ok {
			return existing
		}
		meta := portalKeyMetaByUser[u.ID]
		projName := projectNames[meta.projectID]
		if projName == "" {
			projName = userFirstProjectName[u.ID]
		}
		status := string(u.Status)
		if u.DeletedAt != 0 {
			status = "deleted"
		}
		uid := u.ID
		var keyIDPtr *int
		if meta.primaryID > 0 {
			kid := meta.primaryID
			keyIDPtr = &kid
		}
		acc := &itemAcc{
			item: &PortalAdminUsageItem{
				ID:            id,
				Kind:          PortalUsageKindPortalUser,
				DefaultBucket: PortalUsageBucketPortalMember,
				DisplayName:   formatPortalUserDisplayName(u),
				Subtitle:      u.Email,
				Cohort:        strings.TrimSpace(u.Cohort),
				GroupLabel:    groupLabelFromCohortOrProject(u.Cohort, projName),
				Status:        status,
				KeyID:         keyIDPtr,
				UserID:        &uid,
				KeyCount:      meta.count,
				Models:        []*PortalAdminModelUsage{},
			},
			models: make(map[string]*modelAcc),
		}
		itemsByID[id] = acc
		return acc
	}

	ensureRawKeyItem := func(keyID int, k *ent.APIKey) *itemAcc {
		id := fmt.Sprintf("key:%d", keyID)
		if existing, ok := itemsByID[id]; ok {
			return existing
		}
		bucket := PortalUsageBucketExternalRaw
		displayName := fmt.Sprintf("Key #%d", keyID)
		subtitle := fmt.Sprintf("#%d", keyID)
		groupLabel := "原始 Key"
		status := "enabled"
		var userIDPtr *int
		var keyIDPtr *int
		if keyID > 0 {
			kid := keyID
			keyIDPtr = &kid
		}
		if k != nil {
			if strings.TrimSpace(k.Name) != "" {
				displayName = strings.TrimSpace(k.Name)
			}
			projName := strings.TrimSpace(projectNames[k.ProjectID])
			if projName != "" {
				subtitle = fmt.Sprintf("#%d · %s", k.ID, projName)
				groupLabel = projName
			}
			if isDefaultSelfRawKey(k) {
				bucket = PortalUsageBucketSelfRaw
			}
			status = string(k.Status)
			if k.DeletedAt != 0 {
				status = "deleted"
			}
			if k.UserID > 0 {
				uid := k.UserID
				userIDPtr = &uid
			}
		} else if keyID == 0 {
			displayName = "未绑定 Key / 系统调用"
			subtitle = "无关联 API Key"
		}
		acc := &itemAcc{
			item: &PortalAdminUsageItem{
				ID:            id,
				Kind:          PortalUsageKindRawKey,
				DefaultBucket: bucket,
				DisplayName:   displayName,
				Subtitle:      subtitle,
				GroupLabel:    groupLabel,
				Status:        status,
				KeyID:         keyIDPtr,
				UserID:        userIDPtr,
				KeyCount:      1,
				Models:        []*PortalAdminModelUsage{},
			},
			models: make(map[string]*modelAcc),
		}
		itemsByID[id] = acc
		return acc
	}

	// Pre-populate ALL active registered portal members (so 0-usage members are visible).
	for _, u := range users {
		if u.AccessMode == user.AccessModePortal && u.DeletedAt == 0 && u.Status == user.StatusActivated {
			ensurePortalUserItem(u)
		}
	}

	// Pre-populate active enabled non-portal raw keys (excluding unused noauth keys).
	for _, k := range keys {
		if !k.PortalManaged && k.DeletedAt == 0 && k.Status == apikey.StatusEnabled && k.Type != apikey.TypeNoauth {
			ensureRawKeyItem(k.ID, k)
		}
	}

	// Map keyID -> itemAcc helper (also classifies portal vs raw).
	resolveKeyTarget := func(keyID int) (*itemAcc, string) {
		k := keysByID[keyID]
		if k != nil && k.PortalManaged && k.UserID > 0 {
			if u, ok := usersByID[k.UserID]; ok {
				return ensurePortalUserItem(u), PortalUsageBucketPortalMember
			}
		}
		acc := ensureRawKeyItem(keyID, k)
		return acc, acc.item.DefaultBucket
	}

	// Populate global last active times for all known keys/members first.
	for keyID, ts := range globalLastActiveByKey {
		k := keysByID[keyID]
		if k != nil && k.PortalManaged && k.UserID > 0 {
			if acc, ok := itemsByID[fmt.Sprintf("user:%d", k.UserID)]; ok {
				acc.item.LastActiveAt = maxTimePtr(acc.item.LastActiveAt, ts)
			}
		} else if acc, ok := itemsByID[fmt.Sprintf("key:%d", keyID)]; ok {
			acc.item.LastActiveAt = maxTimePtr(acc.item.LastActiveAt, ts)
		}
	}

	// Pure read-only classifier used by dailySeries so out-of-window historical traffic
	// from deleted users or disabled/deleted keys never pollutes itemsByID.
	classifyKeyTarget := func(keyID int) (kind string, bucket string) {
		k := keysByID[keyID]
		if k != nil && k.PortalManaged && k.UserID > 0 {
			if _, ok := usersByID[k.UserID]; ok {
				return PortalUsageKindPortalUser, PortalUsageBucketPortalMember
			}
		}
		if isDefaultSelfRawKey(k) {
			return PortalUsageKindRawKey, PortalUsageBucketSelfRaw
		}
		return PortalUsageKindRawKey, PortalUsageBucketExternalRaw
	}

	// Accumulate windowed usage rows into items and global modelTotals.
	globalModels := make(map[string]*modelAcc)
	for _, row := range keyModelRows {
		keyID := 0
		if row.APIKeyID != nil {
			keyID = *row.APIKeyID
		}
		acc, _ := resolveKeyTarget(keyID)
		totalTokens := row.TotalTokens
		if totalTokens == 0 && (row.PromptTokens > 0 || row.OutputTokens > 0) {
			totalTokens = row.PromptTokens + row.OutputTokens
		}

		acc.item.Requests += row.Requests
		acc.promptTokens += row.PromptTokens
		acc.item.CachedInputTokens += row.CachedTokens
		acc.item.OutputTokens += row.OutputTokens
		acc.item.TotalTokens += totalTokens
		if row.Cost != nil && row.PricedCount > 0 {
			acc.cost += *row.Cost
			acc.pricedCount += row.PricedCount
		}
		if ts := parseSQLTimestamp(row.LastActive); ts != nil {
			acc.item.LastActiveAt = maxTimePtr(acc.item.LastActiveAt, ts)
		}
		if globalTS := globalLastActiveByKey[keyID]; globalTS != nil {
			acc.item.LastActiveAt = maxTimePtr(acc.item.LastActiveAt, globalTS)
		}

		// Per-item model breakdown.
		mAcc := acc.models[row.ModelID]
		if mAcc == nil {
			mAcc = &modelAcc{}
			acc.models[row.ModelID] = mAcc
		}
		mAcc.requests += row.Requests
		mAcc.promptTokens += row.PromptTokens
		mAcc.cachedTokens += row.CachedTokens
		mAcc.outputTokens += row.OutputTokens
		mAcc.totalTokens += totalTokens
		if row.Cost != nil && row.PricedCount > 0 {
			mAcc.cost += *row.Cost
			mAcc.pricedCount += row.PricedCount
		}

		// Global model totals.
		gm := globalModels[row.ModelID]
		if gm == nil {
			gm = &modelAcc{}
			globalModels[row.ModelID] = gm
		}
		gm.requests += row.Requests
		gm.promptTokens += row.PromptTokens
		gm.cachedTokens += row.CachedTokens
		gm.outputTokens += row.OutputTokens
		gm.totalTokens += totalTokens
		if row.Cost != nil && row.PricedCount > 0 {
			gm.cost += *row.Cost
			gm.pricedCount += row.PricedCount
		}
	}

	// Build daily series (continuous calendar dates) + rawKeyDaily without mutating itemsByID.
	dailyMap := make(map[string]*PortalAdminDailyPoint, dailyDays)
	dailySeries := make([]*PortalAdminDailyPoint, 0, dailyDays)
	for i := 0; i < dailyDays; i++ {
		dateStr := dailyStartLocal.AddDate(0, 0, i).Format("2006-01-02")
		pt := &PortalAdminDailyPoint{Date: dateStr}
		dailyMap[dateStr] = pt
		dailySeries = append(dailySeries, pt)
	}

	rawKeyDaily := make([]*PortalAdminRawKeyDailyPoint, 0, 64)
	for _, r := range dailyKeyRows {
		pt, ok := dailyMap[r.Date]
		if !ok {
			continue
		}
		keyID := 0
		if r.APIKeyID != nil {
			keyID = *r.APIKeyID
		}
		kind, bucket := classifyKeyTarget(keyID)
		switch bucket {
		case PortalUsageBucketPortalMember:
			pt.PortalRequests += r.Requests
			pt.PortalTokens += r.TotalTokens
			pt.PortalOutputTokens += r.OutputTokens
		case PortalUsageBucketSelfRaw:
			pt.SelfRawRequests += r.Requests
			pt.SelfRawTokens += r.TotalTokens
			pt.SelfRawOutputTokens += r.OutputTokens
		default:
			pt.ExternalRawRequests += r.Requests
			pt.ExternalRawTokens += r.TotalTokens
			pt.ExternalRawOutputTokens += r.OutputTokens
		}
		if kind == PortalUsageKindRawKey {
			rawKeyDaily = append(rawKeyDaily, &PortalAdminRawKeyDailyPoint{
				Date:         r.Date,
				KeyID:        keyID,
				Requests:     r.Requests,
				OutputTokens: r.OutputTokens,
				TotalTokens:  r.TotalTokens,
			})
		}
	}

	// Finalize items and sort by totalTokens DESC, requests DESC, displayName ASC.
	membersAndKeys := make([]*PortalAdminUsageItem, 0, len(itemsByID))
	for _, acc := range itemsByID {
		acc.item.UncachedInputTokens = computeUncachedInput(acc.promptTokens, acc.item.CachedInputTokens)
		acc.item.CacheHitRate = computeCacheHitRate(acc.promptTokens, acc.item.CachedInputTokens)
		if acc.pricedCount > 0 {
			c := acc.cost
			acc.item.Cost = &c
		}
		models := make([]*PortalAdminModelUsage, 0, len(acc.models))
		for modelID, mAcc := range acc.models {
			m := &PortalAdminModelUsage{
				ModelID:             modelID,
				Requests:            mAcc.requests,
				UncachedInputTokens: computeUncachedInput(mAcc.promptTokens, mAcc.cachedTokens),
				CachedInputTokens:   mAcc.cachedTokens,
				OutputTokens:        mAcc.outputTokens,
				TotalTokens:         mAcc.totalTokens,
				CacheHitRate:        computeCacheHitRate(mAcc.promptTokens, mAcc.cachedTokens),
			}
			if mAcc.pricedCount > 0 {
				c := mAcc.cost
				m.Cost = &c
			}
			models = append(models, m)
		}
		sort.Slice(models, func(i, j int) bool {
			if models[i].TotalTokens != models[j].TotalTokens {
				return models[i].TotalTokens > models[j].TotalTokens
			}
			if models[i].OutputTokens != models[j].OutputTokens {
				return models[i].OutputTokens > models[j].OutputTokens
			}
			return models[i].ModelID < models[j].ModelID
		})
		acc.item.Models = models
		membersAndKeys = append(membersAndKeys, acc.item)
	}

	sort.Slice(membersAndKeys, func(i, j int) bool {
		if membersAndKeys[i].TotalTokens != membersAndKeys[j].TotalTokens {
			return membersAndKeys[i].TotalTokens > membersAndKeys[j].TotalTokens
		}
		if membersAndKeys[i].OutputTokens != membersAndKeys[j].OutputTokens {
			return membersAndKeys[i].OutputTokens > membersAndKeys[j].OutputTokens
		}
		if membersAndKeys[i].Requests != membersAndKeys[j].Requests {
			return membersAndKeys[i].Requests > membersAndKeys[j].Requests
		}
		return membersAndKeys[i].DisplayName < membersAndKeys[j].DisplayName
	})

	modelTotals := make([]*PortalAdminModelUsage, 0, len(globalModels))
	for modelID, mAcc := range globalModels {
		m := &PortalAdminModelUsage{
			ModelID:             modelID,
			Requests:            mAcc.requests,
			UncachedInputTokens: computeUncachedInput(mAcc.promptTokens, mAcc.cachedTokens),
			CachedInputTokens:   mAcc.cachedTokens,
			OutputTokens:        mAcc.outputTokens,
			TotalTokens:         mAcc.totalTokens,
			CacheHitRate:        computeCacheHitRate(mAcc.promptTokens, mAcc.cachedTokens),
		}
		if mAcc.pricedCount > 0 {
			c := mAcc.cost
			m.Cost = &c
		}
		modelTotals = append(modelTotals, m)
	}
	sort.Slice(modelTotals, func(i, j int) bool {
		if modelTotals[i].TotalTokens != modelTotals[j].TotalTokens {
			return modelTotals[i].TotalTokens > modelTotals[j].TotalTokens
		}
		return modelTotals[i].ModelID < modelTotals[j].ModelID
	})

	return &PortalAdminUsageResponse{
		Window: PortalAdminUsageWindow{
			Period:         normalizedPeriod,
			Timezone:       loc.String(),
			StartAt:        startAt,
			EndAt:          endAt,
			DailyRangeDays: dailyDays,
		},
		MembersAndKeys: membersAndKeys,
		DailySeries:    dailySeries,
		RawKeyDaily:    rawKeyDaily,
		ModelTotals:    modelTotals,
	}, nil
}
