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
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
)

func TestPortalAdminUsageHTTP_AuthGuardAndPayload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:portal-admin-usage-http-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()

	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	cache := xcache.Config{Mode: xcache.ModeMemory}

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("portal-usage-http-jwt-secret").SaveX(ctx)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	defer keys.Stop()

	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keys})
	quota := biz.NewQuotaService(db, system)
	portal := biz.NewPortalService(biz.PortalServiceParams{
		Ent:    db,
		Keys:   keys,
		Quota:  quota,
		System: system,
		Auth:   auth,
		Users:  users,
	})
	handler := NewPortalAdminUsageHandlers(PortalAdminUsageHandlersParams{PortalService: portal})

	owner := db.User.Create().
		SetEmail("nailong@xter.org").
		SetPassword("unused").
		SetIsOwner(true).
		SetAccessMode(user.AccessModeLegacy).
		SetStatus(user.StatusActivated).
		SaveX(ctx)

	portalMember := db.User.Create().
		SetEmail("student@zju.edu.cn").
		SetPassword("unused").
		SetLastName("吴").
		SetFirstName("佳乐").
		SetCohort("ren-group").
		SetAccessMode(user.AccessModePortal).
		SetStatus(user.StatusActivated).
		SaveX(ctx)

	unprivLegacy := db.User.Create().
		SetEmail("viewer@zju.edu.cn").
		SetPassword("unused").
		SetIsOwner(false).
		SetAccessMode(user.AccessModeLegacy).
		SetStatus(user.StatusActivated).
		SaveX(ctx)

	proj := db.Project.Create().SetName("任老师组").SetStatus(project.StatusActive).SaveX(ctx)
	db.UserProject.Create().SetUserID(portalMember.ID).SetProjectID(proj.ID).SaveX(ctx)

	secretKeyVal := "ah-NEVER-LEAK-THIS-SECRET-KEY-123456"
	k := db.APIKey.Create().
		SetKey(secretKeyVal).
		SetName("student-key").
		SetType(apikey.TypePersonal).
		SetPortalManaged(true).
		SetStatus(apikey.StatusEnabled).
		SetProfiles(&objects.APIKeyProfiles{}).
		SetUserID(portalMember.ID).
		SetProjectID(proj.ID).
		SaveX(ctx)

	db.UsageLog.Create().
		SetAPIKeyID(k.ID).
		SetProjectID(proj.ID).
		SetModelID("gpt-6.2-sol").
		SetPromptTokens(5000).
		SetPromptCachedTokens(3500).
		SetCompletionTokens(1200).
		SetTotalTokens(6200).
		SetCreatedAt(time.Now().UTC()).
		SaveX(ctx)

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	adminGroup := router.Group("/admin", middleware.WithJWTAuth(auth), middleware.WithLegacyUser(), middleware.WithProjectID())
	adminGroup.GET("/portal/usage-stats", handler.GetUsageStats)

	ownerToken, err := auth.GenerateJWTToken(ctx, owner)
	require.NoError(t, err)
	portalToken, err := auth.GenerateJWTToken(ctx, portalMember)
	require.NoError(t, err)
	unprivToken, err := auth.GenerateJWTToken(ctx, unprivLegacy)
	require.NoError(t, err)

	doGet := func(path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Unauthenticated -> 401
	require.Equal(t, http.StatusUnauthorized, doGet("/admin/portal/usage-stats", "").Code)

	// 2. Portal member JWT -> 403 Forbidden (critical security invariant)
	portalRec := doGet("/admin/portal/usage-stats?period=2d", portalToken)
	require.Equal(t, http.StatusForbidden, portalRec.Code)

	// 3. Unprivileged legacy user -> 403 Forbidden
	unprivRec := doGet("/admin/portal/usage-stats?period=2d", unprivToken)
	require.Equal(t, http.StatusForbidden, unprivRec.Code)

	// 4. Owner with invalid period -> 400 Bad Request
	badRec := doGet("/admin/portal/usage-stats?period=999d", ownerToken)
	require.Equal(t, http.StatusBadRequest, badRec.Code)

	// 5. Owner with valid period -> 200 OK with aggregated data and zero plaintext secrets
	okRec := doGet("/admin/portal/usage-stats?period=2d", ownerToken)
	require.Equal(t, http.StatusOK, okRec.Code, okRec.Body.String())
	require.NotContains(t, okRec.Body.String(), secretKeyVal)

	var body biz.PortalAdminUsageResponse
	require.NoError(t, json.Unmarshal(okRec.Body.Bytes(), &body))
	require.Equal(t, "2d", body.Window.Period)
	require.Len(t, body.MembersAndKeys, 1)
	require.Equal(t, "吴佳乐", body.MembersAndKeys[0].DisplayName)
	require.Equal(t, int64(6200), body.MembersAndKeys[0].TotalTokens)
	require.Equal(t, int64(1200), body.MembersAndKeys[0].OutputTokens)
	require.Len(t, body.ModelTotals, 1)
	require.Equal(t, "gpt-6.2-sol", body.ModelTotals[0].ModelID)
}
