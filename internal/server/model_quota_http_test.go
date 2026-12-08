package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/api"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/gql"
	"github.com/looplj/axonhub/internal/server/gql/openapi"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/internal/server/portalgql"
	"github.com/looplj/axonhub/llm/httpclient"
)

type modelQuotaHTTPFixture struct {
	ctx           context.Context
	portalCtx     context.Context
	db            *ent.Client
	server        *httptest.Server
	upstreamCalls atomic.Int32
	keyService    *biz.APIKeyService
	projService   *biz.ProjectService
	authService   *biz.AuthService
	adminToken    string
	portalToken   string
	openAPIKey    string
	groupProj     *ent.Project
	selfUseProj   *ent.Project
	channelID     int
	memberKey     *ent.APIKey
	teamKey       *ent.APIKey
	selfUseKey    *ent.APIKey
}

func newModelQuotaHTTPFixture(t *testing.T) *modelQuotaHTTPFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)

	f := &modelQuotaHTTPFixture{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.upstreamCalls.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &payload)
		if payload.Model == "" {
			payload.Model = "claude-opus-5-5"
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1700000000,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`, payload.Model)
	}))
	t.Cleanup(upstream.Close)

	f.db = enttest.NewEntClient(t, "sqlite3", "file:model-quota-http-"+uuid.NewString()+"?mode=memory&_fk=1")
	t.Cleanup(func() { require.NoError(t, f.db.Close()) })
	f.ctx = ent.NewContext(authz.WithTestBypass(t.Context()), f.db)

	f.db.DataStorage.Create().
		SetName("primary").SetDescription("test primary").
		SetType(datastorage.TypeDatabase).SetPrimary(true).SetStatus(datastorage.StatusActive).
		SetSettings(&objects.DataStorageSettings{}).SaveX(f.ctx)

	cache := xcache.Config{Mode: xcache.ModeMemory}
	system := biz.NewSystemService(biz.SystemServiceParams{CacheConfig: cache, Ent: f.db})
	require.NoError(t, system.SetSecretKey(f.ctx, "synthetic-model-quota-jwt-signing-key"))
	require.NoError(t, system.SetGeneralSettings(f.ctx, biz.SystemGeneralSettings{Timezone: "Asia/Shanghai"}))

	ch := f.db.Channel.Create().
		SetType(channel.TypeOpenai).SetStatus(channel.StatusEnabled).SetName("mock-openai").
		SetBaseURL(upstream.URL + "/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "synthetic-upstream-key"}).
		SetSupportedModels([]string{"claude-opus-5-5", "claude-opus-4-6", "gemini-4-neon"}).
		SetDefaultTestModel("claude-opus-5-5").
		SetSettings(&objects.ChannelSettings{Proxy: &httpclient.ProxyConfig{Type: httpclient.ProxyTypeDisabled}}).
		SaveX(f.ctx)
	f.channelID = ch.ID

	adminUser := f.db.User.Create().
		SetEmail("admin-mq@example.test").SetPassword("synthetic").
		SetIsOwner(true).SetAccessMode(user.AccessModeLegacy).SetStatus(user.StatusActivated).SaveX(f.ctx)
	f.ctx = contexts.WithUser(f.ctx, adminUser)
	portalUser := f.db.User.Create().
		SetEmail("member-mq@example.test").SetPassword("synthetic").
		SetIsOwner(false).SetAccessMode(user.AccessModePortal).SetStatus(user.StatusActivated).SaveX(f.ctx)
	f.portalCtx = contexts.WithUser(f.ctx, portalUser)

	allowedModels := []string{"claude-opus-5-5", "claude-opus-4-6", "gemini-4-neon", "opus-alias"}
	baseProjProfiles := &objects.ProjectProfiles{
		ActiveProfile: "default",
		Profiles: []objects.ProjectProfile{{
			Name:       "default",
			ChannelIDs: []int{f.channelID},
			ModelIDs:   &allowedModels,
		}},
	}
	f.groupProj = f.db.Project.Create().SetName("Lab Group").SetStatus(project.StatusActive).SetProfiles(baseProjProfiles.Clone()).SaveX(f.ctx)
	f.selfUseProj = f.db.Project.Create().SetName("Self Use").SetStatus(project.StatusActive).SetProfiles(baseProjProfiles.Clone()).SaveX(f.ctx)
	f.db.UserProject.Create().SetUserID(adminUser.ID).SetProjectID(f.groupProj.ID).SaveX(f.ctx)
	f.db.UserProject.Create().SetUserID(adminUser.ID).SetProjectID(f.selfUseProj.ID).SaveX(f.ctx)
	f.db.UserProject.Create().SetUserID(portalUser.ID).SetProjectID(f.groupProj.ID).SaveX(f.ctx)
	f.db.UserProject.Create().SetUserID(portalUser.ID).SetProjectID(f.selfUseProj.ID).SaveX(f.ctx)

	f.memberKey = f.db.APIKey.Create().
		SetName("member-key").SetKey("ah-mq-member-key-001").
		SetType(apikey.TypePersonal).SetPortalManaged(true).SetStatus(apikey.StatusEnabled).
		SetUserID(portalUser.ID).SetProjectID(f.groupProj.ID).
		SetScopes([]string{string(scopes.ScopeReadChannels), string(scopes.ScopeWriteRequests)}).
		SaveX(f.ctx)
	f.teamKey = f.db.APIKey.Create().
		SetName("team-key").SetKey("ah-mq-team-key-001").
		SetType(apikey.TypeUser).SetStatus(apikey.StatusEnabled).
		SetUserID(adminUser.ID).SetProjectID(f.groupProj.ID).
		SetScopes([]string{string(scopes.ScopeReadChannels), string(scopes.ScopeWriteRequests)}).
		SaveX(f.ctx)
	f.selfUseKey = f.db.APIKey.Create().
		SetName("self-use-key").SetKey("ah-mq-selfuse-key-001").
		SetType(apikey.TypePersonal).SetPortalManaged(true).SetStatus(apikey.StatusEnabled).
		SetUserID(portalUser.ID).SetProjectID(f.selfUseProj.ID).
		SetScopes([]string{string(scopes.ScopeReadChannels), string(scopes.ScopeWriteRequests)}).
		SaveX(f.ctx)
	openAPIKeyRow := f.db.APIKey.Create().
		SetName("openapi-sa").SetKey("ah-mq-openapi-key-001").
		SetType(apikey.TypeServiceAccount).SetStatus(apikey.StatusEnabled).
		SetUserID(adminUser.ID).SetProjectID(f.groupProj.ID).
		SetScopes([]string{string(scopes.ScopeReadAPIKeys), string(scopes.ScopeWriteAPIKeys)}).
		SaveX(f.ctx)
	f.openAPIKey = openAPIKeyRow.Key

	f.projService = biz.NewProjectService(biz.ProjectServiceParams{CacheConfig: cache, Ent: f.db})
	f.keyService = biz.NewAPIKeyService(biz.APIKeyServiceParams{CacheConfig: cache, Ent: f.db, ProjectService: f.projService, KeyPrefix: "ah"})
	t.Cleanup(f.keyService.Stop)
	users := biz.NewUserService(biz.UserServiceParams{CacheConfig: cache, Ent: f.db})
	f.authService = biz.NewAuthService(biz.AuthServiceParams{
		Ent:           f.db,
		APIKeyService: f.keyService,
		SystemService: system,
		UserService:   users,
		CacheConfig:   cache,
	})

	var err error
	f.adminToken, err = f.authService.GenerateJWTToken(f.ctx, adminUser)
	require.NoError(t, err)
	f.portalToken, err = f.authService.GenerateJWTToken(f.ctx, portalUser)
	require.NoError(t, err)

	hc := httpclient.NewHttpClient()
	t.Cleanup(hc.CloseIdleConnections)
	channels := biz.NewChannelService(biz.ChannelServiceParams{CacheConfig: cache, Ent: f.db, SystemService: system, WebhookNotifier: biz.NewWebhookNotifier(system, hc), HttpClient: hc})
	t.Cleanup(channels.Stop)
	require.NoError(t, channels.ReloadEnabledChannelsCache(f.ctx))

	models := biz.NewModelService(biz.ModelServiceParams{ChannelService: channels, SystemService: system, Ent: f.db})
	selector := orchestrator.NewDefaultSelector(channels, models, system)
	storage := biz.NewDataStorageService(biz.DataStorageServiceParams{SystemService: system, CacheConfig: cache, Client: f.db})
	usage := biz.NewUsageLogService(f.db, system, channels)
	live := biz.NewLiveStreamRegistry()
	requests := biz.NewRequestService(f.db, system, usage, storage, live)
	prompts := biz.NewPromptService(biz.PromptServiceParams{Ent: f.db})
	protection := biz.NewPromptProtectionRuleService(biz.PromptProtectionRuleServiceParams{CacheConfig: cache, Ent: f.db})
	t.Cleanup(protection.Stop)
	quota := biz.NewQuotaService(f.db, system)
	traces := biz.NewTraceService(biz.TraceServiceParams{Ent: f.db, RequestService: requests})
	tmplSvc := biz.NewAPIKeyProfileTemplateService(biz.APIKeyProfileTemplateServiceParams{Ent: f.db})
	portalSvc := biz.NewPortalService(biz.PortalServiceParams{Ent: f.db, Keys: f.keyService, Models: models, Quota: quota, System: system, Auth: f.authService, Users: users})

	openaiHandlers := api.NewOpenAIHandlers(api.OpenAIHandlersParams{
		AuthService: f.authService, ChannelService: channels, ModelService: models,
		DefaultSelector: selector, RequestService: requests, SystemService: system, UsageLogService: usage,
		PromptService: prompts, PromptProtectionRuleService: protection, QuotaService: quota,
		HttpClient: hc, LiveStreamRegistry: live, ChannelLimiterManager: orchestrator.NewChannelLimiterManager(), Client: f.db,
	})
	adminGQL := gql.NewGraphqlHandlers(gql.Dependencies{
		Ent: f.db, AuthService: f.authService, APIKeyService: f.keyService, UserService: users,
		SystemService: system, ChannelService: channels, RequestService: requests, ProjectService: f.projService,
		DataStorageService: storage, UsageLogService: usage, ModelService: models, QuotaService: quota,
		APIKeyProfileTemplateService: tmplSvc, HttpClient: hc,
	})
	openAPIGQL := openapi.NewGraphqlHandlers(openapi.Dependencies{
		Ent: f.db, APIKeyService: f.keyService, APIKeyProfileTemplateService: tmplSvc, QuotaService: quota,
	})
	portalGQL := portalgql.NewGraphqlHandlers(portalSvc, users)

	gateway := New(Config{Debug: true, RequestTimeout: 5 * time.Second, LLMRequestTimeout: 5 * time.Second})
	ipAccess, err := middleware.NewIPAccessControlConfig(false, nil, "")
	require.NoError(t, err)
	SetupRoutes(gateway, Handlers{
		OpenAI:         openaiHandlers,
		Graphql:        adminGQL,
		OpenAPIGraphql: openAPIGQL,
		PortalGraphql:  portalGQL,
		RawHTTP:        api.NewRawHTTPHandlers(api.RawHTTPHandlersParams{ChannelService: channels, Ent: f.db}),
	}, f.db, Services{
		TraceService:  traces,
		ThreadService: biz.NewThreadService(f.db, traces),
		AuthService:   f.authService,
		SystemService: system,
	}, ipAccess)

	f.server = httptest.NewServer(gateway.Engine)
	t.Cleanup(f.server.Close)
	return f
}

func (f *modelQuotaHTTPFixture) postJSON(t *testing.T, path, bearer string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, f.server.URL+path, bytes.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := f.server.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, data
}

func (f *modelQuotaHTTPFixture) chatRequest(t *testing.T, apiKeyStr, model string) (int, []byte) {
	t.Helper()
	return f.postJSON(t, "/v1/chat/completions", apiKeyStr, nil, map[string]any{
		"model":    model,
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
}

func (f *modelQuotaHTTPFixture) seedUsage(t *testing.T, keyID, projectID int, model string, tokens int64) {
	t.Helper()
	now := time.Now().UTC().Add(-2 * time.Minute)
	f.db.UsageLog.Create().
		SetRequestID(int(uuid.New().ID() % 10000000)).
		SetAPIKeyID(keyID).SetProjectID(projectID).SetChannelID(1).
		SetModelID(model).
		SetPromptTokens(tokens).SetCompletionTokens(0).SetTotalTokens(tokens).SetTotalCost(0.1).
		SetCreatedAt(now).SaveX(f.ctx)
}

func TestModelQuota_HTTPPipeline_And_GraphQL_EndToEnd(t *testing.T) {
	f := newModelQuotaHTTPFixture(t)

	// Seed 500 tokens on claude-opus-4-6 and 100 tokens on gemini-4-neon for memberKey.
	f.seedUsage(t, f.memberKey.ID, f.groupProj.ID, "claude-opus-4-6", 500)
	f.seedUsage(t, f.memberKey.ID, f.groupProj.ID, "gemini-4-neon", 100)

	// 1. Configure Project-level modelQuotas via Admin GraphQL:
	//    - Rule 1 (enforce, calendar week): claude-opus-* <= 500 tokens, label "Opus 周额度"
	//    - Rule 2 (enforce, rolling 7d):    claude-opus-* <= 1000 tokens
	//    - Rule 3 (shadow, calendar week):  gemini-4-neon <= 10 tokens (already exceeded: 100 >= 10)
	groupGID := fmt.Sprintf("gid://axonhub/%s/%d", ent.TypeProject, f.groupProj.ID)
	teamKeyGID := fmt.Sprintf("gid://axonhub/%s/%d", ent.TypeAPIKey, f.teamKey.ID)
	adminHeaders := map[string]string{"X-Project-ID": groupGID}

	status, body := f.postJSON(t, "/admin/graphql", f.adminToken, adminHeaders, map[string]any{
		"query": `mutation($id: ID!, $input: UpdateProjectProfilesInput!) {
			updateProjectProfiles(id: $id, input: $input) {
				id
				profiles {
					activeProfile
					profiles {
						name
						modelQuotas {
							label
							mode
							modelIDs
							quota {
								totalTokens
								period {
									type
									calendarDuration { unit }
									pastDuration { value unit }
								}
							}
						}
					}
				}
			}
		}`,
		"variables": map[string]any{
			"id": groupGID,
			"input": map[string]any{
				"activeProfile": "default",
				"profiles": []map[string]any{{
					"name":       "default",
					"channelIDs": []int{f.channelID},
					"modelIDs":   []string{"claude-opus-5-5", "claude-opus-4-6", "gemini-4-neon", "opus-alias"},
					"modelQuotas": []map[string]any{
						{
							"label":    "Opus 周额度",
							"mode":     "enforce",
							"modelIDs": []string{"claude-opus-*"},
							"quota": map[string]any{
								"totalTokens": 500,
								"period": map[string]any{
									"type":             "calendar_duration",
									"calendarDuration": map[string]any{"unit": "week"},
								},
							},
						},
						{
							"label":    "Opus 滚动7天",
							"mode":     "enforce",
							"modelIDs": []string{"claude-opus-*"},
							"quota": map[string]any{
								"totalTokens": 1000,
								"period": map[string]any{
									"type":         "past_duration",
									"pastDuration": map[string]any{"value": 7, "unit": "day"},
								},
							},
						},
						{
							"label":    "Gemini Shadow",
							"mode":     "shadow",
							"modelIDs": []string{"gemini-4-neon"},
							"quota": map[string]any{
								"totalTokens": 10,
								"period": map[string]any{
									"type":             "calendar_duration",
									"calendarDuration": map[string]any{"unit": "week"},
								},
							},
						},
					},
				}},
			},
		},
	})
	require.Equal(t, http.StatusOK, status, string(body))
	require.NotContains(t, string(body), `"errors"`, string(body))
	require.Contains(t, string(body), `"Opus 周额度"`)

	// 2. Scenario A: claude-opus-5-5 hits project glob claude-opus-* (500/500 used) -> 403 quota_exceeded + resets at + 0 upstream calls!
	status, body = f.chatRequest(t, f.memberKey.Key, "claude-opus-5-5")
	require.Equal(t, http.StatusForbidden, status, string(body))
	require.Contains(t, string(body), "quota_exceeded")
	require.Contains(t, string(body), "Opus 周额度")
	require.Contains(t, string(body), "resets at ")
	require.EqualValues(t, 0, f.upstreamCalls.Load(), "blocked request must never reach mock upstream")

	// 3. Scenario A (cont): gemini-4-neon exceeds shadow rule (100 >= 10), MUST still be allowed (200) and hit mock upstream!
	status, body = f.chatRequest(t, f.memberKey.Key, "gemini-4-neon")
	require.Equal(t, http.StatusOK, status, string(body))
	require.EqualValues(t, 1, f.upstreamCalls.Load())

	// 4. Scenario B: Dual-window AND — raise weekly limit to 2000, tighten rolling 7d limit to 500 -> still 403 (0 extra upstream calls).
	allowedModels := []string{"claude-opus-5-5", "claude-opus-4-6", "gemini-4-neon", "opus-alias"}
	_, err := f.projService.UpdateProjectProfiles(f.ctx, f.groupProj.ID, objects.ProjectProfiles{
		ActiveProfile: "default",
		Profiles: []objects.ProjectProfile{{
			Name:       "default",
			ChannelIDs: []int{f.channelID},
			ModelIDs:   &allowedModels,
			ModelQuotas: []objects.APIKeyModelQuota{
				{
					Label:    "Opus Weekly High",
					ModelIDs: []string{"claude-opus-*"},
					Quota: &objects.APIKeyQuota{
						TotalTokens: lo.ToPtr(int64(2000)),
						Period: objects.APIKeyQuotaPeriod{
							Type:             objects.APIKeyQuotaPeriodTypeCalendarDuration,
							CalendarDuration: &objects.APIKeyQuotaCalendarDuration{Unit: objects.APIKeyQuotaCalendarDurationUnitWeek},
						},
					},
				},
				{
					Label:    "Opus Rolling Tight",
					ModelIDs: []string{"claude-opus-*"},
					Quota: &objects.APIKeyQuota{
						TotalTokens: lo.ToPtr(int64(500)),
						Period: objects.APIKeyQuotaPeriod{
							Type:         objects.APIKeyQuotaPeriodTypePastDuration,
							PastDuration: &objects.APIKeyQuotaPastDuration{Value: 7, Unit: objects.APIKeyQuotaPastDurationUnitDay},
						},
					},
				},
				{
					Label:    "Gemini Shadow",
					Mode:     objects.APIKeyQuotaModeShadow,
					ModelIDs: []string{"gemini-4-neon"},
					Quota: &objects.APIKeyQuota{
						TotalTokens: lo.ToPtr(int64(10)),
						Period: objects.APIKeyQuotaPeriod{
							Type:             objects.APIKeyQuotaPeriodTypeCalendarDuration,
							CalendarDuration: &objects.APIKeyQuotaCalendarDuration{Unit: objects.APIKeyQuotaCalendarDurationUnitWeek},
						},
					},
				},
			},
		}},
	})
	require.NoError(t, err)

	status, body = f.chatRequest(t, f.memberKey.Key, "claude-opus-5-5")
	require.Equal(t, http.StatusForbidden, status, string(body))
	require.Contains(t, string(body), "Opus Rolling Tight")
	require.EqualValues(t, 1, f.upstreamCalls.Load())

	// 5. Scenario C: ModelMappings alias (`opus-alias` -> `claude-opus-5-5`) must be blocked AFTER applyModelMapping.
	_, err = f.keyService.UpdateAPIKeyProfiles(f.portalCtx, f.memberKey.ID, objects.APIKeyProfiles{
		ActiveProfile: "default",
		Profiles: []objects.APIKeyProfile{{
			Name:          "default",
			ModelMappings: []objects.ModelMapping{{From: "opus-alias", To: "claude-opus-5-5"}},
		}},
	})
	require.NoError(t, err)

	status, body = f.chatRequest(t, f.memberKey.Key, "opus-alias")
	require.Equal(t, http.StatusForbidden, status, string(body))
	require.Contains(t, string(body), "Opus Rolling Tight")
	require.EqualValues(t, 1, f.upstreamCalls.Load())

	// 6. Scenario D1: Key-level override with active boost (base 400 + boost 300 = 700 > 500 used) -> 200!
	future := time.Now().UTC().Add(2 * time.Hour)
	_, err = f.keyService.UpdateAPIKeyProfiles(f.portalCtx, f.memberKey.ID, objects.APIKeyProfiles{
		ActiveProfile: "default",
		Profiles: []objects.APIKeyProfile{{
			Name:          "default",
			ModelMappings: []objects.ModelMapping{{From: "opus-alias", To: "claude-opus-5-5"}},
			ModelQuotas: []objects.APIKeyModelQuota{{
				Label:    "Key Boosted Opus",
				ModelIDs: []string{"claude-opus-*"},
				Quota: &objects.APIKeyQuota{
					TotalTokens: lo.ToPtr(int64(400)),
					Period: objects.APIKeyQuotaPeriod{
						Type:             objects.APIKeyQuotaPeriodTypeCalendarDuration,
						CalendarDuration: &objects.APIKeyQuotaCalendarDuration{Unit: objects.APIKeyQuotaCalendarDurationUnitWeek},
					},
				},
				Boost: &objects.APIKeyQuotaBoost{
					TotalTokens: lo.ToPtr(int64(300)),
					ExpiresAt:   &future,
				},
			}},
		}},
	})
	require.NoError(t, err)

	// Query Portal GQL & Admin GQL & OpenAPI GQL while active boost is in place!
	// 6a. Portal GQL personalModelQuotas(projectID)
	status, body = f.postJSON(t, "/portal/graphql", f.portalToken, nil, map[string]any{
		"query": `query($pid: Int!) {
			personalModelQuotas(projectID: $pid) {
				keyID
				keyName
				label
				mode
				modelIDs
				totalTokens
				usedTokens
				cost
				usedCost
				periodType
				periodUnit
				resetAt
				boostExpiresAt
			}
		}`,
		"variables": map[string]any{"pid": f.groupProj.ID},
	})
	require.Equal(t, http.StatusOK, status, string(body))
	require.NotContains(t, string(body), `"errors"`, string(body))
	var portalResp struct {
		Data struct {
			PersonalModelQuotas []struct {
				KeyID          int      `json:"keyID"`
				KeyName        string   `json:"keyName"`
				Label          string   `json:"label"`
				Mode           string   `json:"mode"`
				ModelIDs       []string `json:"modelIDs"`
				TotalTokens    *int64   `json:"totalTokens"`
				UsedTokens     int64    `json:"usedTokens"`
				Cost           *string  `json:"cost"`
				UsedCost       string   `json:"usedCost"`
				PeriodType     string   `json:"periodType"`
				PeriodUnit     string   `json:"periodUnit"`
				ResetAt        *string  `json:"resetAt"`
				BoostExpiresAt *string  `json:"boostExpiresAt"`
			} `json:"personalModelQuotas"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &portalResp))
	// Must contain ONLY the active key-level enforce rule (NOT the project shadow rule).
	require.Len(t, portalResp.Data.PersonalModelQuotas, 1)
	pq := portalResp.Data.PersonalModelQuotas[0]
	require.Equal(t, f.memberKey.ID, pq.KeyID)
	require.Equal(t, "Key Boosted Opus", pq.Label)
	require.Equal(t, "enforce", pq.Mode)
	require.NotNil(t, pq.TotalTokens)
	require.Equal(t, int64(700), *pq.TotalTokens)
	require.Equal(t, int64(500), pq.UsedTokens)
	require.Nil(t, pq.Cost)
	require.Empty(t, pq.UsedCost)
	require.Equal(t, "calendar_duration", pq.PeriodType)
	require.Equal(t, "week", pq.PeriodUnit)
	require.NotNil(t, pq.ResetAt)
	require.NotNil(t, pq.BoostExpiresAt)

	// 6b. Admin GQL updateAPIKeyProfiles + apiKeyModelQuotaUsages + apiKeyQuotaUsages on teamKey (TypeUser)
	f.seedUsage(t, f.teamKey.ID, f.groupProj.ID, "claude-opus-5-5", 250)
	status, body = f.postJSON(t, "/admin/graphql", f.adminToken, adminHeaders, map[string]any{
		"query": `mutation($id: ID!, $input: UpdateAPIKeyProfilesInput!) {
			updateAPIKeyProfiles(id: $id, input: $input) {
				id
				profiles {
					activeProfile
					profiles {
						name
						modelQuotas {
							label
							mode
							modelIDs
							boost { totalTokens expiresAt }
							quota {
								totalTokens
								tokenWeights { input output cacheRead cacheWrite }
								period { type calendarDuration { unit } }
							}
						}
					}
				}
			}
		}`,
		"variables": map[string]any{
			"id": teamKeyGID,
			"input": map[string]any{
				"activeProfile": "default",
				"profiles": []map[string]any{{
					"name": "default",
					"modelQuotas": []map[string]any{{
						"label":    "Team Boosted Opus",
						"mode":     "enforce",
						"modelIDs": []string{"claude-opus-*"},
						"quota": map[string]any{
							"totalTokens":  400,
							"tokenWeights": map[string]any{"input": 1.0, "output": 4.0, "cacheRead": 0.1, "cacheWrite": 1.25},
							"period": map[string]any{
								"type":             "calendar_duration",
								"calendarDuration": map[string]any{"unit": "week"},
							},
						},
						"boost": map[string]any{
							"totalTokens": 300,
							"expiresAt":   future.Format(time.RFC3339),
						},
					}},
				}},
			},
		},
	})
	require.Equal(t, http.StatusOK, status, string(body))
	require.NotContains(t, string(body), `"errors"`, string(body))
	require.Contains(t, string(body), `"Team Boosted Opus"`)

	status, body = f.postJSON(t, "/admin/graphql", f.adminToken, adminHeaders, map[string]any{
		"query": `query($id: ID!) {
			apiKeyModelQuotaUsages(apiKeyId: $id) {
				source
				label
				mode
				modelIDs
				excludedModelIDs
				quota { totalTokens }
				usage { totalTokens }
				boostExpiresAt
			}
		}`,
		"variables": map[string]any{"id": teamKeyGID},
	})
	require.Equal(t, http.StatusOK, status, string(body))
	require.NotContains(t, string(body), `"errors"`, string(body))
	require.Contains(t, string(body), `"Team Boosted Opus"`)
	require.Contains(t, string(body), `"api_key"`)
	require.Contains(t, string(body), `"totalTokens":700`)
	require.Contains(t, string(body), `"excludedModelIDs":[]`)

	// 6c. OpenAPI GQL apiKeyModelQuotaUsages
	status, body = f.postJSON(t, "/openapi/v1/graphql", f.openAPIKey, nil, map[string]any{
		"query": `query($key: String!) {
			apiKeyModelQuotaUsages(key: $key) {
				source
				label
				mode
				modelIDs
				excludedModelIDs
				quota { totalTokens }
				usage { totalTokens }
			}
		}`,
		"variables": map[string]any{"key": f.teamKey.Key},
	})
	require.Equal(t, http.StatusOK, status, string(body))
	require.NotContains(t, string(body), `"errors"`, string(body))
	require.Contains(t, string(body), `"Team Boosted Opus"`)
	require.Contains(t, string(body), `"excludedModelIDs":[]`)

	// Active boost allows claude-opus-5-5 -> 200!
	status, body = f.chatRequest(t, f.memberKey.Key, "claude-opus-5-5")
	require.Equal(t, http.StatusOK, status, string(body))
	require.EqualValues(t, 2, f.upstreamCalls.Load())

	// 7. Scenario D2: Expired boost reverts effective limit to 400 <= 500 -> 403 (0 extra upstream calls).
	past := time.Now().UTC().Add(-time.Minute)
	_, err = f.keyService.UpdateAPIKeyProfiles(f.portalCtx, f.memberKey.ID, objects.APIKeyProfiles{
		ActiveProfile: "default",
		Profiles: []objects.APIKeyProfile{{
			Name: "default",
			ModelQuotas: []objects.APIKeyModelQuota{{
				Label:    "Key Expired Boost Opus",
				ModelIDs: []string{"claude-opus-*"},
				Quota: &objects.APIKeyQuota{
					TotalTokens: lo.ToPtr(int64(400)),
					Period: objects.APIKeyQuotaPeriod{
						Type:             objects.APIKeyQuotaPeriodTypeCalendarDuration,
						CalendarDuration: &objects.APIKeyQuotaCalendarDuration{Unit: objects.APIKeyQuotaCalendarDurationUnitWeek},
					},
				},
				Boost: &objects.APIKeyQuotaBoost{
					TotalTokens: lo.ToPtr(int64(300)),
					ExpiresAt:   &past,
				},
			}},
		}},
	})
	require.NoError(t, err)

	status, body = f.chatRequest(t, f.memberKey.Key, "claude-opus-5-5")
	require.Equal(t, http.StatusForbidden, status, string(body))
	require.Contains(t, string(body), "Key Expired Boost Opus")
	require.EqualValues(t, 2, f.upstreamCalls.Load())

	// 8. Scenario D3: Key-level unlimited: true exempts project limit -> 200 & disappears from Portal personalModelQuotas!
	_, err = f.keyService.UpdateAPIKeyProfiles(f.portalCtx, f.memberKey.ID, objects.APIKeyProfiles{
		ActiveProfile: "default",
		Profiles: []objects.APIKeyProfile{{
			Name: "default",
			ModelQuotas: []objects.APIKeyModelQuota{{
				ModelIDs:  []string{"claude-opus-*"},
				Unlimited: true,
			}},
		}},
	})
	require.NoError(t, err)

	status, body = f.chatRequest(t, f.memberKey.Key, "claude-opus-5-5")
	require.Equal(t, http.StatusOK, status, string(body))
	require.EqualValues(t, 3, f.upstreamCalls.Load())

	// Portal personalModelQuotas must now return [] (opus exempted, gemini is shadow).
	status, body = f.postJSON(t, "/portal/graphql", f.portalToken, nil, map[string]any{
		"query":     `query($pid: Int!) { personalModelQuotas(projectID: $pid) { keyID label } }`,
		"variables": map[string]any{"pid": f.groupProj.ID},
	})
	require.Equal(t, http.StatusOK, status, string(body))
	require.JSONEq(t, `{"data":{"personalModelQuotas":[]}}`, string(body))

	// 9. Scenario E: Unrestricted self-use project passes 200 and Portal returns [].
	status, body = f.chatRequest(t, f.selfUseKey.Key, "claude-opus-5-5")
	require.Equal(t, http.StatusOK, status, string(body))
	require.EqualValues(t, 4, f.upstreamCalls.Load())

	status, body = f.postJSON(t, "/portal/graphql", f.portalToken, nil, map[string]any{
		"query":     `query($pid: Int!) { personalModelQuotas(projectID: $pid) { keyID } }`,
		"variables": map[string]any{"pid": f.selfUseProj.ID},
	})
	require.Equal(t, http.StatusOK, status, string(body))
	require.JSONEq(t, `{"data":{"personalModelQuotas":[]}}`, string(body))

	// 10. F1 Regression: Saving unlimited: true without mode (and direct-DB legacy mode:"") via /admin/graphql
	//     must ALWAYS serialize mode as valid enum "enforce" (never "") and quota as null.
	status, body = f.postJSON(t, "/admin/graphql", f.adminToken, adminHeaders, map[string]any{
		"query": `mutation($id: ID!, $input: UpdateAPIKeyProfilesInput!) {
			updateAPIKeyProfiles(id: $id, input: $input) {
				id
				profiles {
					profiles {
						name
						modelQuotas {
							label
							mode
							unlimited
							modelIDs
							quota { totalTokens }
						}
					}
				}
			}
		}`,
		"variables": map[string]any{
			"id": teamKeyGID,
			"input": map[string]any{
				"activeProfile": "default",
				"profiles": []map[string]any{{
					"name": "default",
					"modelQuotas": []map[string]any{{
						"label":     "Opus VIP",
						"modelIDs":  []string{"claude-opus-5-5"},
						"unlimited": true,
					}},
				}},
			},
		},
	})
	require.Equal(t, http.StatusOK, status, string(body))
	require.NotContains(t, string(body), `"errors"`, string(body))
	require.NotContains(t, string(body), `"mode":""`, string(body))
	require.Contains(t, string(body), `"mode":"enforce"`)
	require.Contains(t, string(body), `"unlimited":true`)
	require.Contains(t, string(body), `"quota":null`)

	// Read back via Admin GQL node query (and simulate legacy direct-DB row with mode: "").
	f.db.APIKey.UpdateOneID(f.teamKey.ID).SetProfiles(&objects.APIKeyProfiles{
		ActiveProfile: "default",
		Profiles: []objects.APIKeyProfile{{
			Name: "default",
			ModelQuotas: []objects.APIKeyModelQuota{{
				Label:     "Legacy Empty Mode",
				ModelIDs:  []string{"claude-opus-5-5"},
				Unlimited: true,
				Mode:      "",
			}},
		}},
	}).SaveX(f.ctx)
	status, body = f.postJSON(t, "/admin/graphql", f.adminToken, adminHeaders, map[string]any{
		"query": `query($id: ID!) {
			node(id: $id) {
				... on APIKey {
					profiles {
						profiles {
							modelQuotas {
								label
								mode
								unlimited
								quota { totalTokens }
							}
						}
					}
				}
			}
		}`,
		"variables": map[string]any{"id": teamKeyGID},
	})
	require.Equal(t, http.StatusOK, status, string(body))
	require.NotContains(t, string(body), `"errors"`, string(body))
	require.NotContains(t, string(body), `"mode":""`, string(body))
	require.Contains(t, string(body), `"mode":"enforce"`)
	require.Contains(t, string(body), `"quota":null`)

	// 11. F2 Regression: Project glob claude-opus-* + Key exact override/exemption on claude-opus-5-5.
	//     Project authorizes both claude-opus-5-5 and claude-opus-4-6 -> Portal returns project rule with excludedModelIDs:["claude-opus-5-5"].
	_, err = f.keyService.UpdateAPIKeyProfiles(f.portalCtx, f.memberKey.ID, objects.APIKeyProfiles{
		ActiveProfile: "default",
		Profiles: []objects.APIKeyProfile{{
			Name: "default",
			ModelQuotas: []objects.APIKeyModelQuota{{
				ModelIDs:  []string{"claude-opus-5-5"},
				Unlimited: true,
			}},
		}},
	})
	require.NoError(t, err)

	status, body = f.postJSON(t, "/portal/graphql", f.portalToken, nil, map[string]any{
		"query": `query($pid: Int!) {
			personalModelQuotas(projectID: $pid) {
				label
				modelIDs
				excludedModelIDs
				totalTokens
			}
		}`,
		"variables": map[string]any{"pid": f.groupProj.ID},
	})
	require.Equal(t, http.StatusOK, status, string(body))
	require.NotContains(t, string(body), `"errors"`, string(body))
	var f2Resp struct {
		Data struct {
			PersonalModelQuotas []struct {
				Label            string   `json:"label"`
				ModelIDs         []string `json:"modelIDs"`
				ExcludedModelIDs []string `json:"excludedModelIDs"`
				TotalTokens      *int64   `json:"totalTokens"`
			} `json:"personalModelQuotas"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &f2Resp))
	require.Len(t, f2Resp.Data.PersonalModelQuotas, 2)
	for _, row := range f2Resp.Data.PersonalModelQuotas {
		require.Equal(t, []string{"claude-opus-*"}, row.ModelIDs)
		require.Equal(t, []string{"claude-opus-5-5"}, row.ExcludedModelIDs)
	}

	// Now shrink Project authorized models so only claude-opus-5-5 matches claude-opus-* -> Portal must omit both project rules!
	onlyOneOpus := []string{"claude-opus-5-5", "gemini-4-neon"}
	_, err = f.projService.UpdateProjectProfiles(f.ctx, f.groupProj.ID, objects.ProjectProfiles{
		ActiveProfile: "default",
		Profiles: []objects.ProjectProfile{{
			Name:       "default",
			ChannelIDs: []int{f.channelID},
			ModelIDs:   &onlyOneOpus,
			ModelQuotas: []objects.APIKeyModelQuota{{
				Label:    "Project Opus Weekly",
				ModelIDs: []string{"claude-opus-*"},
				Quota: &objects.APIKeyQuota{
					TotalTokens: lo.ToPtr(int64(50_000_000)),
					Period: objects.APIKeyQuotaPeriod{
						Type:             objects.APIKeyQuotaPeriodTypeCalendarDuration,
						CalendarDuration: &objects.APIKeyQuotaCalendarDuration{Unit: objects.APIKeyQuotaCalendarDurationUnitWeek},
					},
				},
			}},
		}},
	})
	require.NoError(t, err)

	status, body = f.postJSON(t, "/portal/graphql", f.portalToken, nil, map[string]any{
		"query":     `query($pid: Int!) { personalModelQuotas(projectID: $pid) { label modelIDs excludedModelIDs } }`,
		"variables": map[string]any{"pid": f.groupProj.ID},
	})
	require.Equal(t, http.StatusOK, status, string(body))
	require.JSONEq(t, `{"data":{"personalModelQuotas":[]}}`, string(body))
}
