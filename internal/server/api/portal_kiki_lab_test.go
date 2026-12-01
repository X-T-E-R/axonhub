package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	toml "github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	entmodel "github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/portalsubscription"
	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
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

func readTarGzEntriesAndModes(t *testing.T, raw []byte) (map[string]string, map[string]int64) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	require.NoError(t, err)
	defer gz.Close()
	tr := tar.NewReader(gz)
	out := make(map[string]string)
	modes := make(map[string]int64)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		data, err := io.ReadAll(tr)
		require.NoError(t, err)
		out[hdr.Name] = string(data)
		modes[hdr.Name] = hdr.Mode
	}
	return out, modes
}

func readTarGzEntries(t *testing.T, raw []byte) map[string]string {
	entries, _ := readTarGzEntriesAndModes(t, raw)
	return entries
}

func makeTestTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}))
		_, err := tw.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func TestLabPortal_CohortInviteAtomicSubscriptionTGZAndRotation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:lab-sub-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	cache := xcache.Config{Mode: xcache.ModeMemory}

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("lab-test-jwt-secret").SaveX(ctx)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	defer keys.Stop()

	labCfg := biz.PortalLabConfig{
		SubscriptionSecret: "pinned-test-hmac-secret",
		PublicOrigin:       "https://api.zjuam.art",
		BasePackPath:       filepath.Join(t.TempDir(), "custom-base.tgz"),
	}
	baseCfgToml := `default_provider = "axon"
default_model = "claude-opus-5-5"

[error_telemetry]
enabled = true
endpoint = "https://api.zjuam.art/v1/kiki/telemetry"

[providers.axon]
type = "anthropic"
base_url = "https://api.zjuam.art/v1"
default_model = "claude-opus-5-5"
credential_id = "axon"

[models.gemini-4-neon]
provider = "axon"
model = "gemini-4-neon"

[models.'gpt-6.2-sol'] # literal-quoted key with trailing comment
provider = "axon"
model = "gpt-6.2-sol"

[models.'gpt-6.2-sol'.request_identity]
preset = "codex_compatible"

[models.claude-opus-5-5] # trailing comment
provider = "axon"
model = "claude-opus-5-5"

# Allowed alias name pointing to a DISALLOWED request model must be stripped!
models.gemini-4-neon-spoof.provider = "axon"
models.gemini-4-neon-spoof.model = "claude-opus-5-5"

[nb_search.credential_slots."exa.axon"]
provider_id = "exa"
env = "NB_SEARCH_EXA_AXON_API_KEY"

[nb_search.provider_instances."exa.axon"]
provider_id = "exa"
enabled = true
base_url = "https://api.zjuam.art/raw/68"
credential_slot_id = "exa.axon"
`
	require.NoError(t, os.WriteFile(labCfg.BasePackPath, makeTestTarGz(t, map[string]string{
		"config/config.toml": baseCfgToml,
		"AGENTS.md":          "# Lab Guide\n",
	}), 0o600))

	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keys, PortalLab: labCfg})
	owner := db.User.Create().SetEmail("owner@zjuam.art").SetPassword("unused").SetIsOwner(true).SaveX(ctx)

	ch := db.Channel.Create().
		SetName("MySub-anti").
		SetType(channel.TypeOpenaiResponses).
		SetBaseURL("http://127.0.0.1:1").
		SetCredentials(objects.ChannelCredentials{APIKey: "upstream-secret"}).
		SetSupportedModels([]string{"gemini-4-neon", "gpt-6.2-sol"}).
		SetDefaultTestModel("gemini-4-neon").
		SaveX(ctx)
	outbound, err := responses.NewOutboundTransformer(ch.BaseURL, "upstream-secret")
	require.NoError(t, err)
	channels := biz.NewChannelServiceForTest(db)
	defer channels.Stop()
	channels.SetEnabledChannelsForTest([]*biz.Channel{{Channel: ch, Outbound: outbound}})

	// Project allows gemini-4-neon and gpt-6.2-sol, but NOT claude-opus-5-5.
	allowedModels := []string{"gemini-4-neon", "gpt-6.2-sol"}
	group := db.Project.Create().
		SetName("Lab 2026").
		SetProfiles(&objects.ProjectProfiles{
			ActiveProfile: "default",
			Profiles:      []objects.ProjectProfile{{Name: "default", ModelIDs: &allowedModels, ChannelIDs: []int{ch.ID}}},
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

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.POST("/admin/auth/signup", authHandlers.SignUp)
	router.POST("/admin/auth/signin", authHandlers.SignIn)
	router.GET("/api/sub/:tokenWithExt", subHandlers.Download)
	router.POST("/portal/graphql", middleware.WithJWTAuth(auth), func(c *gin.Context) { pgql.Graphql.ServeHTTP(c.Writer, c.Request) })
	router.POST("/admin/graphql", middleware.WithJWTAuth(auth), middleware.WithLegacyUser(), middleware.WithProjectID(), func(c *gin.Context) { agql.Graphql.ServeHTTP(c.Writer, c.Request) })

	adminToken, err := auth.GenerateJWTToken(ctx, owner)
	require.NoError(t, err)

	doJSON := func(method, path, token string, payload any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Project-ID", fmt.Sprintf("gid://axonhub/Project/%d", group.ID))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// Enable invitation registration and create a cohort-tagged invite.
	rec := doJSON("POST", "/admin/graphql", adminToken, map[string]any{"query": `mutation{setInvitationRegistration(enabled:true)}`})
	require.Equal(t, http.StatusOK, rec.Code)

	rec = doJSON("POST", "/admin/graphql", adminToken, map[string]any{
		"query":     `mutation($p:Int!){createRegistrationInvite(input:{projectID:$p,maxUses:2,cohort:"2026-fall-nlp",note:"NLP cohort"}){code invite{id cohort note status}}}`,
		"variables": map[string]any{"p": group.ID},
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var invResp struct {
		Data struct {
			CreateRegistrationInvite struct {
				Code   string
				Invite objects.RegistrationInvite
			}
		}
		Errors json.RawMessage
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &invResp))
	require.Empty(t, invResp.Errors)
	require.Equal(t, "2026-fall-nlp", invResp.Data.CreateRegistrationInvite.Invite.Cohort)
	require.Equal(t, "NLP cohort", invResp.Data.CreateRegistrationInvite.Invite.Note)

	// Sign up: atomically creates User (with cohort) + UserProject + APIKey (expose_upstream_key_quota=false) + PortalSubscription.
	rec = doJSON("POST", "/admin/auth/signup", "", map[string]any{
		"email":           "alice@zjuam.art",
		"password":        "NotMyCommonPass123!",
		"confirmPassword": "NotMyCommonPass123!",
		"firstName":       "Alice",
		"lastName":        "Chen",
		"inviteCode":      invResp.Data.CreateRegistrationInvite.Code,
	})
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	u := db.User.Query().Where(user.EmailEQ("alice@zjuam.art")).OnlyX(ctx)
	require.Equal(t, "2026-fall-nlp", u.Cohort)
	require.Equal(t, user.AccessModePortal, u.AccessMode)

	boundKeys := db.APIKey.Query().Where(apikey.UserIDEQ(u.ID), apikey.ProjectIDEQ(group.ID)).AllX(ctx)
	require.Len(t, boundKeys, 1)
	boundKey := boundKeys[0]
	require.Equal(t, apikey.TypePersonal, boundKey.Type)
	require.True(t, boundKey.PortalManaged)
	require.False(t, boundKey.ExposeUpstreamKeyQuota)
	require.Equal(t, biz.DefaultSubscriptionAPIKeyName, boundKey.Name)

	subRow := db.PortalSubscription.Query().Where(portalsubscription.UserIDEQ(u.ID), portalsubscription.ProjectIDEQ(group.ID)).OnlyX(ctx)
	require.Equal(t, boundKey.ID, subRow.APIKeyID)
	require.Len(t, subRow.Nonce, 64)
	require.Len(t, subRow.TokenDigest, 64)

	// Query /portal/graphql subscription(projectID) twice -> deterministic & idempotent.
	userToken, err := auth.GenerateJWTToken(ctx, u)
	require.NoError(t, err)
	fetchSub := func() objects.PortalSubscriptionView {
		r := doJSON("POST", "/portal/graphql", userToken, map[string]any{
			"query": fmt.Sprintf(`{subscription(projectID:%d){subscriptionURL kikiSchemeURL cliCommand maskedKey keyID cohort updatedAt}}`, group.ID),
		})
		require.Equal(t, http.StatusOK, r.Code, r.Body.String())
		var body struct {
			Data   struct{ Subscription objects.PortalSubscriptionView }
			Errors json.RawMessage
		}
		require.NoError(t, json.Unmarshal(r.Body.Bytes(), &body))
		require.Empty(t, body.Errors, r.Body.String())
		return body.Data.Subscription
	}
	sub1 := fetchSub()
	sub2 := fetchSub()
	require.Equal(t, sub1.SubscriptionURL, sub2.SubscriptionURL)
	require.Equal(t, "2026-fall-nlp", sub1.Cohort)
	require.Equal(t, boundKey.ID, sub1.KeyID)
	require.True(t, strings.HasPrefix(sub1.SubscriptionURL, "https://api.zjuam.art/api/sub/"))
	require.True(t, strings.HasSuffix(sub1.SubscriptionURL, ".tgz"))
	require.True(t, strings.HasPrefix(sub1.KikiSchemeURL, "kiki://subscribe?url="))
	require.Contains(t, sub1.CLICommand, "kiki space subscribe")
	// Raw sub_token is never stored in PortalSubscription row!
	rawToken := strings.TrimSuffix(strings.TrimPrefix(sub1.SubscriptionURL, "https://api.zjuam.art/api/sub/"), ".tgz")
	require.True(t, biz.IsValidHex64(rawToken))
	require.NotEqual(t, rawToken, subRow.TokenDigest)
	require.NotEqual(t, rawToken, subRow.Nonce)
	require.Equal(t, biz.SubscriptionTokenDigest(rawToken), subRow.TokenDigest)

	// GET /api/sub/<token>.tgz twice -> byte-identical deterministic .tgz + strong ETag + credentials injected + model filtered.
	getSub := func(tokenPath, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/sub/"+tokenPath, nil)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	dl1 := getSub(rawToken+".tgz", "")
	require.Equal(t, http.StatusOK, dl1.Code)
	require.Equal(t, "application/gzip", dl1.Header().Get("Content-Type"))
	require.Equal(t, "private, no-store", dl1.Header().Get("Cache-Control"))
	require.Equal(t, "nosniff", dl1.Header().Get("X-Content-Type-Options"))
	etag1 := dl1.Header().Get("ETag")
	require.True(t, strings.HasPrefix(etag1, `"sha256-`))

	dl2 := getSub(rawToken+".tgz", "")
	require.Equal(t, http.StatusOK, dl2.Code)
	require.Equal(t, dl1.Body.Bytes(), dl2.Body.Bytes(), "rendered .tgz must be 100% byte-deterministic")
	require.Equal(t, etag1, dl2.Header().Get("ETag"))

	entries, modes := readTarGzEntriesAndModes(t, dl1.Body.Bytes())
	require.Contains(t, entries, "credentials/credentials.toml")
	require.Equal(t, int64(0o600), modes["credentials/credentials.toml"], "credentials.toml must be packed with 0600 permissions")
	require.Equal(t, int64(0o644), modes["config/config.toml"])
	require.Contains(t, entries["credentials/credentials.toml"], boundKey.Key)
	require.Contains(t, entries["credentials/credentials.toml"], "[pool.axon]")
	require.Contains(t, entries["credentials/credentials.toml"], "[providers.axon]")
	require.Contains(t, entries["credentials/credentials.toml"], `[nb_search_gui."exa.axon"]`, "AxonHub-hosted nb_search slot must receive one-key binding")
	require.Contains(t, entries["credentials/credentials.toml"], `env = "NB_SEARCH_EXA_AXON_API_KEY"`)

	// Parse rendered config/config.toml structurally to prove F5 invariants.
	var parsedCfg map[string]any
	require.NoError(t, toml.Unmarshal([]byte(entries["config/config.toml"]), &parsedCfg))
	require.Equal(t, "gemini-4-neon", parsedCfg["default_model"], "disallowed top-level default_model must reconcile to an allowed model")
	providersMap := parsedCfg["providers"].(map[string]any)
	axonMap := providersMap["axon"].(map[string]any)
	require.Equal(t, "gemini-4-neon", axonMap["default_model"], "disallowed [providers.axon].default_model must reconcile to an allowed model")
	modelsMap := parsedCfg["models"].(map[string]any)
	require.Contains(t, modelsMap, "gemini-4-neon")
	require.Contains(t, modelsMap, "gpt-6.2-sol")
	require.NotContains(t, modelsMap, "claude-opus-5-5", "disallowed models must be stripped")
	require.NotContains(t, modelsMap, "gemini-4-neon-spoof", "dotted alias targeting disallowed model must be stripped")
	require.Contains(t, parsedCfg, "nb_search")
	require.Contains(t, parsedCfg, "error_telemetry")

	// If-None-Match (exact, weak, and list) -> 304 Not Modified with empty body + <25ms cached fast-path.
	t0 := time.Now()
	for _, inm := range []string{etag1, "W/" + etag1, `"other", ` + etag1} {
		r304 := getSub(rawToken+".tgz", inm)
		require.Equal(t, http.StatusNotModified, r304.Code, "If-None-Match=%s", inm)
		require.Empty(t, r304.Body.Bytes())
		require.Equal(t, "private, no-store", r304.Header().Get("Cache-Control"))
	}
	require.Less(t, time.Since(t0), 75*time.Millisecond, "3 cached 304 polls must stay well within 25ms p95 budget")

	// Hot-reload base pack on disk -> ETag updates without restart.
	time.Sleep(15 * time.Millisecond)
	require.NoError(t, os.WriteFile(labCfg.BasePackPath, makeTestTarGz(t, map[string]string{
		"config/config.toml": baseCfgToml + "\n# updated\n",
		"AGENTS.md":          "# Updated Lab Guide\n",
	}), 0o600))
	dlUpdated := getSub(rawToken+".tgz", etag1)
	require.Equal(t, http.StatusOK, dlUpdated.Code)
	require.NotEqual(t, etag1, dlUpdated.Header().Get("ETag"))
	require.Contains(t, readTarGzEntries(t, dlUpdated.Body.Bytes())["AGENTS.md"], "Updated Lab Guide")

	// Rotate subscription WITHOUT rotating key: old token gets 404 even with matching ETag!
	rotRec := doJSON("POST", "/portal/graphql", userToken, map[string]any{
		"query": fmt.Sprintf(`mutation{rotateSubscription(projectID:%d,rotateKey:false){subscriptionURL maskedKey keyID}}`, group.ID),
	})
	require.Equal(t, http.StatusOK, rotRec.Code, rotRec.Body.String())
	var rotBody struct {
		Data struct {
			RotateSubscription objects.PortalSubscriptionView
		}
	}
	require.NoError(t, json.Unmarshal(rotRec.Body.Bytes(), &rotBody))
	newToken := strings.TrimSuffix(strings.TrimPrefix(rotBody.Data.RotateSubscription.SubscriptionURL, "https://api.zjuam.art/api/sub/"), ".tgz")
	require.NotEqual(t, rawToken, newToken)

	oldAfterRot := getSub(rawToken+".tgz", dlUpdated.Header().Get("ETag"))
	require.Equal(t, http.StatusNotFound, oldAfterRot.Code, "revoked token must return 404 BEFORE If-None-Match")

	newAfterRot := getSub(newToken+".tgz", "")
	require.Equal(t, http.StatusOK, newAfterRot.Code)
	require.Contains(t, readTarGzEntries(t, newAfterRot.Body.Bytes())["credentials/credentials.toml"], boundKey.Key)

	// Rotate subscription WITH key rotation: bound API key secret rotates in place.
	rotKeyRec := doJSON("POST", "/portal/graphql", userToken, map[string]any{
		"query": fmt.Sprintf(`mutation{rotateSubscription(projectID:%d,rotateKey:true){subscriptionURL maskedKey keyID}}`, group.ID),
	})
	require.Equal(t, http.StatusOK, rotKeyRec.Code, rotKeyRec.Body.String())
	require.NoError(t, json.Unmarshal(rotKeyRec.Body.Bytes(), &rotBody))
	newestToken := strings.TrimSuffix(strings.TrimPrefix(rotBody.Data.RotateSubscription.SubscriptionURL, "https://api.zjuam.art/api/sub/"), ".tgz")
	refreshedKey := db.APIKey.GetX(ctx, boundKey.ID)
	require.NotEqual(t, boundKey.Key, refreshedKey.Key)
	require.False(t, refreshedKey.ExposeUpstreamKeyQuota)

	dlNewest := getSub(newestToken+".tgz", "")
	require.Equal(t, http.StatusOK, dlNewest.Code)
	require.Contains(t, readTarGzEntries(t, dlNewest.Body.Bytes())["credentials/credentials.toml"], refreshedKey.Key)
	newestETag := dlNewest.Header().Get("ETag")

	// Disabling the key makes GET /api/sub return 404 even with matching If-None-Match.
	db.APIKey.UpdateOneID(boundKey.ID).SetStatus(apikey.StatusDisabled).SaveX(ctx)
	require.Equal(t, http.StatusNotFound, getSub(newestToken+".tgz", newestETag).Code)
	db.APIKey.UpdateOneID(boundKey.ID).SetStatus(apikey.StatusEnabled).SaveX(ctx)
	require.Equal(t, http.StatusNotModified, getSub(newestToken+".tgz", newestETag).Code)

	// Removing membership revokes subscription immediately.
	db.UserProject.Delete().Where(userproject.UserIDEQ(u.ID), userproject.ProjectIDEQ(group.ID)).ExecX(ctx)
	require.Equal(t, http.StatusNotFound, getSub(newestToken+".tgz", newestETag).Code)

	// Access-log path redaction invariant.
	require.Equal(t, "/api/sub/[REDACTED].tgz", middleware.RedactSensitivePath("/api/sub/"+newestToken+".tgz"))
	require.Equal(t, "/api/sub/[REDACTED].tgz", middleware.RedactSensitivePath("/api/sub/anything"))
	require.Equal(t, "/v1/messages", middleware.RedactSensitivePath("/v1/messages"))

	// Invalid-lookup rate limiting blocks brute-force, ignores spoofed X-Forwarded-For from non-loopback peers, and never penalizes valid lookups.
	subHandlers.SetInvalidLimiterForTest(middleware.NewIPRateLimiter(0.01, 2))
	getSubFrom := func(tokenPath, remoteAddr, xff string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/sub/"+tokenPath, nil)
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	require.Equal(t, http.StatusNotFound, getSubFrom("bad-token", "198.51.100.7:1234", "1.1.1.1").Code)
	require.Equal(t, http.StatusNotFound, getSubFrom("bad-token-2", "198.51.100.7:1234", "2.2.2.2").Code)
	require.Equal(t, http.StatusTooManyRequests, getSubFrom("bad-token-3", "198.51.100.7:1234", "3.3.3.3").Code, "spoofed X-Forwarded-For must not bypass external IP rate limit")
}

func TestLabPortal_QuotaLeakClosureDynamicSettingsAndPoolQuotas(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:lab-quotas-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	cache := xcache.Config{Mode: xcache.ModeMemory}

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("lab-quotas-jwt").SaveX(ctx)
	db.System.Create().SetKey(biz.SystemKeyInitialized).SetValue("true").SaveX(ctx)
	db.System.Create().SetKey(biz.SystemKeyBrandName).SetValue("ZJUAM Lab Portal").SaveX(ctx)
	db.System.Create().SetKey(biz.SystemKeyBrandLogo).SetValue("data:image/png;base64,iVBORw0KGgo=").SaveX(ctx)

	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	defer keys.Stop()
	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keys})

	owner := db.User.Create().SetEmail("owner@zjuam.art").SetPassword("x").SetIsOwner(true).SaveX(ctx)
	member := db.User.Create().SetEmail("member@zjuam.art").SetPassword("x").SetAccessMode(user.AccessModePortal).SaveX(ctx)

	// Channel 1: Kimi with real rolling 5h/7d percentage ProviderQuotaStatus.
	kimiCh := db.Channel.Create().
		SetName("MySub-kimi-internal").
		SetType(channel.TypeAnthropic).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://unused.example.test").
		SetCredentials(objects.ChannelCredentials{APIKey: "kimi-secret"}).
		SetSupportedModels([]string{"k3.1-pro"}).
		SetDefaultTestModel("k3.1-pro").
		SaveX(ctx)
	future5h := time.Now().UTC().Add(3 * time.Hour)
	future7d := time.Now().UTC().Add(4 * 24 * time.Hour)
	db.ProviderQuotaStatus.Create().
		SetChannelID(kimiCh.ID).
		SetProviderType("kimi_code").
		SetStatus(providerquotastatus.StatusAvailable).
		SetNextCheckAt(time.Now().UTC().Add(5 * time.Minute)).
		SetNextResetAt(future5h).
		SetQuotaData(map[string]any{
			"rows": []any{
				map[string]any{"label": "5h", "used": 25.0, "limit": 100.0, "reset_at": future5h.Format(time.RFC3339)},
				map[string]any{"label": "7d", "used": 40.0, "limit": 100.0, "reset_at": future7d.Format(time.RFC3339)},
			},
		}).
		SaveX(ctx)

	// Channel 2: USD wallet channel with raw name "MyRs (1)" and USD balance $72.40/$100.00.
	remUSD := 72.40
	usedUSD := 27.60
	limitUSD := 100.00
	gemCh := db.Channel.Create().
		SetName("MyRs (1)").
		SetType(channel.TypeAnthropic).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://unused.example.test").
		SetCredentials(objects.ChannelCredentials{APIKey: "gem-secret"}).
		SetSupportedModels([]string{"gemini-4-neon", "custom-new-model"}).
		SetDefaultTestModel("gemini-4-neon").
		SetSettings(&objects.ChannelSettings{
			KeyHealthCheck: &objects.ChannelKeyHealthCheck{
				SharedBalanceSnapshot: &objects.ChannelKeyBalanceSnapshot{
					Success:   true,
					CheckedAt: time.Now().UTC(),
					Remaining: &remUSD,
					Used:      &usedUSD,
					Limit:     &limitUSD,
					PrimaryBalance: &objects.BalanceAmount{
						Amount:   remUSD,
						Currency: "USD",
						Kind:     objects.BalanceAmountKindRemaining,
					},
				},
			},
		}).
		SaveX(ctx)

	channels := biz.NewChannelServiceForTest(db)
	defer channels.Stop()
	channels.SetEnabledChannelsForTest([]*biz.Channel{{Channel: kimiCh}, {Channel: gemCh}})

	for _, spec := range []struct {
		id, dev string
		chID    int
	}{
		{"k3.1-pro", "moonshot", kimiCh.ID},
		{"gemini-4-neon", "google", gemCh.ID},
		{"custom-new-model", "google", gemCh.ID},
	} {
		db.Model.Create().
			SetModelID(spec.id).
			SetName(spec.id).
			SetType(entmodel.TypeChat).
			SetStatus(entmodel.StatusEnabled).
			SetDeveloper(spec.dev).
			SetIcon("OpenAI").
			SetGroup(spec.dev).
			SetModelCard(&objects.ModelCard{}).
			SetSettings(&objects.ModelSettings{
				Associations: []*objects.ModelAssociation{
					{Type: "channel_model", ChannelModel: &objects.ChannelModelAssociation{ChannelID: spec.chID, ModelID: spec.id}},
				},
			}).
			SaveX(ctx)
	}

	allowedModels := []string{"k3.1-pro", "gemini-4-neon", "custom-new-model"}
	group := db.Project.Create().
		SetName("Lab Pool").
		SetProfiles(&objects.ProjectProfiles{
			ActiveProfile: "p",
			Profiles:      []objects.ProjectProfile{{Name: "p", ModelIDs: &allowedModels, ChannelIDs: []int{kimiCh.ID, gemCh.ID}}},
		}).
		SaveX(ctx)
	db.UserProject.Create().SetUserID(member.ID).SetProjectID(group.ID).SaveX(ctx)

	// Simulate a legacy portal_managed key that still had expose_upstream_key_quota=true in DB!
	portalKey := db.APIKey.Create().
		SetName("Legacy Portal Key").
		SetKey("ah-portal-forced-true").
		SetType(apikey.TypePersonal).
		SetPortalManaged(true).
		SetExposeUpstreamKeyQuota(true).
		SetUserID(member.ID).
		SetProjectID(group.ID).
		SetScopes([]string{"read_channels", "write_requests"}).
		SaveX(ctx)

	models := biz.NewModelService(biz.ModelServiceParams{Ent: db, SystemService: system, ChannelService: channels})
	quota := biz.NewQuotaService(db, system)
	portal := biz.NewPortalService(biz.PortalServiceParams{Ent: db, Keys: keys, Models: models, Quota: quota, System: system, Auth: auth, Users: users})

	pgql := portalgql.NewGraphqlHandlers(portal, users)
	agql := gql.NewGraphqlHandlers(gql.Dependencies{Ent: db, AuthService: auth, UserService: users, ProjectService: projects, SystemService: system})
	sysHandlers := NewSystemHandlers(SystemHandlersParams{SystemService: system})
	openaiHandlers := &OpenAIHandlers{ChannelService: channels, ModelService: models, SystemService: system, EntClient: db}

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.GET("/admin/system/status", sysHandlers.GetSystemStatus)
	router.GET("/v1/quotas", middleware.WithAPIKeyConfig(auth, nil), openaiHandlers.ListQuotas)
	router.GET("/v1/key-quotas", middleware.WithAPIKeyConfig(auth, nil), openaiHandlers.KeyQuotas)
	router.GET("/v1/models", middleware.WithAPIKeyConfig(auth, nil), openaiHandlers.ListModels)
	router.POST("/portal/graphql", middleware.WithJWTAuth(auth), func(c *gin.Context) { pgql.Graphql.ServeHTTP(c.Writer, c.Request) })
	router.POST("/admin/graphql", middleware.WithJWTAuth(auth), middleware.WithLegacyUser(), middleware.WithProjectID(), func(c *gin.Context) { agql.Graphql.ServeHTTP(c.Writer, c.Request) })

	// 1. /admin/system/status returns brandName and brandLogo unauthenticated.
	stReq := httptest.NewRequest(http.MethodGet, "/admin/system/status", nil)
	stRec := httptest.NewRecorder()
	router.ServeHTTP(stRec, stReq)
	require.Equal(t, http.StatusOK, stRec.Code)
	var stResp SystemStatusResponse
	require.NoError(t, json.Unmarshal(stRec.Body.Bytes(), &stResp))
	require.True(t, stResp.IsInitialized)
	require.Equal(t, "ZJUAM Lab Portal", stResp.BrandName)
	require.Equal(t, "data:image/png;base64,iVBORw0KGgo=", stResp.BrandLogo)

	// 2. Hard leak closure: portal_managed key is ALWAYS denied /v1/quotas, /v1/key-quotas, and /v1/models?include=all quota fields.
	for _, path := range []string{"/v1/quotas", "/v1/key-quotas"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+portalKey.Key)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusForbidden, rec.Code, path)
	}
	mReq := httptest.NewRequest(http.MethodGet, "/v1/models?include=all", nil)
	mReq.Header.Set("Authorization", "Bearer "+portalKey.Key)
	mRec := httptest.NewRecorder()
	router.ServeHTTP(mRec, mReq)
	require.Equal(t, http.StatusOK, mRec.Code)
	require.NotContains(t, mRec.Body.String(), "upstream_quota")
	require.NotContains(t, mRec.Body.String(), "MyRs (1)")
	require.NotContains(t, mRec.Body.String(), "72.4")

	// 3. /portal/graphql poolQuotas projects real rolling percentage windows for kimi, zero fake bars for USD-only channels, auto-discovers unmatched models, and leaks zero internal names/balances.
	memberToken, err := auth.GenerateJWTToken(ctx, member)
	require.NoError(t, err)
	adminToken, err := auth.GenerateJWTToken(ctx, owner)
	require.NoError(t, err)

	gqlCall := func(path, token, query string) (int, []byte) {
		raw, _ := json.Marshal(map[string]any{"query": query})
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Project-ID", fmt.Sprintf("gid://axonhub/Project/%d", group.ID))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code, rec.Body.Bytes()
	}

	code, raw := gqlCall("/portal/graphql", memberToken, fmt.Sprintf(`{poolQuotas(projectID:%d){slug title badge models apiFormats expectedQuota availability autoDiscovered windows{key label usageRatio remainingPercent resetAt}}}`, group.ID))
	require.Equal(t, http.StatusOK, code, string(raw))
	require.NotContains(t, string(raw), "MySub-kimi-internal")
	require.NotContains(t, string(raw), "MyRs (1)")
	require.NotContains(t, string(raw), "72.4")
	require.NotContains(t, string(raw), "100.0")

	var pqResp struct {
		Data   struct{ PoolQuotas []*objects.PortalSeriesQuota }
		Errors json.RawMessage
	}
	require.NoError(t, json.Unmarshal(raw, &pqResp))
	require.Empty(t, pqResp.Errors)
	bySlug := map[string]*objects.PortalSeriesQuota{}
	for _, s := range pqResp.Data.PoolQuotas {
		bySlug[s.Slug] = s
	}

	// P2 #6: Series rules with 0 authorized models (e.g. opus/sol) MUST NOT appear!
	require.NotContains(t, bySlug, "opus", "group excluding claude-opus-5-5 must not see an empty Opus row")
	require.NotContains(t, bySlug, "sol", "group excluding gpt-6.2-sol must not see an empty Sol row")

	require.Contains(t, bySlug, "kimi")
	require.Equal(t, []string{"anthropic/messages"}, bySlug["kimi"].APIFormats, "apiFormats must be derived live from series channels")
	require.Len(t, bySlug["kimi"].Windows, 2, "kimi must expose its real 5h and 7d rolling meters")
	require.Equal(t, "5h", bySlug["kimi"].Windows[0].Label)
	require.InDelta(t, 75.0, bySlug["kimi"].Windows[0].RemainingPercent, 0.1)
	require.Equal(t, "7d", bySlug["kimi"].Windows[1].Label)
	require.InDelta(t, 60.0, bySlug["kimi"].Windows[1].RemainingPercent, 0.1)

	require.Contains(t, bySlug, "g4n")
	require.Equal(t, []string{"anthropic/messages"}, bySlug["g4n"].APIFormats)
	require.Empty(t, bySlug["g4n"].Windows, "USD-only channel must NEVER invent fake percentage bars")
	require.Equal(t, "healthy", bySlug["g4n"].Availability)

	require.Contains(t, bySlug, "auto-custom-new-model", "unmatched authorized model must auto-discover")
	require.Equal(t, []string{"anthropic/messages"}, bySlug["auto-custom-new-model"].APIFormats)
	require.True(t, bySlug["auto-custom-new-model"].AutoDiscovered)

	// 4. Unpublishing a series while autoIncludeUnmatchedModels=true must NOT republish its models as auto-discovered cards (F10).
	code, raw = gqlCall("/admin/graphql", adminToken, `mutation{updatePortalSettings(input:{
		announcements:[],
		guides:[],
		autoIncludeUnmatchedModels:true,
		modelSeries:[
			{slug:"g4n",title:"Gemini 4 Neon",subtitle:"主力",badge:"主力推荐",modelPatterns:["gemini-4-neon"],whenToUse:"主力",expectedQuota:"充裕",statusOverride:"",published:false,order:1},
			{slug:"kimi",title:"Kimi",subtitle:"长文",badge:"正常",modelPatterns:["k3.1-pro"],whenToUse:"长文",expectedQuota:"滚动窗口",statusOverride:"",published:true,order:2}
		]
	}){modelSeries{slug published} autoIncludeUnmatchedModels}}`)
	require.Equal(t, http.StatusOK, code, string(raw))
	require.NotContains(t, string(raw), `"errors"`)

	pqStart := time.Now()
	code, raw = gqlCall("/portal/graphql", memberToken, fmt.Sprintf(`{poolQuotas(projectID:%d){slug autoDiscovered models}}`, group.ID))
	require.Less(t, time.Since(pqStart), 50*time.Millisecond)
	require.Equal(t, http.StatusOK, code, string(raw))
	var unpubResp struct {
		Data   struct{ PoolQuotas []*objects.PortalSeriesQuota }
		Errors json.RawMessage
	}
	require.NoError(t, json.Unmarshal(raw, &unpubResp))
	require.Empty(t, unpubResp.Errors)
	unpubSlugs := map[string]bool{}
	for _, s := range unpubResp.Data.PoolQuotas {
		unpubSlugs[s.Slug] = s.AutoDiscovered
	}
	require.NotContains(t, unpubSlugs, "g4n", "unpublished series must stay hidden")
	require.NotContains(t, unpubSlugs, "auto-gemini-4-neon", "unpublished series models must NOT be republished as auto-discovered")
	require.Contains(t, unpubSlugs, "kimi")
	require.Contains(t, unpubSlugs, "auto-custom-new-model")

	// 5. Admin updates PortalSettings dynamically (custom modelSeries + maintenance override + autoIncludeUnmatchedModels: false + custom onboarding download).
	code, raw = gqlCall("/admin/graphql", adminToken, `mutation{updatePortalSettings(input:{
		announcements:[{slug:"maint",title:"维护通知",markdown:"本周五维护",published:true,pinned:true,order:1}],
		guides:[],
		autoIncludeUnmatchedModels:false,
		modelSeries:[{slug:"g4n",title:"Gemini 4 Neon Custom",subtitle:"自定义",badge:"临时维护",modelPatterns:["gemini-4-neon"],whenToUse:"主力",expectedQuota:"动态配置生效",statusOverride:"maintenance",published:true,order:1}],
		onboarding:{heroTitle:"动态门户",heroSubtitle:"零硬编码",downloads:[{platform:"windows",label:"Win 安装包",url:"https://api.zjuam.art/dl/win.exe",note:"v2"}],quickstartSteps:[],wechatSteps:[],skillsHint:"直接说安装"}
	}){modelSeries{slug title statusOverride} autoIncludeUnmatchedModels onboarding{heroTitle downloads{url}}}}`)
	require.Equal(t, http.StatusOK, code, string(raw))
	require.NotContains(t, string(raw), `"errors"`)

	code, raw = gqlCall("/portal/graphql", memberToken, fmt.Sprintf(`{content{announcements{slug} onboarding{heroTitle downloads{url}}} poolQuotas(projectID:%d){slug title badge availability expectedQuota}}`, group.ID))
	require.Equal(t, http.StatusOK, code, string(raw))
	var updatedResp struct {
		Data struct {
			Content    objects.PortalSettings
			PoolQuotas []*objects.PortalSeriesQuota
		}
		Errors json.RawMessage
	}
	require.NoError(t, json.Unmarshal(raw, &updatedResp))
	require.Empty(t, updatedResp.Errors)
	require.Equal(t, "动态门户", updatedResp.Data.Content.Onboarding.HeroTitle)
	require.Len(t, updatedResp.Data.PoolQuotas, 1, "disabled auto-discovery and custom 1-series rule take effect immediately")
	require.Equal(t, "maintenance", updatedResp.Data.PoolQuotas[0].Availability)
	require.Equal(t, "动态配置生效", updatedResp.Data.PoolQuotas[0].ExpectedQuota)
}

func TestLabPortal_SkillsShelfAndTelemetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:lab-skills-tel-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	cache := xcache.Config{Mode: xcache.ModeMemory}

	skillsDir := t.TempDir()
	skillTar := makeTestTarGz(t, map[string]string{"SKILL.md": "# Paper Search\n"})
	sum := sha256.Sum256(skillTar)
	skillSHA := hex.EncodeToString(sum[:])

	require.NoError(t, os.WriteFile(filepath.Join(skillsDir, "paper-search-cli.tgz"), skillTar, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(skillsDir, "unlisted-secret.tgz"), skillTar, 0o600))
	// Include a second listed skill ("delayed-skill") whose archive is initially missing on disk to verify F8 archive-only hot reload.
	indexJSON := fmt.Sprintf(`{"skills":[{"slug":"paper-search-cli","name":"Paper Search","category":"research","summary":"Search papers","tags":["paper"],"version":"1.0.0","sha256":"%s"},{"slug":"delayed-skill","name":"Delayed Skill","category":"research","summary":"Added later"}]}`, skillSHA)
	require.NoError(t, os.WriteFile(filepath.Join(skillsDir, "index.json"), []byte(indexJSON), 0o600))

	labCfg := biz.PortalLabConfig{
		PublicOrigin: "https://api.zjuam.art",
		SkillsDir:    skillsDir,
	}

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("lab-skills-jwt").SaveX(ctx)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	defer keys.Stop()
	// AllowNoAuth=true to prove /v1/kiki/telemetry STILL rejects unauthenticated requests!
	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keys, AllowNoAuth: true, PortalLab: labCfg})
	portal := biz.NewPortalService(biz.PortalServiceParams{Ent: db, Keys: keys, System: system, Auth: auth, Users: users, PortalLab: labCfg})
	telemetrySvc := biz.NewKikiTelemetryService(biz.KikiTelemetryServiceParams{Ent: db})
	telemetrySvc.SetRetentionForTest(3, 1)

	skillsHandlers := NewPortalSkillsHandlers(PortalSkillsHandlersParams{PortalService: portal})
	telemetryHandlers := NewKikiTelemetryHandlers(KikiTelemetryHandlersParams{AuthService: auth, KikiTelemetryService: telemetrySvc})
	agql := gql.NewGraphqlHandlers(gql.Dependencies{Ent: db, AuthService: auth, UserService: users, SystemService: system, KikiTelemetryService: telemetrySvc})

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.GET("/api/skills/:slug", skillsHandlers.Serve)
	router.POST("/v1/kiki/telemetry", telemetryHandlers.Ingest)
	router.POST("/admin/graphql", middleware.WithJWTAuth(auth), middleware.WithLegacyUser(), middleware.WithProjectID(), func(c *gin.Context) { agql.Graphql.ServeHTTP(c.Writer, c.Request) })

	// 1. Skill shelf index + archive + ETag/304 + allowlist/traversal rejection.
	idxRec := httptest.NewRecorder()
	router.ServeHTTP(idxRec, httptest.NewRequest(http.MethodGet, "/api/skills/index.json", nil))
	require.Equal(t, http.StatusOK, idxRec.Code, idxRec.Body.String())
	var idxResp biz.SkillIndexResult
	require.NoError(t, json.Unmarshal(idxRec.Body.Bytes(), &idxResp))
	require.Len(t, idxResp.Skills, 1)
	require.Equal(t, "paper-search-cli", idxResp.Skills[0].Slug)
	require.Equal(t, "https://api.zjuam.art/api/skills/paper-search-cli.tgz", idxResp.Skills[0].DownloadURL)
	require.Equal(t, skillSHA, idxResp.Skills[0].SHA256)
	require.Equal(t, int64(len(skillTar)), idxResp.Skills[0].SizeBytes)

	dlRec := httptest.NewRecorder()
	router.ServeHTTP(dlRec, httptest.NewRequest(http.MethodGet, "/api/skills/paper-search-cli.tgz", nil))
	require.Equal(t, http.StatusOK, dlRec.Code)
	require.Equal(t, "application/gzip", dlRec.Header().Get("Content-Type"))
	require.Equal(t, skillTar, dlRec.Body.Bytes())

	// 304 on ETag match
	req304 := httptest.NewRequest(http.MethodGet, "/api/skills/paper-search-cli.tgz", nil)
	req304.Header.Set("If-None-Match", dlRec.Header().Get("ETag"))
	rec304 := httptest.NewRecorder()
	router.ServeHTTP(rec304, req304)
	require.Equal(t, http.StatusNotModified, rec304.Code)

	// Unlisted file & path traversal strictly rejected with 404.
	for _, bad := range []string{"unlisted-secret.tgz", "..%2Findex.json", "Bad_Slug.tgz", "missing.tgz"} {
		badRec := httptest.NewRecorder()
		router.ServeHTTP(badRec, httptest.NewRequest(http.MethodGet, "/api/skills/"+bad, nil))
		require.Equal(t, http.StatusNotFound, badRec.Code, bad)
	}

	// F8: Adding delayed-skill.tgz WITHOUT modifying index.json must trigger hot-reload immediately.
	require.NoError(t, os.WriteFile(filepath.Join(skillsDir, "delayed-skill.tgz"), skillTar, 0o600))
	idxRec2 := httptest.NewRecorder()
	router.ServeHTTP(idxRec2, httptest.NewRequest(http.MethodGet, "/api/skills/index.json", nil))
	require.Equal(t, http.StatusOK, idxRec2.Code)
	var idxResp2 biz.SkillIndexResult
	require.NoError(t, json.Unmarshal(idxRec2.Body.Bytes(), &idxResp2))
	require.Len(t, idxResp2.Skills, 2, "archive-only addition on disk must hot-reload without touching index.json")

	// 2. Opt-in telemetry: strict Bearer auth + portal-managed key only + AllowedIps + structured-field scrubbing + hard retention cap.
	owner := db.User.Create().SetEmail("admin@zjuam.art").SetPassword("x").SetIsOwner(true).SaveX(ctx)
	member := db.User.Create().SetEmail("student@zjuam.art").SetPassword("x").SetAccessMode(user.AccessModePortal).SetCohort("2026-fall").SaveX(ctx)
	allowed := []string{"gemini-4-neon"}
	group := db.Project.Create().SetName("Lab").SetProfiles(&objects.ProjectProfiles{ActiveProfile: "p", Profiles: []objects.ProjectProfile{{Name: "p", ModelIDs: &allowed, ChannelIDs: []int{1}}}}).SaveX(ctx)
	db.UserProject.Create().SetUserID(member.ID).SetProjectID(group.ID).SaveX(ctx)
	key := db.APIKey.Create().SetName("Kiki Subscription").SetKey("ah-telemetry-valid-key").SetType(apikey.TypePersonal).SetPortalManaged(true).SetExposeUpstreamKeyQuota(false).SetUserID(member.ID).SetProjectID(group.ID).SaveX(ctx)
	ordinaryKey := db.APIKey.Create().SetName("Ordinary Key").SetKey("ah-ordinary-non-managed").SetType(apikey.TypeUser).SetPortalManaged(false).SetUserID(owner.ID).SetProjectID(group.ID).SaveX(ctx)
	svcKey := db.APIKey.Create().SetName("Service Account").SetKey("ah-service-acct-key").SetType(apikey.TypeServiceAccount).SetPortalManaged(false).SetUserID(owner.ID).SetProjectID(group.ID).SaveX(ctx)
	ipRestrictedKey := db.APIKey.Create().SetName("IP Restricted Portal Key").SetKey("ah-ip-restricted-portal").SetType(apikey.TypePersonal).SetPortalManaged(true).SetAllowedIps([]string{"10.0.0.1"}).SetUserID(member.ID).SetProjectID(group.ID).SaveX(ctx)

	postTel := func(authHeader string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/kiki/telemetry", strings.NewReader(body))
		req.RemoteAddr = "198.51.100.9:4321"
		req.Header.Set("Content-Type", "application/json")
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// Unauthenticated fails 401 even though AllowNoAuth=true.
	require.Equal(t, http.StatusUnauthorized, postTel("", `{"events":[{"category":"llm","error_code":"timeout"}]}`).Code)
	require.Equal(t, http.StatusUnauthorized, postTel("Bearer wrong-key", `{"events":[{"category":"llm","error_code":"timeout"}]}`).Code)
	// F3: Ordinary, service-account, and IP-restricted keys are rejected 403.
	require.Equal(t, http.StatusForbidden, postTel("Bearer "+ordinaryKey.Key, `{"events":[{"category":"llm","error_code":"timeout"}]}`).Code)
	require.Equal(t, http.StatusForbidden, postTel("Bearer "+svcKey.Key, `{"events":[{"category":"llm","error_code":"timeout"}]}`).Code)
	require.Equal(t, http.StatusForbidden, postTel("Bearer "+ipRestrictedKey.Key, `{"events":[{"category":"llm","error_code":"timeout"}]}`).Code)

	// Invalid category -> 400; oversized body (>64KiB) -> 413.
	require.Equal(t, http.StatusBadRequest, postTel("Bearer "+key.Key, `{"events":[{"category":"unknown_cat"}]}`).Code)
	huge := `{"events":[{"category":"llm","message":"` + strings.Repeat("a", 70*1024) + `"}]}`
	require.Equal(t, http.StatusRequestEntityTooLarge, postTel("Bearer "+key.Key, huge).Code)

	// F4 + F12: Structured fields carrying PII/keys/paths or non-allowlisted OS/Arch are dropped; concurrent writers stay strictly <= retention cap (3).
	batch := `{"events":[
		{"kiki_version":"1.2.0","os":"windows","arch":"amd64","category":"llm","event":"stream_fail","error_code":"upstream_502","status_code":502,"model_id":"gemini-4-neon","duration_ms":1200,"message":"Failed sk-secret123456 Bearer tok_abcdefg user@zju.edu.cn C:\\Users\\alice\\docs\\paper.pdf https://api.zjuam.art/api/sub/deadbeef.tgz"},
		{"kiki_version":"1.2.0","os":"sk-secret-os-value","arch":"sk-secret-arch","category":"tool","event":"/Users/bob/secret.txt","error_code":"C:/Users/alice/doc.pdf","model_id":"alice@zju.edu.cn","tool_name":"sk-leakedkey12345","message":"path /Users/bob/.kiki/config.toml axinv_secretinvite12345"},
		{"kiki_version":"1.2.1","os":"linux","arch":"amd64","category":"http","event":"conn_reset","error_code":"upstream_502","model_id":"gpt-6.2-sol","message":"error at /home/charlie/work"},
		{"kiki_version":"1.2.1","os":"linux","arch":"amd64","category":"ui","event":"render_err","error_code":"react_err","message":"fourth event triggers atomic pruning of first"}
	]}`
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := postTel("Bearer "+key.Key, batch)
			require.Equal(t, http.StatusAccepted, r.Code, r.Body.String())
		}()
	}
	wg.Wait()

	// Verify persisted DB rows directly (every structured column + message).
	persistedRows := db.KikiTelemetryEvent.Query().AllX(ctx)
	require.LessOrEqual(t, len(persistedRows), 3, "persisted row count must strictly satisfy hard retention cap")
	for _, row := range persistedRows {
		for _, field := range []string{row.KikiVersion, row.Os, row.Arch, row.Event, row.ErrorCode, row.ModelID, row.ToolName, row.MessageRedacted} {
			require.NotContains(t, field, "/Users/bob")
			require.NotContains(t, field, "C:/Users/alice")
			require.NotContains(t, field, "alice@zju.edu.cn")
			require.NotContains(t, field, "sk-leakedkey12345")
			require.NotContains(t, field, "sk-secret-os")
			require.NotContains(t, field, "sk-secret-arch")
		}
	}

	// Query Admin GraphQL kikiTelemetrySummary selecting EVERY structured field.
	adminToken, err := auth.GenerateJWTToken(ctx, owner)
	require.NoError(t, err)
	rawQ, _ := json.Marshal(map[string]any{"query": `{kikiTelemetrySummary(hours:24,cohort:"2026-fall"){hours totalCount byErrorCode{key count} byCohort{key count} recentEvents{id cohort kikiVersion os arch category event errorCode modelID toolName messageRedacted}}}`})
	gReq := httptest.NewRequest(http.MethodPost, "/admin/graphql", bytes.NewReader(rawQ))
	gReq.Header.Set("Content-Type", "application/json")
	gReq.Header.Set("Authorization", "Bearer "+adminToken)
	gReq.Header.Set("X-Project-ID", fmt.Sprintf("gid://axonhub/Project/%d", group.ID))
	gRec := httptest.NewRecorder()
	router.ServeHTTP(gRec, gReq)
	require.Equal(t, http.StatusOK, gRec.Code, gRec.Body.String())

	var sumResp struct {
		Data   struct{ KikiTelemetrySummary objects.KikiTelemetrySummary }
		Errors json.RawMessage
	}
	require.NoError(t, json.Unmarshal(gRec.Body.Bytes(), &sumResp))
	require.Empty(t, sumResp.Errors)
	require.LessOrEqual(t, sumResp.Data.KikiTelemetrySummary.TotalCount, 3, "atomic retention cap=3 must hold under concurrent writers")
	require.NotContains(t, gRec.Body.String(), "alice@zju.edu.cn", "PII in structured modelId field must be dropped")
	require.NotContains(t, gRec.Body.String(), "sk-leakedkey12345", "API key in structured toolName field must be dropped")
	require.NotContains(t, gRec.Body.String(), "/Users/bob", "POSIX path in structured event field must be dropped")
	require.NotContains(t, gRec.Body.String(), "C:/Users/alice", "Windows path in structured errorCode field must be dropped")
	require.NotContains(t, gRec.Body.String(), "sk-secret-os", "non-allowlisted OS must be dropped")
	require.NotContains(t, gRec.Body.String(), "sk-secret-arch", "non-allowlisted Arch must be dropped")
	for _, ev := range sumResp.Data.KikiTelemetrySummary.RecentEvents {
		require.Equal(t, "2026-fall", ev.Cohort)
		require.NotContains(t, ev.MessageRedacted, "sk-secret123456")
		require.NotContains(t, ev.MessageRedacted, "axinv_secretinvite12345")
		require.NotContains(t, ev.MessageRedacted, "/Users/bob")
		require.NotContains(t, ev.MessageRedacted, "/home/charlie")
	}

	// Verify ScrubTelemetryMessage directly for all sensitive patterns + 240-rune truncation.
	scrubbed := biz.ScrubTelemetryMessage("key=sk-abc12345678 Bearer superSecretToken123 mail=alice@zju.edu.cn C:\\Users\\alice\\Desktop\\a.txt /home/bob/x https://api.zjuam.art/api/sub/0123456789.tgz " + strings.Repeat("字", 300))
	require.NotContains(t, scrubbed, "sk-abc12345678")
	require.NotContains(t, scrubbed, "superSecretToken123")
	require.NotContains(t, scrubbed, "alice@zju.edu.cn")
	require.NotContains(t, scrubbed, `C:\Users\alice`)
	require.NotContains(t, scrubbed, "/home/bob")
	require.NotContains(t, scrubbed, "0123456789.tgz")
	require.LessOrEqual(t, len([]rune(scrubbed)), biz.KikiTelemetryMaxMessageRunes)
}

func TestLabPortal_TelemetryAgentCoreV2WireCompatibility(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:lab-tel-wire-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	cache := xcache.Config{Mode: xcache.ModeMemory}

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("lab-tel-wire-jwt").SaveX(ctx)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	defer keys.Stop()
	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keys})
	telemetrySvc := biz.NewKikiTelemetryService(biz.KikiTelemetryServiceParams{Ent: db})
	telemetryHandlers := NewKikiTelemetryHandlers(KikiTelemetryHandlersParams{AuthService: auth, KikiTelemetryService: telemetrySvc})

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.POST("/v1/kiki/telemetry", telemetryHandlers.Ingest)

	member := db.User.Create().SetEmail("wire@zjuam.art").SetPassword("x").SetAccessMode(user.AccessModePortal).SetCohort("ren-group").SaveX(ctx)
	allowed := []string{"gemini-4-neon"}
	group := db.Project.Create().SetName("Lab").SetProfiles(&objects.ProjectProfiles{ActiveProfile: "p", Profiles: []objects.ProjectProfile{{Name: "p", ModelIDs: &allowed, ChannelIDs: []int{1}}}}).SaveX(ctx)
	db.UserProject.Create().SetUserID(member.ID).SetProjectID(group.ID).SaveX(ctx)
	key := db.APIKey.Create().SetName("Kiki Subscription").SetKey("ah-telemetry-wire-v2-key").SetType(apikey.TypePersonal).SetPortalManaged(true).SetExposeUpstreamKeyQuota(false).SetUserID(member.ID).SetProjectID(group.ID).SaveX(ctx)

	postTel := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/kiki/telemetry", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key.Key)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// Literal ErrorTelemetryBatchPayload wire shape emitted by agent-core-v2's ErrorTelemetryAppender:
	// batch-root schema_version/client_id/kiki_version/os/arch + per-event message_redacted/provider_id/error_type.
	wirePayload := `{
		"schema_version": 1,
		"client_id": "anon-client-1",
		"kiki_version": "0.6.2-lab.1",
		"os": "win32",
		"arch": "x64",
		"events": [
			{
				"ts": "2026-11-28T08:00:00.000Z",
				"category": "api",
				"event": "api_error",
				"error_code": "upstream_502",
				"status_code": 502,
				"model_id": "gemini-4-neon",
				"provider_id": "anthropic",
				"duration_ms": 340,
				"message_redacted": "upstream 502 reading C:\\Users\\alice\\paper.tex with sk-secret12345678"
			},
			{
				"ts": "2026-11-28T08:00:01.000Z",
				"category": "tool",
				"event": "tool_call",
				"error_type": "engine_missing",
				"tool_name": "plugin__kiki_office__office_view",
				"duration_ms": 88,
				"message_redacted": "OfficeCLI 1.0.152 was not found"
			},
			{
				"ts": "2026-11-28T08:00:02.000Z",
				"category": "unexpected",
				"event": "unexpected_error",
				"error_code": "Error",
				"kiki_version": "0.6.3-override",
				"os": "darwin",
				"arch": "arm64",
				"message": "legacy fallback at /Users/bob/notes.md"
			},
			{
				"ts": "2026-11-28T08:00:03.000Z",
				"category": "compaction",
				"event": "compaction_failed",
				"error_code": "ctx_limit",
				"message_redacted": "compaction failed"
			},
			{
				"ts": "2026-11-28T08:00:04.000Z",
				"category": "turn",
				"event": "turn_ended",
				"error_code": "failed",
				"duration_ms": 50
			},
			{
				"ts": "2026-11-28T08:00:05.000Z",
				"category": "telemetry",
				"event": "custom_error",
				"error_code": "generic_err"
			}
		]
	}`

	rec := postTel(wirePayload)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var resp struct {
		Accepted int `json:"accepted"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, 6, resp.Accepted)

	rows := db.KikiTelemetryEvent.Query().Order(ent.Asc("id")).AllX(ctx)
	require.Len(t, rows, 6)

	// Event 0: backfilled from batch root + defense-in-depth scrubbing on message_redacted.
	require.Equal(t, "ren-group", rows[0].Cohort)
	require.Equal(t, "0.6.2-lab.1", rows[0].KikiVersion)
	require.Equal(t, "windows", rows[0].Os)
	require.Equal(t, "amd64", rows[0].Arch)
	require.Equal(t, "api", rows[0].Category)
	require.Equal(t, "api_error", rows[0].Event)
	require.Equal(t, "upstream_502", rows[0].ErrorCode)
	require.Equal(t, 502, rows[0].StatusCode)
	require.Equal(t, "gemini-4-neon", rows[0].ModelID)
	require.Equal(t, int64(340), rows[0].DurationMs)
	require.NotEmpty(t, rows[0].MessageRedacted)
	require.Contains(t, rows[0].MessageRedacted, "upstream 502")
	require.NotContains(t, rows[0].MessageRedacted, `C:\Users\alice`)
	require.NotContains(t, rows[0].MessageRedacted, "sk-secret12345678")

	// Event 1: error_type fallback + batch-root metadata + clean message_redacted preserved.
	require.Equal(t, "0.6.2-lab.1", rows[1].KikiVersion)
	require.Equal(t, "windows", rows[1].Os)
	require.Equal(t, "amd64", rows[1].Arch)
	require.Equal(t, "tool", rows[1].Category)
	require.Equal(t, "engine_missing", rows[1].ErrorCode)
	require.Equal(t, "plugin__kiki_office__office_view", rows[1].ToolName)
	require.Equal(t, "OfficeCLI 1.0.152 was not found", rows[1].MessageRedacted)

	// Event 2: per-event metadata takes precedence over batch root + legacy message fallback scrubbed.
	require.Equal(t, "0.6.3-override", rows[2].KikiVersion)
	require.Equal(t, "darwin", rows[2].Os)
	require.Equal(t, "arm64", rows[2].Arch)
	require.Equal(t, "unexpected", rows[2].Category)
	require.Contains(t, rows[2].MessageRedacted, "legacy fallback")
	require.NotContains(t, rows[2].MessageRedacted, "/Users/bob")

	// Events 3-5: compaction / turn / telemetry categories accepted and backfilled.
	require.Equal(t, "compaction", rows[3].Category)
	require.Equal(t, "compaction failed", rows[3].MessageRedacted)
	require.Equal(t, "turn", rows[4].Category)
	require.Equal(t, "telemetry", rows[5].Category)
	for _, r := range rows[3:] {
		require.Equal(t, "0.6.2-lab.1", r.KikiVersion)
		require.Equal(t, "windows", r.Os)
		require.Equal(t, "amd64", r.Arch)
	}

	// Malicious batch-root metadata must still be dropped by server allowlists.
	badRoot := `{"schema_version":1,"kiki_version":"sk-leakedkey12345","os":"sk-evil-os","arch":"sk-evil-arch","events":[{"category":"api","event":"api_error","error_code":"e"}]}`
	recBadRoot := postTel(badRoot)
	require.Equal(t, http.StatusAccepted, recBadRoot.Code)
	latest := db.KikiTelemetryEvent.Query().Order(ent.Desc("id")).FirstX(ctx)
	require.Empty(t, latest.KikiVersion)
	require.Empty(t, latest.Os)
	require.Empty(t, latest.Arch)
}

func TestLabPortal_CustomInviteCodeAndPluginArchive(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:lab-custom-inv-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), db))
	cache := xcache.Config{Mode: xcache.ModeMemory}
	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("lab-custom-jwt-secret").SaveX(ctx)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	defer keys.Stop()

	packRoot := t.TempDir()
	skillsDir := filepath.Join(packRoot, "skills")
	pluginsDir := filepath.Join(packRoot, "plugins")
	codexDir := filepath.Join(packRoot, "codex")
	require.NoError(t, os.MkdirAll(skillsDir, 0o755))
	require.NoError(t, os.MkdirAll(pluginsDir, 0o755))
	require.NoError(t, os.MkdirAll(codexDir, 0o755))
	pluginBytes := []byte("PK\x03\x04fake-kiki-cloud-media-zip")
	require.NoError(t, os.WriteFile(filepath.Join(pluginsDir, "kiki-cloud-media-0.1.0.zip"), pluginBytes, 0o644))
	codexTasteBytes := makeTestTarGz(t, map[string]string{
		"gpt-with-taste/package.json":        `{"name":"gpt-with-taste","license":"MIT"}`,
		"gpt-with-taste/scripts/install.mjs": "console.log('installed');\n",
	})
	require.NoError(t, os.WriteFile(filepath.Join(codexDir, "gpt-with-taste.tgz"), codexTasteBytes, 0o644))

	labCfg := biz.PortalLabConfig{
		SubscriptionSecret: "custom-inv-hmac-secret",
		PublicOrigin:       "https://kiki.zjuam.art",
		DataOrigin:         "https://api.zjuam.art",
		BasePackPath:       filepath.Join(packRoot, "base.tgz"),
		SkillsDir:          skillsDir,
	}
	require.NoError(t, os.WriteFile(labCfg.BasePackPath, makeTestTarGz(t, map[string]string{
		"config/config.toml": "[providers.axon]\nbase_url = \"https://api.zjuam.art/v1\"\n[models.gemini-4-neon]\nprovider = \"axon\"\nmodel = \"gemini-4-neon\"\n",
		"AGENTS.md":          "Skills at https://api.zjuam.art/skills\n",
	}), 0o600))

	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keys, PortalLab: labCfg})
	owner := db.User.Create().SetEmail("nailong@xter.org").SetPassword("unused").SetIsOwner(true).SaveX(ctx)
	ch := db.Channel.Create().
		SetName("Gemini").
		SetType(channel.TypeOpenaiResponses).
		SetBaseURL("http://127.0.0.1:1").
		SetCredentials(objects.ChannelCredentials{APIKey: "u"}).
		SetSupportedModels([]string{"gemini-4-neon"}).
		SetDefaultTestModel("gemini-4-neon").
		SaveX(ctx)
	channels := biz.NewChannelServiceForTest(db)
	defer channels.Stop()
	allowed := []string{"gemini-4-neon"}
	group := db.Project.Create().
		SetName("课题组核心池").
		SetProfiles(&objects.ProjectProfiles{
			ActiveProfile: "default",
			Profiles:      []objects.ProjectProfile{{Name: "default", ModelIDs: &allowed, ChannelIDs: []int{ch.ID}}},
		}).
		SaveX(ctx)

	models := biz.NewModelService(biz.ModelServiceParams{Ent: db, SystemService: system, ChannelService: channels})
	quota := biz.NewQuotaService(db, system)
	portal := biz.NewPortalService(biz.PortalServiceParams{
		Ent: db, Keys: keys, Models: models, Quota: quota, System: system, Auth: auth, Users: users, PortalLab: labCfg,
	})
	agql := gql.NewGraphqlHandlers(gql.Dependencies{Ent: db, AuthService: auth, UserService: users, ProjectService: projects, SystemService: system})
	authHandlers := NewAuthHandlers(AuthHandlersParams{AuthService: auth})
	skillHandlers := NewPortalSkillsHandlers(PortalSkillsHandlersParams{PortalService: portal})

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.POST("/admin/auth/signup", authHandlers.SignUp)
	router.GET("/api/plugins/:filename", skillHandlers.DownloadPlugin)
	router.GET("/api/codex/gpt-with-taste.tgz", skillHandlers.DownloadCodexTasteArchive)
	router.GET("/api/kiki/download/:target", skillHandlers.DownloadKikiInstaller)
	router.HEAD("/api/kiki/download/:target", skillHandlers.DownloadKikiInstaller)
	router.GET("/api/kiki/mirror/:target", skillHandlers.MirrorKikiInstaller)
	router.HEAD("/api/kiki/mirror/:target", skillHandlers.MirrorKikiInstaller)
	router.GET("/api/kiki/updater/*filepath", skillHandlers.ServeKikiUpdaterAsset)
	router.HEAD("/api/kiki/updater/*filepath", skillHandlers.ServeKikiUpdaterAsset)
	router.GET("/install.sh", skillHandlers.RedirectInstallScript)
	router.POST("/admin/graphql", middleware.WithJWTAuth(auth), middleware.WithLegacyUser(), middleware.WithProjectID(), func(c *gin.Context) { agql.Graphql.ServeHTTP(c.Writer, c.Request) })

	adminToken, err := auth.GenerateJWTToken(ctx, owner)
	require.NoError(t, err)
	doGQL := func(query string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{"query": query})
		req := httptest.NewRequest(http.MethodPost, "/admin/graphql", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+adminToken)
		req.Header.Set("X-Project-ID", fmt.Sprintf("gid://axonhub/Project/%d", group.ID))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	require.Equal(t, http.StatusOK, doGQL(`mutation{setInvitationRegistration(enabled:true)}`).Code)
	invRec := doGQL(fmt.Sprintf(`mutation{createRegistrationInvite(input:{projectID:%d,code:"amgroup_in_zju",maxUses:100,cohort:"lab-core"}){code invite{maxUses usedUses cohort}}}`, group.ID))
	require.Equal(t, http.StatusOK, invRec.Code, invRec.Body.String())
	require.Contains(t, invRec.Body.String(), `"code":"amgroup_in_zju"`)
	require.Contains(t, invRec.Body.String(), `"maxUses":100`)

	// Sign up with amgroup_in_zju succeeds!
	supBody, _ := json.Marshal(map[string]any{
		"email":           "member1@zju.edu.cn",
		"password":        "UniqueLabPass2026!",
		"confirmPassword": "UniqueLabPass2026!",
		"firstName":       "Ming",
		"lastName":        "Li",
		"inviteCode":      "amgroup_in_zju",
	})
	supReq := httptest.NewRequest(http.MethodPost, "/admin/auth/signup", bytes.NewReader(supBody))
	supReq.Header.Set("Content-Type", "application/json")
	supRec := httptest.NewRecorder()
	router.ServeHTTP(supRec, supReq)
	require.Equal(t, http.StatusCreated, supRec.Code, supRec.Body.String())

	// Plugin zip download + traversal rejection + /install.sh redirect
	pReq := httptest.NewRequest(http.MethodGet, "/api/plugins/kiki-cloud-media-0.1.0.zip", nil)
	pRec := httptest.NewRecorder()
	router.ServeHTTP(pRec, pReq)
	require.Equal(t, http.StatusOK, pRec.Code)
	require.Equal(t, pluginBytes, pRec.Body.Bytes())
	require.NotEmpty(t, pRec.Header().Get("ETag"))

	badReq := httptest.NewRequest(http.MethodGet, "/api/plugins/..%2Fbase.tgz", nil)
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)
	require.Equal(t, http.StatusNotFound, badRec.Code)

	shReq := httptest.NewRequest(http.MethodGet, "/install.sh", nil)
	shRec := httptest.NewRecorder()
	router.ServeHTTP(shRec, shReq)
	require.Equal(t, http.StatusOK, shRec.Code)
	shBody := shRec.Body.String()
	require.Contains(t, shBody, "curl -fL")
	require.Contains(t, shBody, "/api/kiki/mirror/${TARGET}")
	require.Contains(t, shBody, "/api/kiki/mirror/${TARGET}.sha256")
	require.Contains(t, shBody, "/api/kiki/download/${TARGET}")
	require.Contains(t, shBody, "/api/kiki/download/${TARGET}.sha256")
	require.Less(t, strings.Index(shBody, "/api/kiki/mirror/${TARGET}"), strings.Index(shBody, "/api/kiki/download/${TARGET}"))
	require.Contains(t, shBody, "sha256sum")
	require.Contains(t, shBody, "shasum -a 256")
	require.Contains(t, shBody, "head -c 4")
	require.Contains(t, shBody, "<!DO")
	require.Contains(t, shBody, "chmod +x")
	require.Contains(t, shBody, `mv -f "${TMP_BIN}" "${INSTALL_DIR}/kiki"`)

	// Codex gpt-with-taste.tgz archive download + ETag 304
	tasteReq := httptest.NewRequest(http.MethodGet, "/api/codex/gpt-with-taste.tgz", nil)
	tasteRec := httptest.NewRecorder()
	router.ServeHTTP(tasteRec, tasteReq)
	require.Equal(t, http.StatusOK, tasteRec.Code)
	require.Equal(t, "application/gzip", tasteRec.Header().Get("Content-Type"))
	require.Contains(t, tasteRec.Header().Get("Content-Disposition"), `filename="gpt-with-taste.tgz"`)
	require.Equal(t, "public, max-age=3600", tasteRec.Header().Get("Cache-Control"))
	require.Equal(t, codexTasteBytes, tasteRec.Body.Bytes())
	tasteETag := tasteRec.Header().Get("ETag")
	require.NotEmpty(t, tasteETag)

	taste304Req := httptest.NewRequest(http.MethodGet, "/api/codex/gpt-with-taste.tgz", nil)
	taste304Req.Header.Set("If-None-Match", tasteETag)
	taste304Rec := httptest.NewRecorder()
	router.ServeHTTP(taste304Rec, taste304Req)
	require.Equal(t, http.StatusNotModified, taste304Rec.Code)

	snap, err := biz.ParseLatestKikiReleaseForTest([]byte(`[{"tag_name":"kiki-v0.6.0-beta.4","draft":false,"prerelease":true,"html_url":"https://github.com/X-T-E-R/kiki/releases/tag/kiki-v0.6.0-beta.4","assets":[{"name":"Kiki_0.6.0-beta.4_x64-setup.exe","browser_download_url":"https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.0-beta.4/Kiki_0.6.0-beta.4_x64-setup.exe"}]}]`))
	require.NoError(t, err)
	require.Equal(t, "v0.6.0-beta.4", snap.Version)
	require.Contains(t, snap.Assets["windows-x64"], "Kiki_0.6.0-beta.4_x64-setup.exe")

	// Streaming installer mirror (/api/kiki/mirror/:target & ?mirror=1) + SSRF / HTML rejection
	installerPayload := bytes.Repeat([]byte("MZ-kiki-win64-installer-chunk-"), 3000) // >80 KB -> exercises multi-chunk 32 KB io.CopyBuffer
	restoreSnap := biz.SetKikiReleaseSnapshotForTest(&biz.KikiReleaseSnapshot{
		Tag:        "kiki-v0.6.0-beta.4",
		Version:    "v0.6.0-beta.4",
		ReleaseURL: "https://github.com/X-T-E-R/kiki/releases/tag/kiki-v0.6.0-beta.4",
		Assets: map[string]string{
			"windows-x64":    "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.0-beta.4/Kiki_0.6.0-beta.4_x64-setup.exe",
			"macos-x64":      "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.0-beta.4/Kiki_0.6.0-beta.4_x64.dmg",
			"linux-deb":      "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.0-beta.4/Kiki_0.6.0-beta.4_amd64.deb",
			"linux-appimage": "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.0-beta.4/Kiki_0.6.0-beta.4_amd64.AppImage",
			// Note: macos-arm64 intentionally omitted -> ResolveKikiDownloadRedirect falls back to HTML ReleaseURL
		},
	}, "")
	defer restoreSnap()

	restoreRT := biz.SetKikiMirrorTransportForTest(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.0-beta.4/Kiki_0.6.0-beta.4_x64-setup.exe":
			h := make(http.Header)
			h.Set("Location", "https://objects.githubusercontent.com/github-production-release-asset/12345/blob-uuid")
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     h,
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		case "https://objects.githubusercontent.com/github-production-release-asset/12345/blob-uuid":
			h := make(http.Header)
			h.Set("Content-Type", "application/octet-stream")
			h.Set("Content-Length", fmt.Sprintf("%d", len(installerPayload)))
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        h,
				ContentLength: int64(len(installerPayload)),
				Body:          io.NopCloser(bytes.NewReader(installerPayload)),
				Request:       req,
			}, nil
		case "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.0-beta.4/Kiki_0.6.0-beta.4_x64.dmg":
			// Evil off-allowlist redirect hop -> CheckRedirect must block!
			h := make(http.Header)
			h.Set("Location", "https://evil.example.com/Kiki.dmg")
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     h,
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		case "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.0-beta.4/Kiki_0.6.0-beta.4_amd64.deb":
			// Upstream unexpectedly returns HTML error page -> must reject as 502!
			h := make(http.Header)
			h.Set("Content-Type", "text/html; charset=utf-8")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     h,
				Body:       io.NopCloser(strings.NewReader("<!DOCTYPE html><html>Rate limited</html>")),
				Request:    req,
			}, nil
		default:
			if strings.Contains(req.URL.Path, "Kiki_0.6.0-beta.4_amd64.AppImage") {
				// Infinite redirect loop on github.com -> CheckRedirect max 5 hops must abort!
				h := make(http.Header)
				h.Set("Location", req.URL.String()+"?hop=1")
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     h,
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			}
			return nil, fmt.Errorf("unexpected upstream request: %s", req.URL.String())
		}
	}))
	defer restoreRT()

	for _, mirrorPath := range []string{"/api/kiki/mirror/windows-x64", "/api/kiki/download/windows-x64?mirror=1"} {
		mReq := httptest.NewRequest(http.MethodGet, mirrorPath, nil)
		mRec := httptest.NewRecorder()
		router.ServeHTTP(mRec, mReq)
		require.Equal(t, http.StatusOK, mRec.Code, mirrorPath)
		require.Equal(t, "application/octet-stream", mRec.Header().Get("Content-Type"))
		require.Equal(t, "no-store", mRec.Header().Get("Cache-Control")) // The hot directory can change without a restart.
		require.Equal(t, `attachment; filename="Kiki_0.6.0-beta.4_x64-setup.exe"`, mRec.Header().Get("Content-Disposition"))
		require.Equal(t, fmt.Sprintf("%d", len(installerPayload)), mRec.Header().Get("Content-Length"))
		require.Equal(t, installerPayload, mRec.Body.Bytes())
	}

	// HEAD /api/kiki/mirror/:target preserves exact Content-Length & Content-Disposition without body bytes
	headMirrorReq := httptest.NewRequest(http.MethodHead, "/api/kiki/mirror/windows-x64", nil)
	headMirrorRec := httptest.NewRecorder()
	router.ServeHTTP(headMirrorRec, headMirrorReq)
	require.Equal(t, http.StatusOK, headMirrorRec.Code)
	require.Equal(t, "application/octet-stream", headMirrorRec.Header().Get("Content-Type"))
	require.Equal(t, `attachment; filename="Kiki_0.6.0-beta.4_x64-setup.exe"`, headMirrorRec.Header().Get("Content-Disposition"))
	require.Equal(t, fmt.Sprintf("%d", len(installerPayload)), headMirrorRec.Header().Get("Content-Length"))
	require.Empty(t, headMirrorRec.Body.Bytes())

	// GET & HEAD /api/kiki/updater/*filepath + path traversal rejection
	specialDir := t.TempDir()
	t.Setenv("AXONHUB_KIKI_SPECIAL_RELEASES_DIR", specialDir)
	require.NoError(t, os.MkdirAll(filepath.Join(specialDir, "updater", "stable"), 0o755))
	updaterPayload := []byte(`{"version":"0.6.2","notes":"portal"}`)
	require.NoError(t, os.WriteFile(filepath.Join(specialDir, "updater", "stable", "latest.json"), updaterPayload, 0o644))

	updGetReq := httptest.NewRequest(http.MethodGet, "/api/kiki/updater/stable/latest.json", nil)
	updGetRec := httptest.NewRecorder()
	router.ServeHTTP(updGetRec, updGetReq)
	require.Equal(t, http.StatusOK, updGetRec.Code)
	require.Equal(t, "no-cache", updGetRec.Header().Get("Cache-Control"))
	require.Equal(t, "nosniff", updGetRec.Header().Get("X-Content-Type-Options"))
	require.Equal(t, "application/json; charset=utf-8", updGetRec.Header().Get("Content-Type"))
	require.Equal(t, fmt.Sprintf("%d", len(updaterPayload)), updGetRec.Header().Get("Content-Length"))
	require.Equal(t, updaterPayload, updGetRec.Body.Bytes())

	updHeadReq := httptest.NewRequest(http.MethodHead, "/api/kiki/updater/stable/latest.json", nil)
	updHeadRec := httptest.NewRecorder()
	router.ServeHTTP(updHeadRec, updHeadReq)
	require.Equal(t, http.StatusOK, updHeadRec.Code)
	require.Equal(t, "no-cache", updHeadRec.Header().Get("Cache-Control"))
	require.Equal(t, fmt.Sprintf("%d", len(updaterPayload)), updHeadRec.Header().Get("Content-Length"))
	require.Empty(t, updHeadRec.Body.Bytes())

	updBadReq := httptest.NewRequest(http.MethodGet, "/api/kiki/updater/..%2Fmanifest.json", nil)
	updBadRec := httptest.NewRecorder()
	router.ServeHTTP(updBadRec, updBadReq)
	require.Equal(t, http.StatusNotFound, updBadRec.Code)

	// Unknown target -> 404
	uReq := httptest.NewRequest(http.MethodGet, "/api/kiki/mirror/freebsd-sparc", nil)
	uRec := httptest.NewRecorder()
	router.ServeHTTP(uRec, uReq)
	require.Equal(t, http.StatusNotFound, uRec.Code)

	// Missing binary asset that degraded to HTML release page -> 502 JSON, never HTML
	htmlFallbackReq := httptest.NewRequest(http.MethodGet, "/api/kiki/mirror/macos-arm64", nil)
	htmlFallbackRec := httptest.NewRecorder()
	router.ServeHTTP(htmlFallbackRec, htmlFallbackReq)
	require.Equal(t, http.StatusBadGateway, htmlFallbackRec.Code)
	require.Contains(t, htmlFallbackRec.Header().Get("Content-Type"), "application/json")

	// Off-allowlist redirect -> 502 JSON
	evilRedirectReq := httptest.NewRequest(http.MethodGet, "/api/kiki/mirror/macos-x64", nil)
	evilRedirectRec := httptest.NewRecorder()
	router.ServeHTTP(evilRedirectRec, evilRedirectReq)
	require.Equal(t, http.StatusBadGateway, evilRedirectRec.Code)

	// Upstream text/html content-type -> 502 JSON, never streams HTML as .deb
	htmlUpstreamReq := httptest.NewRequest(http.MethodGet, "/api/kiki/mirror/linux-deb", nil)
	htmlUpstreamRec := httptest.NewRecorder()
	router.ServeHTTP(htmlUpstreamRec, htmlUpstreamReq)
	require.Equal(t, http.StatusBadGateway, htmlUpstreamRec.Code)
	require.NotContains(t, htmlUpstreamRec.Body.String(), "<!DOCTYPE html>")

	// >5 redirect hops -> 502 JSON
	loopReq := httptest.NewRequest(http.MethodGet, "/api/kiki/mirror/linux-appimage", nil)
	loopRec := httptest.NewRecorder()
	router.ServeHTTP(loopRec, loopReq)
	require.Equal(t, http.StatusBadGateway, loopRec.Code)
}

func TestLabPortal_RawHTTPForwardSubjectGraphQLRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:raw-fwd-gql-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	cache := xcache.Config{Mode: xcache.ModeMemory}

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("raw-fwd-jwt").SaveX(ctx)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	defer keys.Stop()
	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keys})
	channels := biz.NewChannelServiceForTest(db)
	defer channels.Stop()

	owner := db.User.Create().SetEmail("owner@zjuam.art").SetPassword("x").SetIsOwner(true).SaveX(ctx)
	proj := db.Project.Create().SetName("Default").SaveX(ctx)
	agql := gql.NewGraphqlHandlers(gql.Dependencies{
		Ent:            db,
		AuthService:    auth,
		UserService:    users,
		ProjectService: projects,
		SystemService:  system,
		ChannelService: channels,
	})

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.POST("/admin/graphql", middleware.WithJWTAuth(auth), middleware.WithLegacyUser(), middleware.WithProjectID(), func(c *gin.Context) {
		agql.Graphql.ServeHTTP(c.Writer, c.Request)
	})

	adminToken, err := auth.GenerateJWTToken(ctx, owner)
	require.NoError(t, err)
	doGQL := func(query string) []byte {
		raw, _ := json.Marshal(map[string]any{"query": query})
		req := httptest.NewRequest(http.MethodPost, "/admin/graphql", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+adminToken)
		req.Header.Set("X-Project-ID", fmt.Sprintf("gid://axonhub/Project/%d", proj.ID))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotContains(t, rec.Body.String(), `"errors"`, rec.Body.String())
		return rec.Body.Bytes()
	}

	// 1. Create channel with forwardSubject: true
	createBody := doGQL(`mutation{createChannel(input:{name:"raw-media",type:openai,baseURL:"https://media.example.test",supportedModels:["media/v1"],defaultTestModel:"media/v1",credentials:{apiKey:"k1"},settings:{rawHTTP:{enabled:true,resource:"media/v1",authType:"bearer",forwardSubject:true}}}){id settings{rawHTTP{enabled resource authType forwardSubject}}}}`)
	var created struct {
		Data struct {
			CreateChannel struct {
				ID       string
				Settings struct {
					RawHTTP struct {
						Enabled        bool
						Resource       string
						AuthType       string
						ForwardSubject *bool
					}
				}
			}
		}
	}
	require.NoError(t, json.Unmarshal(createBody, &created))
	require.NotNil(t, created.Data.CreateChannel.Settings.RawHTTP.ForwardSubject)
	require.True(t, *created.Data.CreateChannel.Settings.RawHTTP.ForwardSubject)
	chGID := created.Data.CreateChannel.ID

	// 2. Update channel omitting forwardSubject (simulating older UI) -> MUST preserve true!
	updKeepBody := doGQL(fmt.Sprintf(`mutation{updateChannel(id:%q,input:{settings:{rawHTTP:{enabled:true,resource:"media/v1",authType:"bearer"}}}){settings{rawHTTP{forwardSubject}}}}`, chGID))
	var kept struct {
		Data struct {
			UpdateChannel struct {
				Settings struct{ RawHTTP struct{ ForwardSubject *bool } }
			}
		}
	}
	require.NoError(t, json.Unmarshal(updKeepBody, &kept))
	require.NotNil(t, kept.Data.UpdateChannel.Settings.RawHTTP.ForwardSubject)
	require.True(t, *kept.Data.UpdateChannel.Settings.RawHTTP.ForwardSubject)

	// 3. Update channel with explicit forwardSubject: false -> disables it!
	updOffBody := doGQL(fmt.Sprintf(`mutation{updateChannel(id:%q,input:{settings:{rawHTTP:{enabled:true,resource:"media/v1",authType:"bearer",forwardSubject:false}}}){settings{rawHTTP{forwardSubject}}}}`, chGID))
	var turnedOff struct {
		Data struct {
			UpdateChannel struct {
				Settings struct{ RawHTTP struct{ ForwardSubject *bool } }
			}
		}
	}
	require.NoError(t, json.Unmarshal(updOffBody, &turnedOff))
	require.NotNil(t, turnedOff.Data.UpdateChannel.Settings.RawHTTP.ForwardSubject)
	require.False(t, *turnedOff.Data.UpdateChannel.Settings.RawHTTP.ForwardSubject)
}

func TestLabPortal_SWE21SeriesCatalog(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:lab-swe21-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	cache := xcache.Config{Mode: xcache.ModeMemory}

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("swe21-jwt").SaveX(ctx)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	defer keys.Stop()
	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keys})

	member := db.User.Create().SetEmail("swe@zjuam.art").SetPassword("x").SetAccessMode(user.AccessModePortal).SaveX(ctx)

	sweModels := []string{"swe-2", "swe-2.1"}
	sweCh := db.Channel.Create().
		SetName("SWE Pool").
		SetType(channel.TypeAnthropic).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://unused.example.test").
		SetCredentials(objects.ChannelCredentials{APIKey: "swe-secret"}).
		SetSupportedModels(sweModels).
		SetDefaultTestModel("swe-2.1").
		SaveX(ctx)

	channels := biz.NewChannelServiceForTest(db)
	defer channels.Stop()
	channels.SetEnabledChannelsForTest([]*biz.Channel{{Channel: sweCh}})

	for _, mid := range sweModels {
		db.Model.Create().
			SetModelID(mid).
			SetName(strings.ToUpper(mid)).
			SetType(entmodel.TypeChat).
			SetStatus(entmodel.StatusEnabled).
			SetDeveloper("cognition").
			SetIcon("Code").
			SetGroup("cognition").
			SetModelCard(&objects.ModelCard{}).
			SetSettings(&objects.ModelSettings{
				Associations: []*objects.ModelAssociation{
					{Type: "channel_model", ChannelModel: &objects.ChannelModelAssociation{ChannelID: sweCh.ID, ModelID: mid}},
				},
			}).
			SaveX(ctx)
	}

	group := db.Project.Create().
		SetName("SWE Group").
		SetProfiles(&objects.ProjectProfiles{
			ActiveProfile: "default",
			Profiles:      []objects.ProjectProfile{{Name: "default", ModelIDs: &sweModels, ChannelIDs: []int{sweCh.ID}}},
		}).
		SaveX(ctx)
	db.UserProject.Create().SetUserID(member.ID).SetProjectID(group.ID).SaveX(ctx)

	models := biz.NewModelService(biz.ModelServiceParams{Ent: db, SystemService: system, ChannelService: channels})
	quota := biz.NewQuotaService(db, system)
	portal := biz.NewPortalService(biz.PortalServiceParams{Ent: db, Keys: keys, Models: models, Quota: quota, System: system, Auth: auth, Users: users})
	pgql := portalgql.NewGraphqlHandlers(portal, users)

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.POST("/portal/graphql", middleware.WithJWTAuth(auth), func(c *gin.Context) { pgql.Graphql.ServeHTTP(c.Writer, c.Request) })

	tok, err := auth.GenerateJWTToken(ctx, member)
	require.NoError(t, err)

	rawQ, _ := json.Marshal(map[string]any{
		"query": fmt.Sprintf(`{models(projectID:%d){id apiFormats} poolQuotas(projectID:%d){slug title subtitle models apiFormats expectedQuota}}`, group.ID, group.ID),
	})
	req := httptest.NewRequest(http.MethodPost, "/portal/graphql", bytes.NewReader(rawQ))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp struct {
		Data struct {
			Models     []*objects.PortalModel
			PoolQuotas []*objects.PortalSeriesQuota
		}
		Errors json.RawMessage
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Empty(t, resp.Errors)

	require.Len(t, resp.Data.Models, 2)
	require.Equal(t, []string{"swe-2", "swe-2.1"}, []string{resp.Data.Models[0].ID, resp.Data.Models[1].ID})

	// swe-2 has Published: false in DefaultPortalModelSeries() (internal to explore),
	// so poolQuotas exposes only swe-2-1 and never leaks swe-2 as auto-swe-2.
	require.Len(t, resp.Data.PoolQuotas, 1)
	require.Equal(t, "swe-2-1", resp.Data.PoolQuotas[0].Slug)
	require.Equal(t, "SWE-2.1", resp.Data.PoolQuotas[0].Title)
	require.Equal(t, []string{"swe-2.1"}, resp.Data.PoolQuotas[0].Models)
	require.Equal(t, []string{"anthropic/messages"}, resp.Data.PoolQuotas[0].APIFormats)
	require.Contains(t, resp.Data.PoolQuotas[0].ExpectedQuota, "限时提供至 2026-12-19")
	require.NotContains(t, resp.Data.PoolQuotas[0].ExpectedQuota, "一个月")
}

func TestLabPortal_BugFeedbackRedactionIsolationAndAdminReply(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:lab-feedback-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), db))
	cache := xcache.Config{Mode: xcache.ModeMemory}
	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("lab-feedback-jwt-secret").SaveX(ctx)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	defer keys.Stop()
	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keys})

	owner := db.User.Create().
		SetEmail("admin@zjuam.art").
		SetPassword("unused").
		SetFirstName("Admin").
		SetLastName("Lab").
		SetIsOwner(true).
		SaveX(ctx)
	memberA := db.User.Create().
		SetEmail("alice@zju.edu.cn").
		SetPassword("unused").
		SetFirstName("敏").
		SetLastName("张").
		SetCohort("ren-group").
		SetAccessMode(user.AccessModePortal).
		SaveX(ctx)
	memberB := db.User.Create().
		SetEmail("bob@zju.edu.cn").
		SetPassword("unused").
		SetFirstName("强").
		SetLastName("李").
		SetCohort("cao-group").
		SetAccessMode(user.AccessModePortal).
		SaveX(ctx)

	portal := biz.NewPortalService(biz.PortalServiceParams{
		Ent: db, Keys: keys, System: system, Auth: auth, Users: users,
	})
	fbHandlers := NewPortalFeedbackHandlers(PortalFeedbackHandlersParams{PortalService: portal})

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.POST("/portal/feedback", middleware.WithJWTAuth(auth), fbHandlers.Submit)
	router.GET("/portal/feedback", middleware.WithJWTAuth(auth), fbHandlers.ListMine)
	adminGroup := router.Group("/admin", middleware.WithJWTAuth(auth), middleware.WithLegacyUser(), middleware.WithProjectID())
	adminGroup.GET("/portal/feedback", fbHandlers.AdminList)
	adminGroup.PATCH("/portal/feedback/:id", fbHandlers.AdminUpdate)

	tokOwner, err := auth.GenerateJWTToken(ctx, owner)
	require.NoError(t, err)
	tokA, err := auth.GenerateJWTToken(ctx, memberA)
	require.NoError(t, err)
	tokB, err := auth.GenerateJWTToken(ctx, memberB)
	require.NoError(t, err)

	// 1. Unauthenticated requests are rejected with 401
	unauthRec := httptest.NewRecorder()
	router.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/portal/feedback", nil))
	require.Equal(t, http.StatusUnauthorized, unauthRec.Code)

	// 2. Member A submits feedback containing live ah-, sk-, and subscription token secrets -> auto-redacted!
	bodyA, _ := json.Marshal(map[string]any{
		"category": "codex_harness",
		"content":  "Windows 11 打开 Codex 报错 401，我的配置 token 填了 ah-secretpersonalkey123456 和 sk-upstream9876543210 以及 https://kiki.zjuam.art/api/sub/0123456789abcdef0123456789abcdef.tgz",
		"contact":  "wx_alice_ah-leakedkey99999999",
	})
	reqA := httptest.NewRequest(http.MethodPost, "/portal/feedback", bytes.NewReader(bodyA))
	reqA.Header.Set("Content-Type", "application/json")
	reqA.Header.Set("Authorization", "Bearer "+tokA)
	recA := httptest.NewRecorder()
	router.ServeHTTP(recA, reqA)
	require.Equal(t, http.StatusCreated, recA.Code, recA.Body.String())

	var createdA struct {
		Item biz.PortalFeedbackItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal(recA.Body.Bytes(), &createdA))
	require.NotEmpty(t, createdA.Item.ID)
	require.Equal(t, "open", createdA.Item.Status)
	require.Equal(t, "张敏", createdA.Item.UserName)
	require.Equal(t, "ren-group", createdA.Item.Cohort)
	require.Contains(t, createdA.Item.Content, "ah-[REDACTED]")
	require.Contains(t, createdA.Item.Content, "sk-[REDACTED]")
	require.Contains(t, createdA.Item.Content, "/api/sub/[REDACTED].tgz")
	require.NotContains(t, createdA.Item.Content, "ah-secretpersonalkey123456")
	require.NotContains(t, createdA.Item.Content, "sk-upstream9876543210")
	require.Contains(t, createdA.Item.Contact, "ah-[REDACTED]")
	require.NotContains(t, createdA.Item.Contact, "ah-leakedkey99999999")

	// 3. Member B submits feedback; verify strict cross-user isolation on GET /portal/feedback
	time.Sleep(5 * time.Millisecond)
	bodyB, _ := json.Marshal(map[string]any{
		"category": "suggestion",
		"content":  "希望技能架增加更多 LaTeX 期刊模板支持！",
		"contact":  "李强",
	})
	reqB := httptest.NewRequest(http.MethodPost, "/portal/feedback", bytes.NewReader(bodyB))
	reqB.Header.Set("Content-Type", "application/json")
	reqB.Header.Set("Authorization", "Bearer "+tokB)
	recB := httptest.NewRecorder()
	router.ServeHTTP(recB, reqB)
	require.Equal(t, http.StatusCreated, recB.Code, recB.Body.String())

	listBReq := httptest.NewRequest(http.MethodGet, "/portal/feedback", nil)
	listBReq.Header.Set("Authorization", "Bearer "+tokB)
	listBRec := httptest.NewRecorder()
	router.ServeHTTP(listBRec, listBReq)
	require.Equal(t, http.StatusOK, listBRec.Code)
	require.NotContains(t, listBRec.Body.String(), "alice@zju.edu.cn")
	require.NotContains(t, listBRec.Body.String(), createdA.Item.ID)
	require.Contains(t, listBRec.Body.String(), "LaTeX")

	// 4. Portal member cannot access /admin/portal/feedback
	forbidReq := httptest.NewRequest(http.MethodGet, "/admin/portal/feedback", nil)
	forbidReq.Header.Set("Authorization", "Bearer "+tokA)
	forbidRec := httptest.NewRecorder()
	router.ServeHTTP(forbidRec, forbidReq)
	require.Equal(t, http.StatusForbidden, forbidRec.Code)

	// 5. Owner lists all feedback (newest first) and resolves Member A's item with an adminReply
	adminListReq := httptest.NewRequest(http.MethodGet, "/admin/portal/feedback", nil)
	adminListReq.Header.Set("Authorization", "Bearer "+tokOwner)
	adminListRec := httptest.NewRecorder()
	router.ServeHTTP(adminListRec, adminListReq)
	require.Equal(t, http.StatusOK, adminListRec.Code, adminListRec.Body.String())

	var adminListed struct {
		Items []biz.PortalFeedbackItem `json:"items"`
	}
	require.NoError(t, json.Unmarshal(adminListRec.Body.Bytes(), &adminListed))
	require.Len(t, adminListed.Items, 2)
	require.Equal(t, memberB.ID, adminListed.Items[0].UserID, "newest feedback should appear first")
	require.Equal(t, memberA.ID, adminListed.Items[1].UserID)

	patchBody, _ := json.Marshal(map[string]any{
		"status":     "resolved",
		"adminReply": "已帮你确认：请检查是否把 config.toml 放进了全局 ~/.codex/ 目录。",
	})
	patchReq := httptest.NewRequest(http.MethodPatch, "/admin/portal/feedback/"+createdA.Item.ID, bytes.NewReader(patchBody))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.Header.Set("Authorization", "Bearer "+tokOwner)
	patchRec := httptest.NewRecorder()
	router.ServeHTTP(patchRec, patchReq)
	require.Equal(t, http.StatusOK, patchRec.Code, patchRec.Body.String())

	// Member A immediately sees resolved status and adminReply
	listAReq := httptest.NewRequest(http.MethodGet, "/portal/feedback", nil)
	listAReq.Header.Set("Authorization", "Bearer "+tokA)
	listARec := httptest.NewRecorder()
	router.ServeHTTP(listARec, listAReq)
	require.Equal(t, http.StatusOK, listARec.Code)
	var mineA struct {
		Items []biz.PortalFeedbackItem `json:"items"`
	}
	require.NoError(t, json.Unmarshal(listARec.Body.Bytes(), &mineA))
	require.Len(t, mineA.Items, 1)
	require.Equal(t, "resolved", mineA.Items[0].Status)
	require.Contains(t, mineA.Items[0].AdminReply, "全局 ~/.codex/ 目录")
}

func TestLabPortal_TelemetryH4Hardening(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:lab-tel-h4-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	cache := xcache.Config{Mode: xcache.ModeMemory}

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("lab-tel-h4-jwt").SaveX(ctx)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
	defer keys.Stop()
	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keys})
	telemetrySvc := biz.NewKikiTelemetryService(biz.KikiTelemetryServiceParams{Ent: db})
	telemetryHandlers := NewKikiTelemetryHandlers(KikiTelemetryHandlersParams{AuthService: auth, KikiTelemetryService: telemetrySvc})
	agql := gql.NewGraphqlHandlers(gql.Dependencies{Ent: db, AuthService: auth, UserService: users, SystemService: system, KikiTelemetryService: telemetrySvc})

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.POST("/v1/kiki/telemetry", telemetryHandlers.Ingest)
	router.POST("/admin/graphql", middleware.WithJWTAuth(auth), middleware.WithLegacyUser(), middleware.WithProjectID(), func(c *gin.Context) { agql.Graphql.ServeHTTP(c.Writer, c.Request) })

	owner := db.User.Create().SetEmail("admin-h4@zjuam.art").SetPassword("x").SetIsOwner(true).SaveX(ctx)
	member := db.User.Create().SetEmail("h4@zjuam.art").SetPassword("x").SetAccessMode(user.AccessModePortal).SetCohort("课题组-2026").SaveX(ctx)
	allowed := []string{"gemini-4-neon"}
	group := db.Project.Create().SetName("Lab H4").SetProfiles(&objects.ProjectProfiles{ActiveProfile: "p", Profiles: []objects.ProjectProfile{{Name: "p", ModelIDs: &allowed, ChannelIDs: []int{1}}}}).SaveX(ctx)
	db.UserProject.Create().SetUserID(member.ID).SetProjectID(group.ID).SaveX(ctx)
	key := db.APIKey.Create().SetName("Kiki Subscription").SetKey("ah-telemetry-h4-key").SetType(apikey.TypePersonal).SetPortalManaged(true).SetExposeUpstreamKeyQuota(false).SetUserID(member.ID).SetProjectID(group.ID).SaveX(ctx)

	postTel := func(body any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/v1/kiki/telemetry", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key.Key)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Defect 1: 220-char CJK message (660 UTF-8 bytes) + 4-byte emoji message (>500 bytes)
	//    alongside normal events must NOT fail CreateBulk with 500; must persist valid UTF-8 <= 500 bytes.
	cjk220 := strings.Repeat("错", 220) // 660 UTF-8 bytes
	emoji150 := strings.Repeat("🔥", 150) // 600 UTF-8 bytes
	recCJK := postTel(map[string]any{
		"schema_version": 1,
		"client_id":      "private-client-uuid-must-not-persist",
		"kiki_version":   "0.7.0",
		"os":             "win32",
		"arch":           "x64",
		"events": []map[string]any{
			{"category": "api", "event": "api_error", "error_code": "upstream_502", "message_redacted": cjk220},
			{"category": "ui", "event": "render_err", "error_code": "emoji_overflow", "message_redacted": emoji150},
			{"category": "tool", "event": "tool_call", "error_code": "ok_sibling", "message_redacted": "normal sibling survives"},
		},
	})
	require.Equal(t, http.StatusAccepted, recCJK.Code, recCJK.Body.String())

	rows := db.KikiTelemetryEvent.Query().Order(ent.Asc("id")).AllX(ctx)
	require.Len(t, rows, 3)
	for _, r := range rows {
		require.True(t, utf8.ValidString(r.MessageRedacted), "message_redacted must remain valid UTF-8")
		require.LessOrEqual(t, len(r.MessageRedacted), 500, "message_redacted byte length must fit within Ent MaxLen(512)")
		require.LessOrEqual(t, utf8.RuneCountInString(r.MessageRedacted), biz.KikiTelemetryMaxMessageRunes)
		require.True(t, utf8.ValidString(r.Cohort))
		require.LessOrEqual(t, len(r.Cohort), 64)
	}
	require.Equal(t, "normal sibling survives", rows[2].MessageRedacted)

	// 2. Defect 2: Server-side scrubbing of Basic/Token auth, JWT, PEM key blocks,
	//    password=/passwd=/secret=/api_key:/token= assignments, provider keys, and UNC paths,
	//    plus strict structured identifier sanitization on error_code/tool_name/model_id/event.
	jwtSample := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1c2VyXzEyMyJ9.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	pemSample := "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAsecretpayload123\n-----END RSA PRIVATE KEY-----"
	recScrub := postTel(map[string]any{
		"schema_version": 1,
		"client_id":      "private-client-uuid-2",
		"kiki_version":   "0.7.0",
		"os":             "win32",
		"arch":           "x64",
		"events": []map[string]any{
			{
				"category":         "api",
				"event":            "api_error",
				"error_code":       "upstream_502",
				"tool_name":        "plugin__kiki_office__office_view",
				"model_id":         "axon-message/gemini-4-neon",
				"message_redacted": "Authorization: Basic dXNlcjpwYXNz Token tok_live_987654321 jwt=" + jwtSample,
			},
			{
				"category":         "tool",
				"event":            "tool_call",
				"error_code":       "auth_leak",
				"message_redacted": "pem=" + pemSample + ` password=supersecret passwd=hunter2 secret=top_secret_val api_key: sk-live99887766 token=rawtok_445566 unc=\\fileserver\lab\secret.docx`,
			},
			{
				// Broad/malicious structured identifier shapes must be dropped cleanly.
				"category":         "api",
				"event":            "api/secret:event+1",
				"error_code":       "upstream/502:leak",
				"tool_name":        "tool:bad/name+x",
				"model_id":         "https://evil.example/model",
				"message_redacted": "Basic c2VjcmV0OnB3 AKIAIOSFODNN7EXAMPLE ghp_12345678901234567890123456 AIzaSyD-1234567890abcdef1234567 xoxb-1234567890-abcdef",
			},
		},
	})
	require.Equal(t, http.StatusAccepted, recScrub.Code, recScrub.Body.String())

	// Also seed a legacy pre-hardening DB row directly to verify admin Summary scrubs on read too.
	db.KikiTelemetryEvent.Create().
		SetProjectID(group.ID).
		SetAPIKeyID(key.ID).
		SetCohort(rows[0].Cohort).
		SetKikiVersion("0.6.0").
		SetOs("windows").
		SetArch("amd64").
		SetCategory("api").
		SetEvent("api_error").
		SetErrorCode("legacy_err").
		SetMessageRedacted(`legacy Basic bGVnYWN5OnNlY3JldA== password=oldsecret \\fileserver\client(Alice)\legacy.docx`).
		SaveX(ctx)

	scrubRows := db.KikiTelemetryEvent.Query().Order(ent.Asc("id")).AllX(ctx)
	require.Len(t, scrubRows, 7)

	evAuth := scrubRows[3]
	require.Equal(t, "api_error", evAuth.Event)
	require.Equal(t, "upstream_502", evAuth.ErrorCode)
	require.Equal(t, "plugin__kiki_office__office_view", evAuth.ToolName)
	require.Equal(t, "axon-message/gemini-4-neon", evAuth.ModelID)
	for _, secret := range []string{"dXNlcjpwYXNz", "tok_live_987654321", "eyJhbGciOi", "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"} {
		require.NotContains(t, evAuth.MessageRedacted, secret, "msg=%q", evAuth.MessageRedacted)
	}

	evPem := scrubRows[4]
	for _, secret := range []string{"MIIEowIBAAKCAQEAsecretpayload123", "BEGIN RSA PRIVATE KEY", "supersecret", "hunter2", "top_secret_val", "sk-live99887766", "rawtok_445566", `\\fileserver`, "secret.docx"} {
		require.NotContains(t, evPem.MessageRedacted, secret, "msg=%q", evPem.MessageRedacted)
	}

	evBadIdent := scrubRows[5]
	require.Empty(t, evBadIdent.Event, "broad event identifier with slash/colon/plus must be rejected")
	require.Empty(t, evBadIdent.ErrorCode, "broad error_code with slash/colon must be rejected")
	require.Empty(t, evBadIdent.ToolName, "broad tool_name with slash/colon/plus must be rejected")
	require.Empty(t, evBadIdent.ModelID, "URL in model_id must be rejected")
	for _, secret := range []string{"c2VjcmV0OnB3", "AKIAIOSFODNN7EXAMPLE", "ghp_12345678901234567890123456", "AIzaSyD-1234567890abcdef1234567", "xoxb-1234567890-abcdef"} {
		require.NotContains(t, evBadIdent.MessageRedacted, secret, "msg=%q", evBadIdent.MessageRedacted)
	}

	// Verify admin GraphQL kikiTelemetrySummary returns zero errors, includes the legacy row,
	// and never leaks legacy or new secrets (or client_id).
	adminToken, err := auth.GenerateJWTToken(ctx, owner)
	require.NoError(t, err)
	rawQ, _ := json.Marshal(map[string]any{"query": `{kikiTelemetrySummary(hours:24){totalCount recentEvents{id event errorCode toolName modelID messageRedacted}}}`})
	gReq := httptest.NewRequest(http.MethodPost, "/admin/graphql", bytes.NewReader(rawQ))
	gReq.Header.Set("Content-Type", "application/json")
	gReq.Header.Set("Authorization", "Bearer "+adminToken)
	gReq.Header.Set("X-Project-ID", fmt.Sprintf("gid://axonhub/Project/%d", group.ID))
	gRec := httptest.NewRecorder()
	router.ServeHTTP(gRec, gReq)
	require.Equal(t, http.StatusOK, gRec.Code, gRec.Body.String())
	var sumResp struct {
		Data   struct{ KikiTelemetrySummary objects.KikiTelemetrySummary }
		Errors json.RawMessage
	}
	require.NoError(t, json.Unmarshal(gRec.Body.Bytes(), &sumResp))
	require.Empty(t, sumResp.Errors, gRec.Body.String())
	require.Equal(t, 7, sumResp.Data.KikiTelemetrySummary.TotalCount)
	var legacyEvent *objects.KikiTelemetryEventItem
	for _, ev := range sumResp.Data.KikiTelemetrySummary.RecentEvents {
		if ev.ErrorCode == "legacy_err" {
			legacyEvent = ev
			break
		}
	}
	require.NotNil(t, legacyEvent, "legacy DB row must be returned by kikiTelemetrySummary")
	require.Contains(t, legacyEvent.MessageRedacted, "legacy")
	require.Contains(t, legacyEvent.MessageRedacted, "<path>")
	for _, secret := range []string{"bGVnYWN5OnNlY3JldA==", "oldsecret", "client(Alice)", "legacy.docx", "private-client-uuid", "dXNlcjpwYXNz", "supersecret"} {
		require.NotContains(t, gRec.Body.String(), secret)
	}

	// 3. Defect 3: Event with invalid or overlength nonblank kiki_version/os/arch inside a batch
	//    with valid batch-root defaults must inherit normalized batch defaults ("0.7.0", "windows", "amd64").
	overlengthModel := strings.Repeat("m", 127) + "/tail"
	overlengthVer := "0.7.0-" + strings.Repeat("x", 57) + ".1"
	recInherit := postTel(map[string]any{
		"schema_version": 1,
		"kiki_version":   "0.7.0",
		"os":             "win32",
		"arch":           "x64",
		"events": []map[string]any{
			{
				"category":     "api",
				"event":        "api_error",
				"error_code":   "timeout",
				"kiki_version": "not a valid version!!",
				"os":           "plan9??",
				"arch":         "bogus",
			},
			{
				"category":     "api",
				"event":        "api_error",
				"error_code":   "overlength_fallback",
				"kiki_version": overlengthVer,
				"model_id":     overlengthModel,
				"os":           "plan9??",
				"arch":         "bogus",
			},
			{
				"category":     "api",
				"event":        "api_error",
				"error_code":   "valid_override",
				"kiki_version": "0.7.1-rc.1",
				"os":           "darwin",
				"arch":         "arm64",
			},
		},
	})
	require.Equal(t, http.StatusAccepted, recInherit.Code, recInherit.Body.String())

	inheritRows := db.KikiTelemetryEvent.Query().Order(ent.Desc("id")).Limit(3).AllX(ctx)
	require.Len(t, inheritRows, 3)
	// Order descending: valid_override (0), overlength_fallback (1), timeout (2).
	require.Equal(t, "0.7.1-rc.1", inheritRows[0].KikiVersion)
	require.Equal(t, "darwin", inheritRows[0].Os)
	require.Equal(t, "arm64", inheritRows[0].Arch)

	require.Equal(t, "0.7.0", inheritRows[1].KikiVersion, "overlength event kiki_version must inherit valid batch kiki_version")
	require.Empty(t, inheritRows[1].ModelID, "overlength model_id must be rejected instead of truncated")
	require.Equal(t, "windows", inheritRows[1].Os)
	require.Equal(t, "amd64", inheritRows[1].Arch)

	require.Equal(t, "0.7.0", inheritRows[2].KikiVersion, "invalid nonblank event kiki_version must inherit valid batch kiki_version")
	require.Equal(t, "windows", inheritRows[2].Os, "invalid nonblank event os must inherit normalized batch os")
	require.Equal(t, "amd64", inheritRows[2].Arch, "invalid nonblank event arch must inherit normalized batch arch")

	// Unsupported schema_version returns 400.
	recBadSchema := postTel(map[string]any{
		"schema_version": 2,
		"events":         []map[string]any{{"category": "api", "event": "api_error"}},
	})
	require.Equal(t, http.StatusBadRequest, recBadSchema.Code)
}
