package api

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
)

type KikiQuotaHandlersParams struct {
	fx.In
	Ent           *ent.Client
	PortalService *biz.PortalService `optional:"true"`
	SystemService *biz.SystemService `optional:"true"`
}

type KikiQuotaHandlers struct {
	db         *ent.Client
	portal     *biz.PortalService
	system     *biz.SystemService
	keyLimiter *middleware.IPRateLimiter
}

func NewKikiQuotaHandlers(p KikiQuotaHandlersParams) *KikiQuotaHandlers {
	return &KikiQuotaHandlers{
		db:         p.Ent,
		portal:     p.PortalService,
		system:     p.SystemService,
		keyLimiter: middleware.NewIPRateLimiter(1.0, 30), // 60 req/min per API key
	}
}

type kikiKeyQuotaResponse struct {
	Object        string                       `json:"object"`
	GeneratedAt   string                       `json:"generated_at"`
	Key           kikiKeyQuotaIdentity         `json:"key"`
	PersonalUsage kikiKeyPersonalUsage         `json:"personal_usage"`
	PoolQuotas    []*objects.PortalSeriesQuota `json:"pool_quotas"`
}

type kikiKeyQuotaIdentity struct {
	ID            int      `json:"id"`
	Name          string   `json:"name"`
	MaskedKey     string   `json:"masked_key"`
	PortalManaged bool     `json:"portal_managed"`
	ProjectID     int      `json:"project_id"`
	GroupSlug     string   `json:"group_slug"`
	GroupName     string   `json:"group_name"`
	ChannelTags   []string `json:"channel_tags"`
}

type kikiKeyPersonalUsage struct {
	RequestsToday int   `json:"requests_today"`
	TokensToday   int64 `json:"tokens_today"`
	Requests7d    int   `json:"requests_7d"`
	Tokens7d      int64 `json:"tokens_7d"`
}

// Quota handles GET /v1/kiki/quota.
// It strictly authenticates an active Authorization: Bearer <APIKey> via
// biz.RefreshAPIKeyAuthorization (never AllowNoAuth) and returns desensitized
// key metadata, personal usage, and live pool quotas without leaking any
// upstream account emails or raw credentials.
func (h *KikiQuotaHandlers) Quota(c *gin.Context) {
	c.Header("Cache-Control", "no-store")

	token, ok := extractStrictBearerToken(c.GetHeader("Authorization"))
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": gin.H{"code": "unauthorized", "message": "Authorization: Bearer API key required"}})
		return
	}

	reqCtx := c.Request.Context()
	apiKey, err := biz.RefreshAPIKeyAuthorization(reqCtx, h.db, token)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": gin.H{"code": "unauthorized", "message": "Invalid or inactive API key"}})
		return
	}
	if !middleware.IsAllowedAPIKeyIP(c, apiKey.AllowedIps) {
		c.JSON(http.StatusForbidden, gin.H{"error": gin.H{"code": "ip_not_allowed", "message": "IP address is not allowed for this API key"}})
		return
	}
	if h.keyLimiter != nil && !h.keyLimiter.Allow("key:"+strconv.Itoa(apiKey.ID)) {
		c.Header("Retry-After", strconv.Itoa(h.keyLimiter.RetryAfterSeconds()))
		c.JSON(http.StatusTooManyRequests, gin.H{"error": gin.H{"code": "rate_limit_exceeded", "message": "Quota query rate limit exceeded"}})
		return
	}

	channelTags := resolveEffectiveKeyChannelTags(apiKey)
	groupName := ""
	if apiKey.Edges.Project != nil {
		groupName = apiKey.Edges.Project.Name
	}
	groupSlug := h.resolveKikiGroupSlug(reqCtx, apiKey, channelTags, groupName)

	personalUsage, err := h.queryPersonalUsage(reqCtx, apiKey.ID)
	if err != nil {
		log.Error(reqCtx, "failed to query kiki key personal usage", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal_error", "message": "Failed to read usage metrics"}})
		return
	}

	poolQuotas := []*objects.PortalSeriesQuota{}
	if h.portal != nil {
		quotas, qErr := h.portal.PoolQuotasForKey(reqCtx, apiKey)
		if qErr != nil {
			log.Error(reqCtx, "failed to query kiki pool quotas", log.Cause(qErr))
			c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal_error", "message": "Failed to read pool quotas"}})
			return
		}
		if quotas != nil {
			poolQuotas = quotas
		}
	}

	c.JSON(http.StatusOK, kikiKeyQuotaResponse{
		Object:      "kiki.key_quota",
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Key: kikiKeyQuotaIdentity{
			ID:            apiKey.ID,
			Name:          apiKey.Name,
			MaskedKey:     biz.MaskPortalAPIKey(apiKey.Key),
			PortalManaged: apiKey.PortalManaged,
			ProjectID:     apiKey.ProjectID,
			GroupSlug:     groupSlug,
			GroupName:     groupName,
			ChannelTags:   channelTags,
		},
		PersonalUsage: personalUsage,
		PoolQuotas:    poolQuotas,
	})
}

func resolveEffectiveKeyChannelTags(key *ent.APIKey) []string {
	if key != nil {
		if kp := key.GetActiveProfile(); kp != nil && len(kp.ChannelTags) > 0 {
			return append([]string(nil), kp.ChannelTags...)
		}
		if key.Edges.Project != nil {
			if pp := key.Edges.Project.GetActiveProfile(); pp != nil && len(pp.ChannelTags) > 0 {
				return append([]string(nil), pp.ChannelTags...)
			}
		}
	}
	return []string{}
}

func (h *KikiQuotaHandlers) resolveKikiGroupSlug(ctx context.Context, key *ent.APIKey, channelTags []string, groupName string) string {
	if slices.Contains(channelTags, "我们组") {
		return "ren-group"
	}
	if slices.Contains(channelTags, "共享曹") {
		return "cao-group"
	}
	if key != nil && key.UserID > 0 && h.db != nil {
		bypassCtx := authz.WithSystemBypass(ctx, "kiki-quota-user-cohort")
		if u, err := h.db.User.Get(bypassCtx, key.UserID); err == nil && u != nil {
			if cohort := strings.TrimSpace(u.Cohort); cohort != "" {
				return cohort
			}
		}
	}
	lowerName := strings.ToLower(strings.TrimSpace(groupName))
	switch {
	case strings.Contains(groupName, "任") || strings.Contains(lowerName, "ren"):
		return "ren-group"
	case strings.Contains(groupName, "曹") || strings.Contains(lowerName, "cao"):
		return "cao-group"
	default:
		return ""
	}
}

func (h *KikiQuotaHandlers) queryPersonalUsage(ctx context.Context, apiKeyID int) (kikiKeyPersonalUsage, error) {
	var out kikiKeyPersonalUsage
	if h.db == nil || apiKeyID <= 0 {
		return out, nil
	}
	bypassCtx := authz.WithSystemBypass(ctx, "kiki-quota-personal-usage")
	loc := time.UTC
	if h.system != nil {
		loc = h.system.TimeLocation(bypassCtx)
	}
	now := time.Now().In(loc)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	sevenDaysStart := todayStart.AddDate(0, 0, -6)

	aggregateWindow := func(since time.Time) (int, int64, error) {
		var rows []struct {
			Count       int   `json:"count"`
			TotalTokens int64 `json:"total_tokens"`
		}
		err := h.db.UsageLog.Query().
			Where(usagelog.APIKeyIDEQ(apiKeyID), usagelog.CreatedAtGTE(since)).
			Aggregate(
				ent.As(ent.Count(), "count"),
				ent.As(ent.Sum(usagelog.FieldTotalTokens), "total_tokens"),
			).
			Scan(bypassCtx, &rows)
		if err != nil {
			return 0, 0, err
		}
		if len(rows) == 0 {
			return 0, 0, nil
		}
		return rows[0].Count, rows[0].TotalTokens, nil
	}

	reqToday, tokToday, err := aggregateWindow(todayStart)
	if err != nil {
		return out, err
	}
	req7d, tok7d, err := aggregateWindow(sevenDaysStart)
	if err != nil {
		return out, err
	}
	out.RequestsToday = reqToday
	out.TokensToday = tokToday
	out.Requests7d = req7d
	out.Tokens7d = tok7d
	return out, nil
}
