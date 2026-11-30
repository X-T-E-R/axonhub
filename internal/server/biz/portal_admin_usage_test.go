package biz

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
)

func TestPortalAdminUsageStats_AggregationBucketsZeroUsageSoftDeleteAndRedaction(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:portal-admin-usage-"+uuid.NewString()+"?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	owner := client.User.Create().
		SetEmail("nailong@xter.org").
		SetPassword("hashed-secret").
		SetFirstName("Admin").
		SetLastName("Owner").
		SetIsOwner(true).
		SetAccessMode(user.AccessModeLegacy).
		SetStatus(user.StatusActivated).
		SaveX(ctx)

	scopedLegacy := client.User.Create().
		SetEmail("analyst@xter.org").
		SetPassword("hashed-secret").
		SetAccessMode(user.AccessModeLegacy).
		SetStatus(user.StatusActivated).
		SetScopes([]string{string(scopes.ScopeReadDashboard)}).
		SaveX(ctx)

	unprivilegedLegacy := client.User.Create().
		SetEmail("plain-legacy@xter.org").
		SetPassword("hashed-secret").
		SetAccessMode(user.AccessModeLegacy).
		SetStatus(user.StatusActivated).
		SaveX(ctx)

	memberActive := client.User.Create().
		SetEmail("xiaojian@zju.edu.cn").
		SetPassword("hashed-secret").
		SetLastName("肖").
		SetFirstName("健").
		SetCohort("ren-group").
		SetAccessMode(user.AccessModePortal).
		SetStatus(user.StatusActivated).
		SaveX(ctx)

	memberShared := client.User.Create().
		SetEmail("fangxinlei@zju.edu.cn").
		SetPassword("hashed-secret").
		SetLastName("房").
		SetFirstName("鑫磊").
		SetCohort("cao-group").
		SetAccessMode(user.AccessModePortal).
		SetStatus(user.StatusActivated).
		SaveX(ctx)

	memberZero := client.User.Create().
		SetEmail("inactive-student@zju.edu.cn").
		SetPassword("hashed-secret").
		SetLastName("陈").
		SetFirstName("未用").
		SetCohort("ren-group").
		SetAccessMode(user.AccessModePortal).
		SetStatus(user.StatusActivated).
		SaveX(ctx)

	defaultProj := client.Project.Create().SetName("Default").SetStatus(project.StatusActive).SaveX(ctx)
	renProj := client.Project.Create().SetName("任老师组").SetStatus(project.StatusActive).SaveX(ctx)
	caoProj := client.Project.Create().SetName("共享池").SetStatus(project.StatusActive).SaveX(ctx)

	client.UserProject.Create().SetUserID(memberActive.ID).SetProjectID(renProj.ID).SaveX(ctx)
	client.UserProject.Create().SetUserID(memberShared.ID).SetProjectID(caoProj.ID).SaveX(ctx)
	client.UserProject.Create().SetUserID(memberZero.ID).SetProjectID(renProj.ID).SaveX(ctx)

	mkKey := func(u *ent.User, p *ent.Project, name, secret string, managed bool, status apikey.Status) *ent.APIKey {
		return client.APIKey.Create().
			SetKey(secret).
			SetName(name).
			SetType(apikey.TypePersonal).
			SetPortalManaged(managed).
			SetStatus(status).
			SetProfiles(&objects.APIKeyProfiles{}).
			SetUserID(u.ID).
			SetProjectID(p.ID).
			SaveX(ctx)
	}

	kXiaoActive := mkKey(memberActive, renProj, "xiaojian-main", "ah-SECRET-XIAO-ACTIVE-9999", true, apikey.StatusEnabled)
	kXiaoDeleted := mkKey(memberActive, renProj, "xiaojian-old", "ah-SECRET-XIAO-DELETED-8888", true, apikey.StatusArchived)
	kFang := mkKey(memberShared, caoProj, "fang-main", "ah-SECRET-FANG-7777", true, apikey.StatusEnabled)
	_ = mkKey(memberZero, renProj, "chen-zero", "ah-SECRET-ZERO-6666", true, apikey.StatusEnabled)

	kSelfMain := mkKey(owner, defaultProj, "付费key", "ah-SECRET-SELF-MAIN-1111", false, apikey.StatusEnabled)
	kSelfWuhan := mkKey(owner, defaultProj, "wuhan-nb-stack-kiki", "ah-SECRET-SELF-WUHAN-2222", false, apikey.StatusEnabled)
	kSelfDecision := mkKey(owner, defaultProj, "decision-and-search", "ah-SECRET-SELF-DEC-3333", false, apikey.StatusEnabled)
	kExternal1 := mkKey(owner, defaultProj, "付费key1", "ah-SECRET-EXT-1-4444", false, apikey.StatusEnabled)
	kExternal2 := mkKey(owner, defaultProj, "付费key2", "ah-SECRET-EXT-2-5555", false, apikey.StatusEnabled)

	// Soft-delete xiaojian-old so we prove historical usage is still attributed to 肖健.
	require.NoError(t, client.APIKey.DeleteOneID(kXiaoDeleted.ID).Exec(ctx))

	// Regression fixture (F1): soft-deleted portal user & disabled raw key that had usage
	// 4 days ago (inside 7d dailySeries) but ZERO usage in the 2d window.
	memberDeleted := client.User.Create().
		SetEmail("deleted-student@zju.edu.cn").
		SetPassword("hashed-secret").
		SetLastName("已").
		SetFirstName("删").
		SetCohort("ren-group").
		SetAccessMode(user.AccessModePortal).
		SetStatus(user.StatusActivated).
		SaveX(ctx)
	kDeletedMember := mkKey(memberDeleted, renProj, "deleted-member-key", "ah-SECRET-DEL-MEM-0001", true, apikey.StatusEnabled)
	kDisabledRaw := mkKey(owner, defaultProj, "retired-raw-key", "ah-SECRET-RET-RAW-0002", false, apikey.StatusDisabled)
	require.NoError(t, client.User.DeleteOneID(memberDeleted.ID).Exec(ctx))

	systemService := NewSystemService(SystemServiceParams{Ent: client})
	quotaService := NewQuotaService(client, systemService)
	portalService := NewPortalService(PortalServiceParams{
		Ent:    client,
		Quota:  quotaService,
		System: systemService,
	})

	loc := systemService.TimeLocation(ctx)
	nowLocal := time.Now().In(loc)
	todayNoon := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 10, 0, 0, 0, loc)
	if todayNoon.After(nowLocal) {
		todayNoon = nowLocal.Add(-5 * time.Minute)
	}
	yesterdayNoon := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 12, 0, 0, 0, loc).AddDate(0, 0, -1)
	fourDaysAgo := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 12, 0, 0, 0, loc).AddDate(0, 0, -4)

	addLog := func(k *ent.APIKey, modelID string, prompt, cached, output, total int64, ts time.Time) {
		client.UsageLog.Create().
			SetAPIKeyID(k.ID).
			SetProjectID(k.ProjectID).
			SetModelID(modelID).
			SetPromptTokens(prompt).
			SetPromptCachedTokens(cached).
			SetCompletionTokens(output).
			SetTotalTokens(total).
			SetCreatedAt(ts.UTC()).
			SaveX(ctx)
	}

	// Today + Yesterday usage (in default 2d window)
	addLog(kXiaoActive, "gemini-4-neon", 1000, 800, 300, 1300, todayNoon)
	addLog(kXiaoDeleted, "gpt-6.2-sol", 500, 100, 200, 700, yesterdayNoon)
	addLog(kFang, "claude-opus-5-5", 2000, 1500, 500, 2500, todayNoon)
	addLog(kExternal1, "gpt-6.2-sol", 8000, 4000, 2000, 10000, todayNoon)
	addLog(kExternal2, "gpt-6-luna", 3000, 0, 1000, 4000, yesterdayNoon)
	addLog(kSelfMain, "gemini-4-carbon", 900000, 800000, 100000, 1000000, todayNoon)
	addLog(kSelfWuhan, "gpt-6.2-sol", 50000, 25000, 10000, 60000, yesterdayNoon)
	addLog(kSelfDecision, "deepseek-v4.1-flash", 20000, 10000, 5000, 25000, todayNoon)

	// Older usage (4 days ago -> excluded from 2d, included in 7d & 7d dailySeries)
	addLog(kXiaoActive, "gemini-4-neon", 4000, 2000, 1000, 5000, fourDaysAgo)
	addLog(kDeletedMember, "gemini-4-neon", 800, 200, 200, 1000, fourDaysAgo)
	addLog(kDisabledRaw, "gpt-6-luna", 900, 100, 100, 1000, fourDaysAgo)

	// Permission checks:
	_, err := portalService.AdminUsageStats(contexts.WithUser(ctx, memberActive), "2d")
	require.ErrorIs(t, err, ErrPortalUsageForbidden)

	_, err = portalService.AdminUsageStats(contexts.WithUser(ctx, unprivilegedLegacy), "2d")
	require.ErrorIs(t, err, ErrPortalUsageForbidden)

	_, err = portalService.AdminUsageStats(contexts.WithUser(ctx, scopedLegacy), "2d")
	require.NoError(t, err)

	_, err = portalService.AdminUsageStats(contexts.WithUser(ctx, owner), "invalid_period")
	require.ErrorIs(t, err, ErrInvalidPortalUsagePeriod)

	// Owner 2d query:
	resp2d, err := portalService.AdminUsageStats(contexts.WithUser(ctx, owner), "")
	require.NoError(t, err)
	require.Equal(t, "2d", resp2d.Window.Period)
	require.Equal(t, 7, resp2d.Window.DailyRangeDays)
	require.Len(t, resp2d.DailySeries, 7)

	// SECURITY: Verify ZERO plaintext API key secrets appear anywhere in serialized JSON.
	encoded, err := json.Marshal(resp2d)
	require.NoError(t, err)
	rawJSON := string(encoded)
	for _, secret := range []string{
		"ah-SECRET-XIAO-ACTIVE-9999",
		"ah-SECRET-XIAO-DELETED-8888",
		"ah-SECRET-FANG-7777",
		"ah-SECRET-ZERO-6666",
		"ah-SECRET-SELF-MAIN-1111",
		"ah-SECRET-SELF-WUHAN-2222",
		"ah-SECRET-SELF-DEC-3333",
		"ah-SECRET-EXT-1-4444",
		"ah-SECRET-EXT-2-5555",
	} {
		require.NotContains(t, rawJSON, secret)
	}

	byID := make(map[string]*PortalAdminUsageItem, len(resp2d.MembersAndKeys))
	for _, item := range resp2d.MembersAndKeys {
		byID[item.ID] = item
	}

	// Verify active portal member combines both active & soft-deleted portal-managed keys in 2d window.
	xiao := byID["user:"+itoa(memberActive.ID)]
	require.NotNil(t, xiao)
	require.Equal(t, PortalUsageKindPortalUser, xiao.Kind)
	require.Equal(t, PortalUsageBucketPortalMember, xiao.DefaultBucket)
	require.Equal(t, "肖健", xiao.DisplayName)
	require.Equal(t, "ren-group", xiao.Cohort)
	require.Equal(t, int64(2), xiao.Requests)
	require.Equal(t, int64(600), xiao.UncachedInputTokens) // (1000-800) + (500-100)
	require.Equal(t, int64(900), xiao.CachedInputTokens)
	require.Equal(t, int64(500), xiao.OutputTokens)
	require.Equal(t, int64(2000), xiao.TotalTokens)
	require.Len(t, xiao.Models, 2)
	require.Equal(t, "gemini-4-neon", xiao.Models[0].ModelID)
	require.Equal(t, "gpt-6.2-sol", xiao.Models[1].ModelID)

	// Verify 0-usage active portal member is retained with 0 requests and nil LastActiveAt.
	zeroItem := byID["user:"+itoa(memberZero.ID)]
	require.NotNil(t, zeroItem)
	require.Equal(t, "陈未用", zeroItem.DisplayName)
	require.Equal(t, int64(0), zeroItem.Requests)
	require.Equal(t, int64(0), zeroItem.TotalTokens)
	require.Nil(t, zeroItem.LastActiveAt)

	// Regression check (F1): out-of-window soft-deleted portal member & disabled raw key
	// MUST NOT pollute MembersAndKeys in 2d, while still contributing to 7d DailySeries.
	require.Nil(t, byID["user:"+itoa(memberDeleted.ID)], "deleted portal user with 0 usage in 2d must not pollute MembersAndKeys")
	require.Nil(t, byID["key:"+itoa(kDisabledRaw.ID)], "disabled raw key with 0 usage in 2d must not pollute MembersAndKeys")
	fourDaysAgoDate := fourDaysAgo.In(loc).Format("2006-01-02")
	var foundFourDaysAgo *PortalAdminDailyPoint
	for _, pt := range resp2d.DailySeries {
		if pt.Date == fourDaysAgoDate {
			foundFourDaysAgo = pt
			break
		}
	}
	require.NotNil(t, foundFourDaysAgo)
	require.Equal(t, int64(6000), foundFourDaysAgo.PortalTokens)      // 5000 (xiao) + 1000 (deleted member)
	require.Equal(t, int64(1000), foundFourDaysAgo.ExternalRawTokens) // 1000 (disabled raw key)

	// Verify cao-group label alignment (F2).
	fang := byID["user:"+itoa(memberShared.ID)]
	require.NotNil(t, fang)
	require.Equal(t, "曹老师组", fang.GroupLabel)

	// Verify default bucket classification on raw keys.
	require.Equal(t, PortalUsageBucketSelfRaw, byID["key:"+itoa(kSelfMain.ID)].DefaultBucket)
	require.Equal(t, PortalUsageBucketSelfRaw, byID["key:"+itoa(kSelfWuhan.ID)].DefaultBucket)
	require.Equal(t, PortalUsageBucketSelfRaw, byID["key:"+itoa(kSelfDecision.ID)].DefaultBucket)
	require.Equal(t, PortalUsageBucketExternalRaw, byID["key:"+itoa(kExternal1.ID)].DefaultBucket)
	require.Equal(t, PortalUsageBucketExternalRaw, byID["key:"+itoa(kExternal2.ID)].DefaultBucket)

	// Verify 7d window includes the 4-days-ago usage log.
	resp7d, err := portalService.AdminUsageStats(contexts.WithUser(ctx, owner), "7d")
	require.NoError(t, err)
	var xiao7d *PortalAdminUsageItem
	for _, it := range resp7d.MembersAndKeys {
		if it.ID == "user:"+itoa(memberActive.ID) {
			xiao7d = it
			break
		}
	}
	require.NotNil(t, xiao7d)
	require.Equal(t, int64(3), xiao7d.Requests)
	require.Equal(t, int64(7000), xiao7d.TotalTokens)

	// Verify yesterday window strictly excludes today's usage.
	respYest, err := portalService.AdminUsageStats(contexts.WithUser(ctx, owner), "yesterday")
	require.NoError(t, err)
	var xiaoYest *PortalAdminUsageItem
	for _, it := range respYest.MembersAndKeys {
		if it.ID == "user:"+itoa(memberActive.ID) {
			xiaoYest = it
			break
		}
	}
	require.NotNil(t, xiaoYest)
	require.Equal(t, int64(1), xiaoYest.Requests)
	require.Equal(t, int64(700), xiaoYest.TotalTokens)
}

func itoa(v int) string {
	const digits = "0123456789"
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = digits[v%10]
		v /= 10
	}
	return string(buf[i:])
}
