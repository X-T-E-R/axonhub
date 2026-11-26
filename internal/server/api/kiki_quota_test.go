package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
)

func TestKikiQuotaEndpoint_AuthTagsUsageAndDesensitizedPoolQuotas(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:kiki-quota-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	outbound, err := anthropic.NewOutboundTransformer(upstream.URL, "secret-upstream-token")
	require.NoError(t, err)

	ch := db.Channel.Create().
		SetName("secret-upstream-channel-acct@internal.test").
		SetType(channel.TypeAnthropic).
		SetStatus(channel.StatusEnabled).
		SetBaseURL(upstream.URL).
		SetCredentials(objects.ChannelCredentials{APIKey: "sk-upstream-super-secret"}).
		SetSupportedModels([]string{"swe-2", "swe-2.1"}).
		SetDefaultTestModel("swe-2").
		SetTags([]string{"我们组"}).
		SaveX(ctx)
	bizCh := &biz.Channel{Channel: ch, Outbound: outbound}

	allowed := []string{"swe-2", "swe-2.1"}
	renGroup := db.Project.Create().
		SetName("用户组1").
		SetProfiles(&objects.ProjectProfiles{
			ActiveProfile: "default",
			Profiles: []objects.ProjectProfile{{
				Name:                 "default",
				ChannelTags:          []string{"我们组"},
				ChannelTagsMatchMode: objects.ChannelTagsMatchModeAny,
				ModelIDs:             &allowed,
			}},
		}).
		SaveX(ctx)

	u := db.User.Create().
		SetEmail("member@lab.edu.cn").
		SetPassword("synthetic").
		SetAccessMode(user.AccessModePortal).
		SetCohort("ren-group").
		SaveX(ctx)
	db.UserProject.Create().SetUserID(u.ID).SetProjectID(renGroup.ID).SaveX(ctx)

	channels := biz.NewChannelServiceForTest(db)
	defer channels.Stop()
	channels.SetEnabledChannelsForTest([]*biz.Channel{bizCh})

	cache := xcache.Config{Mode: xcache.ModeMemory}
	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("synthetic-kiki-quota-jwt").SaveX(ctx)
	require.NoError(t, system.SetModelSettings(ctx, biz.SystemModelSettings{
		FallbackToChannelsOnModelNotFound: true,
		QueryAllChannelModels:             true,
	}))
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users})
	models := biz.NewModelService(biz.ModelServiceParams{Ent: db, SystemService: system, ChannelService: channels})
	quota := biz.NewQuotaService(db, system)
	portal := biz.NewPortalService(biz.PortalServiceParams{
		Ent:    db,
		Keys:   keys,
		Models: models,
		Quota:  quota,
		System: system,
		Auth:   auth,
		Users:  users,
	})

	subView, err := portal.EnsureSubscription(contexts.WithUser(ctx, u), renGroup.ID)
	require.NoError(t, err)
	subKey := db.APIKey.GetX(ctx, subView.KeyID)
	require.Equal(t, []string{"我们组"}, subKey.GetActiveProfile().ChannelTags)

	// Seed personal usage: 1 row today, 1 row 3 days ago, 1 row 15 days ago (excluded from 7d),
	// plus another key's row today (must never leak into this key's personal_usage).
	now := time.Now().UTC()
	otherKey := db.APIKey.Create().
		SetUserID(u.ID).
		SetProjectID(renGroup.ID).
		SetName("other").
		SetKey("ah-other-key-9999").
		SetType(apikey.TypePersonal).
		SetPortalManaged(true).
		SaveX(ctx)
	db.UsageLog.Create().
		SetProjectID(renGroup.ID).SetAPIKeyID(subKey.ID).SetChannelID(ch.ID).SetRequestID(1001).
		SetModelID("swe-2").SetPromptTokens(100).SetCompletionTokens(50).SetTotalTokens(150).
		SetSource(usagelog.SourceAPI).SetFormat("anthropic/messages").SetCreatedAt(now).SaveX(ctx)
	db.UsageLog.Create().
		SetProjectID(renGroup.ID).SetAPIKeyID(subKey.ID).SetChannelID(ch.ID).SetRequestID(1002).
		SetModelID("swe-2.1").SetPromptTokens(200).SetCompletionTokens(100).SetTotalTokens(300).
		SetSource(usagelog.SourceAPI).SetFormat("anthropic/messages").SetCreatedAt(now.AddDate(0, 0, -3)).SaveX(ctx)
	db.UsageLog.Create().
		SetProjectID(renGroup.ID).SetAPIKeyID(subKey.ID).SetChannelID(ch.ID).SetRequestID(1003).
		SetModelID("swe-2.1").SetPromptTokens(500).SetCompletionTokens(500).SetTotalTokens(1000).
		SetSource(usagelog.SourceAPI).SetFormat("anthropic/messages").SetCreatedAt(now.AddDate(0, 0, -15)).SaveX(ctx)
	db.UsageLog.Create().
		SetProjectID(renGroup.ID).SetAPIKeyID(otherKey.ID).SetChannelID(ch.ID).SetRequestID(1004).
		SetModelID("swe-2").SetPromptTokens(9000).SetCompletionTokens(9000).SetTotalTokens(18000).
		SetSource(usagelog.SourceAPI).SetFormat("anthropic/messages").SetCreatedAt(now).SaveX(ctx)

	h := NewKikiQuotaHandlers(KikiQuotaHandlersParams{
		Ent:           db,
		PortalService: portal,
		SystemService: system,
	})
	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.GET("/v1/kiki/quota", middleware.WithIPBlocklist(system), h.Quota)

	// 1. Missing or invalid Bearer key -> 401 (never falls back to AllowNoAuth).
	for _, hdr := range []string{"", "Basic abc", "Bearer ", "Bearer ah-nonexistent"} {
		req := httptest.NewRequest(http.MethodGet, "/v1/kiki/quota", nil)
		if hdr != "" {
			req.Header.Set("Authorization", hdr)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code, "header=%q body=%s", hdr, rec.Body.String())
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	}

	// 2. Valid Bearer key -> 200 with exact schema, explicit channel_tags, group_slug,
	// personal usage windows, and desensitized pool_quotas with live apiFormats.
	req := httptest.NewRequest(http.MethodGet, "/v1/kiki/quota", nil)
	req.Header.Set("Authorization", "Bearer "+subKey.Key)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	bodyText := rec.Body.String()
	require.NotContains(t, bodyText, "secret-upstream")
	require.NotContains(t, bodyText, "sk-upstream-super-secret")
	require.NotContains(t, bodyText, "member@lab.edu.cn")
	require.NotContains(t, bodyText, subKey.Key)

	var resp kikiKeyQuotaResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, "kiki.key_quota", resp.Object)
	require.NotEmpty(t, resp.GeneratedAt)
	require.Equal(t, subKey.ID, resp.Key.ID)
	require.Equal(t, biz.DefaultSubscriptionAPIKeyName, resp.Key.Name)
	require.Equal(t, biz.MaskPortalAPIKey(subKey.Key), resp.Key.MaskedKey)
	require.True(t, resp.Key.PortalManaged)
	require.Equal(t, renGroup.ID, resp.Key.ProjectID)
	require.Equal(t, "ren-group", resp.Key.GroupSlug)
	require.Equal(t, "用户组1", resp.Key.GroupName)
	require.Equal(t, []string{"我们组"}, resp.Key.ChannelTags)

	require.Equal(t, 1, resp.PersonalUsage.RequestsToday)
	require.Equal(t, int64(150), resp.PersonalUsage.TokensToday)
	require.Equal(t, 2, resp.PersonalUsage.Requests7d)
	require.Equal(t, int64(450), resp.PersonalUsage.Tokens7d)

	// swe-2 is internal to Kiki explore (Published: false in DefaultPortalModelSeries),
	// so PoolQuotas returns only swe-2-1 and never leaks swe-2 as auto-swe-2.
	require.Len(t, resp.PoolQuotas, 1)
	bySlug := map[string]*objects.PortalSeriesQuota{}
	for _, sq := range resp.PoolQuotas {
		bySlug[sq.Slug] = sq
	}
	require.NotContains(t, bySlug, "swe-2")
	require.NotContains(t, bySlug, "auto-swe-2")
	require.Contains(t, bySlug, "swe-2-1")
	require.Equal(t, []string{"anthropic/messages"}, bySlug["swe-2-1"].APIFormats)
	require.Contains(t, bySlug["swe-2-1"].ExpectedQuota, "限时提供至 2026-12-19")

	// 3. IP restriction enforced -> 403.
	db.APIKey.UpdateOneID(subKey.ID).SetAllowedIps([]string{"198.51.100.77"}).SaveX(ctx)
	ipReq := httptest.NewRequest(http.MethodGet, "/v1/kiki/quota", nil)
	ipReq.RemoteAddr = "203.0.113.5:1234"
	ipReq.Header.Set("Authorization", "Bearer "+subKey.Key)
	ipRec := httptest.NewRecorder()
	router.ServeHTTP(ipRec, ipReq)
	require.Equal(t, http.StatusForbidden, ipRec.Code, ipRec.Body.String())

	// 4. Disabled key -> 401.
	db.APIKey.UpdateOneID(subKey.ID).SetStatus(apikey.StatusDisabled).SaveX(ctx)
	disReq := httptest.NewRequest(http.MethodGet, "/v1/kiki/quota", nil)
	disReq.Header.Set("Authorization", "Bearer "+subKey.Key)
	disRec := httptest.NewRecorder()
	router.ServeHTTP(disRec, disReq)
	require.Equal(t, http.StatusUnauthorized, disRec.Code, disRec.Body.String())
}
