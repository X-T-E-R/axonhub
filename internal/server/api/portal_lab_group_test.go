package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/gql"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/internal/server/portalgql"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

func TestPortalSelfServiceLabGroupSwitch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:lab-group-switch-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	cache := xcache.Config{Mode: xcache.ModeMemory}

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("lab-switch-jwt-secret").SaveX(ctx)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	defer keys.Stop()

	labCfg := biz.PortalLabConfig{
		SubscriptionSecret: "lab-switch-hmac-secret-0123456789abcdef0123456789abcdef0123456789",
		PublicOrigin:       "https://kiki.zjuam.art",
		BasePackPath:       filepath.Join(t.TempDir(), "base-pack.tgz"),
	}
	baseCfgToml := `default_provider = "axon"
default_model = "gpt-6.2-sol"

[providers.axon]
type = "openai"
base_url = "https://api.zjuam.art/v1"

[models.'gpt-6.2-sol']
provider = "axon"
model = "gpt-6.2-sol"
`
	require.NoError(t, os.WriteFile(labCfg.BasePackPath, makeTestTarGz(t, map[string]string{
		"config/config.toml": baseCfgToml,
	}), 0o600))

	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keys, PortalLab: labCfg})
	owner := db.User.Create().SetEmail("owner@zjuam.art").SetPassword("unused").SetIsOwner(true).SaveX(ctx)
	legacyUser := db.User.Create().SetEmail("legacy@zjuam.art").SetPassword("unused").SetAccessMode(user.AccessModeLegacy).SaveX(ctx)

	chShared := db.Channel.Create().
		SetName("SharedPool").
		SetType(channel.TypeOpenaiResponses).
		SetBaseURL("http://127.0.0.1:1").
		SetCredentials(objects.ChannelCredentials{APIKey: "upstream-secret"}).
		SetSupportedModels([]string{"gpt-6.2-sol", "gemini-4-neon"}).
		SetDefaultTestModel("gpt-6.2-sol").
		SetTags([]string{"我们组", "共享曹"}).
		SaveX(ctx)
	outbound, err := responses.NewOutboundTransformer(chShared.BaseURL, "upstream-secret")
	require.NoError(t, err)
	channels := biz.NewChannelServiceForTest(db)
	defer channels.Stop()
	channels.SetEnabledChannelsForTest([]*biz.Channel{{Channel: chShared, Outbound: outbound}})

	allowedModels := []string{"gpt-6.2-sol", "gemini-4-neon"}
	renProj := db.Project.Create().
		SetName("用户组1").
		SetProfiles(&objects.ProjectProfiles{
			ActiveProfile: "Default",
			Profiles: []objects.ProjectProfile{{
				Name:                 "Default",
				ModelIDs:             &allowedModels,
				ChannelTags:          []string{"我们组"},
				ChannelTagsMatchMode: objects.ChannelTagsMatchModeAny,
			}},
		}).
		SaveX(ctx)
	caoProj := db.Project.Create().
		SetName("合作交流组").
		SetProfiles(&objects.ProjectProfiles{
			ActiveProfile: "Default",
			Profiles: []objects.ProjectProfile{{
				Name:                 "Default",
				ModelIDs:             &allowedModels,
				ChannelTags:          []string{"共享曹"},
				ChannelTagsMatchMode: objects.ChannelTagsMatchModeAny,
			}},
		}).
		SaveX(ctx)

	models := biz.NewModelService(biz.ModelServiceParams{Ent: db, SystemService: system, ChannelService: channels})
	quota := biz.NewQuotaService(db, system)
	portal := biz.NewPortalService(biz.PortalServiceParams{
		Ent:       db,
		Keys:      keys,
		Models:    models,
		Quota:     quota,
		System:    system,
		Auth:      auth,
		Users:     users,
		PortalLab: labCfg,
	})
	pgql := portalgql.NewGraphqlHandlers(portal, users)
	agql := gql.NewGraphqlHandlers(gql.Dependencies{Ent: db, AuthService: auth, UserService: users, ProjectService: projects, SystemService: system})
	authHandlers := NewAuthHandlers(AuthHandlersParams{AuthService: auth})
	subHandlers := NewPortalSubHandlers(PortalSubHandlersParams{PortalService: portal})
	kikiQuotaHandlers := NewKikiQuotaHandlers(KikiQuotaHandlersParams{Ent: db, PortalService: portal, SystemService: system})

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.POST("/admin/auth/signup", authHandlers.SignUp)
	router.POST("/admin/auth/signin", authHandlers.SignIn)
	router.GET("/api/sub/:tokenWithExt", subHandlers.Download)
	router.GET("/v1/kiki/quota", kikiQuotaHandlers.Quota)
	router.POST("/portal/graphql", middleware.WithJWTAuth(auth), func(c *gin.Context) { pgql.Graphql.ServeHTTP(c.Writer, c.Request) })
	router.POST("/admin/graphql", middleware.WithJWTAuth(auth), middleware.WithLegacyUser(), middleware.WithProjectID(), func(c *gin.Context) { agql.Graphql.ServeHTTP(c.Writer, c.Request) })

	adminToken, err := auth.GenerateJWTToken(ctx, owner)
	require.NoError(t, err)
	legacyToken, err := auth.GenerateJWTToken(ctx, legacyUser)
	require.NoError(t, err)

	doJSON := func(method, path, token string, payload any) *httptest.ResponseRecorder {
		var bodyReader *bytes.Reader
		if payload != nil {
			raw, mErr := json.Marshal(payload)
			require.NoError(t, mErr)
			bodyReader = bytes.NewReader(raw)
		} else {
			bodyReader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, bodyReader)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Project-ID", fmt.Sprintf("gid://axonhub/Project/%d", renProj.ID))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// Enable registration and create a shared invite.
	rec := doJSON("POST", "/admin/graphql", adminToken, map[string]any{"query": `mutation{setInvitationRegistration(enabled:true)}`})
	require.Equal(t, http.StatusOK, rec.Code)

	rec = doJSON("POST", "/admin/graphql", adminToken, map[string]any{
		"query": fmt.Sprintf(`mutation{createRegistrationInvite(input:{projectID:%d,maxUses:10,code:"amgroup_test",cohort:"lab-core"}){code}}`, renProj.ID),
	})
	require.Equal(t, http.StatusOK, rec.Code)

	// Register User A (ren-group) and User B (ren-group, must remain untouched).
	for _, email := range []string{"usera@zju.edu.cn", "userb@zju.edu.cn"} {
		rec = doJSON("POST", "/admin/auth/signup", "", map[string]any{
			"email":           email,
			"fullName":        "测试同学",
			"labGroup":        "ren-group",
			"password":        "StrongPass123!",
			"confirmPassword": "StrongPass123!",
			"inviteCode":      "amgroup_test",
		})
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	}

	// Sign in as User A.
	rec = doJSON("POST", "/admin/auth/signin", "", map[string]any{
		"email":    "usera@zju.edu.cn",
		"password": "StrongPass123!",
	})
	require.Equal(t, http.StatusOK, rec.Code)
	var signInResp struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &signInResp))
	userAToken := signInResp.Token

	userAEnt := db.User.Query().Where(user.EmailEQ("usera@zju.edu.cn")).OnlyX(ctx)
	userBEnt := db.User.Query().Where(user.EmailEQ("userb@zju.edu.cn")).OnlyX(ctx)
	keyA := db.APIKey.Query().Where(apikey.UserIDEQ(userAEnt.ID)).OnlyX(ctx)
	originalKeySecret := keyA.Key

	// Fetch initial subscription URL for User A in renProj.
	rec = doJSON("POST", "/portal/graphql", userAToken, map[string]any{
		"query":     `query($pid:Int!){subscription(projectID:$pid){subscriptionURL keyID cohort}}`,
		"variables": map[string]any{"pid": renProj.ID},
	})
	require.Equal(t, http.StatusOK, rec.Code)
	var subBefore struct {
		Data struct {
			Subscription struct {
				SubscriptionURL string `json:"subscriptionURL"`
				KeyID           int    `json:"keyID"`
				Cohort          string `json:"cohort"`
			} `json:"subscription"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &subBefore))
	require.Equal(t, "ren-group", subBefore.Data.Subscription.Cohort)
	oldSubPath := strings.TrimPrefix(subBefore.Data.Subscription.SubscriptionURL, labCfg.PublicOrigin)
	require.True(t, strings.HasPrefix(oldSubPath, "/api/sub/"))

	// Initial /api/sub and /v1/kiki/quota work for ren-group.
	subGet := httptest.NewRecorder()
	router.ServeHTTP(subGet, httptest.NewRequest("GET", oldSubPath, nil))
	require.Equal(t, http.StatusOK, subGet.Code)

	quotaBefore := doJSON("GET", "/v1/kiki/quota", originalKeySecret, nil)
	require.Equal(t, http.StatusOK, quotaBefore.Code)
	var qResp struct {
		Key struct {
			ProjectID   int      `json:"project_id"`
			GroupSlug   string   `json:"group_slug"`
			GroupName   string   `json:"group_name"`
			ChannelTags []string `json:"channel_tags"`
		} `json:"key"`
	}
	require.NoError(t, json.Unmarshal(quotaBefore.Body.Bytes(), &qResp))
	require.Equal(t, renProj.ID, qResp.Key.ProjectID)
	require.Equal(t, "ren-group", qResp.Key.GroupSlug)
	require.Equal(t, []string{"我们组"}, qResp.Key.ChannelTags)

	// Negative check 1: Unauthenticated request rejected (401).
	unauthRec := doJSON("POST", "/portal/graphql", "", map[string]any{
		"query": `mutation{updateLabGroup(labGroup:"cao-group"){id cohort}}`,
	})
	require.Equal(t, http.StatusUnauthorized, unauthRec.Code)

	// Negative check 2: Invalid / non-whitelisted labGroup values rejected.
	for _, bad := range []string{"", "lab-core", "admin", "任老师组", "cao-group; DROP TABLE users"} {
		badRec := doJSON("POST", "/portal/graphql", userAToken, map[string]any{
			"query":     `mutation($g:String!){updateLabGroup(labGroup:$g){id cohort}}`,
			"variables": map[string]any{"g": bad},
		})
		require.Equal(t, http.StatusOK, badRec.Code)
		require.Contains(t, badRec.Body.String(), "invalid lab group")
	}

	// Negative check 3: Owner and legacy users cannot use portal lab-group switcher.
	for _, tok := range []string{adminToken, legacyToken} {
		deniedRec := doJSON("POST", "/portal/graphql", tok, map[string]any{
			"query": `mutation{updateLabGroup(labGroup:"cao-group"){id cohort}}`,
		})
		require.Equal(t, http.StatusOK, deniedRec.Code)
		require.Contains(t, deniedRec.Body.String(), "only available for portal accounts")
	}

	// Positive switch: User A switches ren-group -> cao-group.
	switchRec := doJSON("POST", "/portal/graphql", userAToken, map[string]any{
		"query": `mutation{updateLabGroup(labGroup:"cao-group"){id email cohort}}`,
	})
	require.Equal(t, http.StatusOK, switchRec.Code)
	var switchResp struct {
		Data struct {
			UpdateLabGroup struct {
				ID     int    `json:"id"`
				Email  string `json:"email"`
				Cohort string `json:"cohort"`
			} `json:"updateLabGroup"`
		} `json:"data"`
		Errors []any `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(switchRec.Body.Bytes(), &switchResp))
	require.Empty(t, switchResp.Errors)
	require.Equal(t, userAEnt.ID, switchResp.Data.UpdateLabGroup.ID)
	require.Equal(t, "cao-group", switchResp.Data.UpdateLabGroup.Cohort)

	// Groups query now shows ONLY caoProj (no stale renProj).
	groupsRec := doJSON("POST", "/portal/graphql", userAToken, map[string]any{
		"query": `query{groups{id name member callable}}`,
	})
	require.Equal(t, http.StatusOK, groupsRec.Code)
	var groupsResp struct {
		Data struct {
			Groups []struct {
				ID       int    `json:"id"`
				Name     string `json:"name"`
				Member   bool   `json:"member"`
				Callable bool   `json:"callable"`
			} `json:"groups"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(groupsRec.Body.Bytes(), &groupsResp))
	require.Len(t, groupsResp.Data.Groups, 1)
	require.Equal(t, caoProj.ID, groupsResp.Data.Groups[0].ID)
	require.True(t, groupsResp.Data.Groups[0].Member)
	require.True(t, groupsResp.Data.Groups[0].Callable)

	// Existing personal API key secret STILL WORKS and now maps to caoProj + ["共享曹"].
	quotaAfter := doJSON("GET", "/v1/kiki/quota", originalKeySecret, nil)
	require.Equal(t, http.StatusOK, quotaAfter.Code, quotaAfter.Body.String())
	require.NoError(t, json.Unmarshal(quotaAfter.Body.Bytes(), &qResp))
	require.Equal(t, caoProj.ID, qResp.Key.ProjectID)
	require.Equal(t, "cao-group", qResp.Key.GroupSlug)
	require.Equal(t, "合作交流组", qResp.Key.GroupName)
	require.Equal(t, []string{"共享曹"}, qResp.Key.ChannelTags)

	// Old subscription URL is revoked (404), and new subscription URL for caoProj works and keeps keyA.ID.
	oldSubGet := httptest.NewRecorder()
	router.ServeHTTP(oldSubGet, httptest.NewRequest("GET", oldSubPath, nil))
	require.Equal(t, http.StatusNotFound, oldSubGet.Code)

	rec = doJSON("POST", "/portal/graphql", userAToken, map[string]any{
		"query":     `query($pid:Int!){subscription(projectID:$pid){subscriptionURL keyID cohort}}`,
		"variables": map[string]any{"pid": caoProj.ID},
	})
	require.Equal(t, http.StatusOK, rec.Code)
	var subAfter struct {
		Data struct {
			Subscription struct {
				SubscriptionURL string `json:"subscriptionURL"`
				KeyID           int    `json:"keyID"`
				Cohort          string `json:"cohort"`
			} `json:"subscription"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &subAfter))
	require.Equal(t, "cao-group", subAfter.Data.Subscription.Cohort)
	require.Equal(t, keyA.ID, subAfter.Data.Subscription.KeyID)
	require.NotEqual(t, subBefore.Data.Subscription.SubscriptionURL, subAfter.Data.Subscription.SubscriptionURL)

	newSubPath := strings.TrimPrefix(subAfter.Data.Subscription.SubscriptionURL, labCfg.PublicOrigin)
	newSubGet := httptest.NewRecorder()
	router.ServeHTTP(newSubGet, httptest.NewRequest("GET", newSubPath, nil))
	require.Equal(t, http.StatusOK, newSubGet.Code)

	// Idempotent repeat (cao-group -> cao-group) succeeds cleanly.
	repeatRec := doJSON("POST", "/portal/graphql", userAToken, map[string]any{
		"query": `mutation{updateLabGroup(labGroup:"cao-group"){id cohort}}`,
	})
	require.Equal(t, http.StatusOK, repeatRec.Code)
	require.NotContains(t, repeatRec.Body.String(), `"errors"`)

	// Round-trip back (cao-group -> ren-group) succeeds cleanly and restores renProj + ["我们组"].
	backRec := doJSON("POST", "/portal/graphql", userAToken, map[string]any{
		"query": `mutation{updateLabGroup(labGroup:"ren-group"){id cohort}}`,
	})
	require.Equal(t, http.StatusOK, backRec.Code)
	require.NotContains(t, backRec.Body.String(), `"errors"`)
	quotaBack := doJSON("GET", "/v1/kiki/quota", originalKeySecret, nil)
	require.Equal(t, http.StatusOK, quotaBack.Code)
	require.NoError(t, json.Unmarshal(quotaBack.Body.Bytes(), &qResp))
	require.Equal(t, renProj.ID, qResp.Key.ProjectID)
	require.Equal(t, "ren-group", qResp.Key.GroupSlug)
	require.Equal(t, []string{"我们组"}, qResp.Key.ChannelTags)

	// Verify User B was completely unaffected.
	freshUserB := db.User.GetX(ctx, userBEnt.ID)
	require.Equal(t, "ren-group", freshUserB.Cohort)
	userBMemberships := db.UserProject.Query().Where(userproject.UserIDEQ(userBEnt.ID)).AllX(ctx)
	require.Len(t, userBMemberships, 1)
	require.Equal(t, renProj.ID, userBMemberships[0].ProjectID)
}
