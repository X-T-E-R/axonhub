package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/ent/enttest"
	entmodel "github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/internal/server/portalgql"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

// F-03: the alias deliberately has no association. Both directories must follow
// its mapped target, just like the real authenticated inference pipeline.
func TestPortalCatalogKeyMappingHTTPAndRevocation(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:portal-catalog-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	u := db.User.Create().SetEmail("catalog@example.test").SetPassword("synthetic").SetAccessMode(user.AccessModePortal).SaveX(ctx)
	var callsA, callsB atomic.Int32
	makeRoute := func(name, requestModel string, calls *atomic.Int32) (*ent.Channel, *biz.Channel) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			require.Equal(t, "provider-"+name, body["model"])
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"resp_%s","object":"response","model":"provider-%s","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`, name, name)
		}))
		t.Cleanup(upstream.Close)
		ch := db.Channel.Create().SetName(name).SetType(channel.TypeOpenaiResponses).SetBaseURL(upstream.URL).
			SetCredentials(objects.ChannelCredentials{APIKey: "synthetic"}).SetSupportedModels([]string{"provider-" + name}).SetDefaultTestModel(requestModel).
			SetSettings(&objects.ChannelSettings{ModelMappings: []objects.ModelMapping{{From: requestModel, To: "provider-" + name}}}).SaveX(ctx)
		outbound, err := responses.NewOutboundTransformer(upstream.URL, "synthetic")
		require.NoError(t, err)
		return ch, &biz.Channel{Channel: ch, Outbound: outbound}
	}
	a, routeA := makeRoute("a", "target", &callsA)
	b, routeB := makeRoute("b", "alternate", &callsB)
	profile := func(ids []string, channelIDs []int) *objects.ProjectProfiles {
		return &objects.ProjectProfiles{ActiveProfile: "active", Profiles: []objects.ProjectProfile{{Name: "active", ModelIDs: &ids, ChannelIDs: channelIDs}}}
	}
	allowedModels, allowedChannels := []string{"alias", "target", "alternate"}, []int{a.ID, b.ID}
	g := db.Project.Create().SetName("Catalog group").SetProfiles(profile(allowedModels, allowedChannels)).SaveX(ctx)
	db.UserProject.Create().SetUserID(u.ID).SetProjectID(g.ID).SaveX(ctx)
	k := db.APIKey.Create().SetName("Catalog key").SetKey("ah-catalog-synthetic").SetType(apikey.TypePersonal).SetPortalManaged(true).SetUserID(u.ID).SetProjectID(g.ID).
		SetProfiles(&objects.APIKeyProfiles{ActiveProfile: "p", Profiles: []objects.APIKeyProfile{{Name: "p", ModelIDs: []string{"alias"}, ModelMappings: []objects.ModelMapping{{From: "alias", To: "target"}}}}}).SaveX(ctx)
	createModel := func(id string, associations []*objects.ModelAssociation) *ent.Model {
		return db.Model.Create().SetModelID(id).SetName(id).SetType(entmodel.TypeChat).SetStatus(entmodel.StatusEnabled).SetDeveloper("synthetic").SetIcon("OpenAI").SetGroup("catalog").
			SetModelCard(&objects.ModelCard{Limit: objects.ModelCardLimit{Context: 1024}}).SetSettings(&objects.ModelSettings{Associations: associations}).SaveX(ctx)
	}
	alias := createModel("alias", nil)
	db.Model.UpdateOne(alias).SetName("Public alias").SetType(entmodel.TypeEmbedding).SetModelCard(&objects.ModelCard{Vision: true, Limit: objects.ModelCardLimit{Context: 999}}).SaveX(ctx)
	createModel("target", []*objects.ModelAssociation{
		{Type: "channel_model", ChannelModel: &objects.ChannelModelAssociation{ChannelID: a.ID, ModelID: "target"}},
		{Type: "channel_model", ChannelModel: &objects.ChannelModelAssociation{ChannelID: b.ID, ModelID: "alternate"}},
	})
	channels := biz.NewChannelServiceForTest(db)
	defer channels.Stop()
	channels.SetEnabledChannelsForTest([]*biz.Channel{routeA, routeB})
	cache := xcache.Config{Mode: xcache.ModeMemory}
	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("synthetic-catalog-jwt").SaveX(ctx)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users})
	models := biz.NewModelService(biz.ModelServiceParams{Ent: db, SystemService: system, ChannelService: channels})
	portal := biz.NewPortalService(biz.PortalServiceParams{Ent: db, Models: models})
	db.DataStorage.Create().SetName("primary").SetDescription("synthetic").SetType(datastorage.TypeDatabase).SetPrimary(true).SetSettings(&objects.DataStorageSettings{}).SaveX(ctx)
	quota := biz.NewQuotaService(db, system)
	usage := biz.NewUsageLogService(db, system, channels)
	storage := &biz.DataStorageService{AbstractService: &biz.AbstractService{}, SystemService: system, Cache: xcache.NewFromConfig[ent.DataStorage](cache)}
	requests := biz.NewRequestService(db, system, usage, storage, biz.NewLiveStreamRegistry())
	selector := orchestrator.NewDefaultSelector(channels, models, system)
	processor := orchestrator.NewChatCompletionOrchestrator(channels, selector, requests, httpclient.NewHttpClient(), responses.NewInboundTransformer(), system, usage, nil, quota, nil, nil, orchestrator.NewChannelLimiterManager(), nil)
	processor.PromptProtecter = nil
	processor.PromptProvider = wsPromptProvider{}
	handler := &ChatCompletionHandlers{ChatCompletionOrchestrator: processor}
	pgql := portalgql.NewGraphqlHandlers(portal, users)
	openai := &OpenAIHandlers{ModelService: models, SystemService: system, EntClient: db}
	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.POST("/v1/responses", middleware.WithAPIKeyConfig(auth, nil), handler.ChatCompletion)
	router.GET("/v1/models", middleware.WithAPIKeyConfig(auth, nil), openai.ListModels)
	router.POST("/portal/graphql", middleware.WithJWTAuth(auth), func(c *gin.Context) { pgql.Graphql.ServeHTTP(c.Writer, c.Request) })
	jwt, err := auth.GenerateJWTToken(ctx, u)
	require.NoError(t, err)
	serve := func(method, path, credential, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+credential)
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		return rec
	}
	checkedTemplates := false
	checkMetadata := func(m *objects.PortalModel) {
		t.Helper()
		require.Equal(t, "alias", m.ID)
		require.Equal(t, "Public alias", m.Name)
		require.Equal(t, "chat", m.Type)
		require.False(t, m.Vision)
		require.NotNil(t, m.ContextLength)
		require.Equal(t, 1024, *m.ContextLength)
		require.Equal(t, []string{"openai/responses"}, m.APIFormats)
	}
	checkDirectories := func(names ...string) {
		t.Helper()
		rec := serve("GET", "/v1/models", k.Key, "")
		require.Equal(t, 200, rec.Code, rec.Body.String())
		var compatibility struct{ Data []OpenAIModel }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &compatibility))
		query := fmt.Sprintf(`{"query":"{models(projectID:%d,keyID:%d,type:\"chat\"){id name type vision contextLength apiFormats} modelChannels(projectID:%d,keyID:%d,type:\"chat\"){id name models{id name type vision contextLength apiFormats}}}"}`, g.ID, k.ID, g.ID, k.ID)
		rec = serve("POST", "/portal/graphql", jwt, query)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		var body struct {
			Data struct {
				Models        []*objects.PortalModel
				ModelChannels []*objects.PortalModelChannel
			}
			Errors json.RawMessage
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Empty(t, body.Errors, rec.Body.String())
		var actualNames []string
		for _, ch := range body.Data.ModelChannels {
			actualNames = append(actualNames, ch.Name)
			require.True(t, strings.HasPrefix(ch.ID, "family-"))
			require.NotEqual(t, "a", ch.Name, "raw internal channel names must not leak to portal")
			require.NotEqual(t, "b", ch.Name, "raw internal channel names must not leak to portal")
			require.Len(t, ch.Models, 1)
			checkMetadata(ch.Models[0])
		}
		if len(names) > 0 {
			require.Equal(t, []string{"synthetic"}, actualNames, "portal modelChannels groups by developer/family")
			require.Len(t, compatibility.Data, 1)
			require.Equal(t, "alias", compatibility.Data[0].ID)
			require.Len(t, body.Data.Models, 1)
			checkMetadata(body.Data.Models[0])
			if node := os.Getenv("AXON_PORTAL_NODE"); node != "" && !checkedTemplates {
				payload, err := json.Marshal(map[string]any{"model": body.Data.Models[0], "channels": body.Data.ModelChannels})
				require.NoError(t, err)
				command := exec.Command(node, "../../../integration_test/portal/mapped_model_client.mjs")
				command.Stdin = bytes.NewReader(payload)
				output, err := command.CombinedOutput()
				require.NoError(t, err, string(output))
				t.Log(string(output))
				checkedTemplates = true
			}
		} else {
			require.Empty(t, actualNames)
			require.Empty(t, compatibility.Data)
			require.Empty(t, body.Data.Models)
		}
	}
	invoke := func(allowed bool) {
		t.Helper()
		before := callsA.Load() + callsB.Load()
		rec := serve("POST", "/v1/responses", k.Key, `{"model":"alias","input":"synthetic"}`)
		if allowed {
			require.Equal(t, 200, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), `"id":"resp_`)
			require.Contains(t, rec.Body.String(), `"model":"alias"`)
			require.Equal(t, before+1, callsA.Load()+callsB.Load())
		} else {
			require.NotEqual(t, 200, rec.Code, rec.Body.String())
			require.Equal(t, before, callsA.Load()+callsB.Load(), "revoked routes must never reach upstream")
		}
	}
	// Warm the selector cache with both candidates, then change only the group.
	require.Contains(t, routeA.GetModelEntries(), "target")
	require.Contains(t, routeB.GetModelEntries(), "alternate")
	key, err := biz.RefreshAPIKeyAuthorization(ctx, db, k.Key)
	require.NoError(t, err)
	candidates, err := selector.Select(contexts.WithAPIKey(ctx, key), &llm.Request{Model: "target", RequestType: llm.RequestTypeChat, APIFormat: llm.APIFormatOpenAIResponse})
	require.NoError(t, err)
	require.Len(t, candidates, 2)
	checkDirectories("a", "b")
	invoke(true)
	// Per-entry upper boundary removes alternate but leaves target callable.
	db.Project.UpdateOne(g).SetProfiles(profile([]string{"alias", "target"}, allowedChannels)).SaveX(ctx)
	beforeB := callsB.Load()
	checkDirectories("a")
	invoke(true)
	require.Equal(t, beforeB, callsB.Load())
	// Removing the target itself rejects even though alternate is still allowed.
	db.Project.UpdateOne(g).SetProfiles(profile([]string{"alias", "alternate"}, allowedChannels)).SaveX(ctx)
	checkDirectories()
	invoke(false)
	// With only B allowed, inference and directories remain usable; removing B
	// too leaves a valid non-empty group profile but no eligible target route.
	db.Project.UpdateOne(g).SetProfiles(profile(allowedModels, []int{b.ID})).SaveX(ctx)
	beforeA := callsA.Load()
	checkDirectories("b")
	invoke(true)
	require.Equal(t, beforeA, callsA.Load())
	db.Project.UpdateOne(g).SetProfiles(profile([]string{"alias", "target"}, []int{b.ID})).SaveX(ctx)
	checkDirectories()
	invoke(false)
}

// Task42 PRD acceptance: portal subscription keys are native personal keys bound
// to project_id without copying channel tags or model allowlists; they inherit
// the Project active profile across portal directories, /v1/models, live
// inference candidates, and existing /raw paths, self-created keys can only
// narrow, and portal reads/writes never mutate models or channels tables.
func TestPortalGroupChannelTagInheritanceAndReadOnlyProjection(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:portal-group-inherit-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)

	var callsSharedLLM, callsRenLLM, callsCaoLLM, callsSharedRaw, callsRenRaw atomic.Int32

	makeAnthropicChannel := func(name, modelID string, tags []string, calls *atomic.Int32) (*ent.Channel, *biz.Channel) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"msg_%s","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":"ok-%s"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`, name, modelID, name)
		}))
		t.Cleanup(upstream.Close)
		ch := db.Channel.Create().
			SetName(name).
			SetType(channel.TypeAnthropic).
			SetStatus(channel.StatusEnabled).
			SetBaseURL(upstream.URL).
			SetCredentials(objects.ChannelCredentials{APIKey: "synthetic"}).
			SetSupportedModels([]string{modelID}).
			SetDefaultTestModel(modelID).
			SetTags(tags).
			SaveX(ctx)
		outbound, err := anthropic.NewOutboundTransformer(upstream.URL, "synthetic")
		require.NoError(t, err)
		return ch, &biz.Channel{Channel: ch, Outbound: outbound}
	}

	makeResponsesChannel := func(name, modelID string, tags []string, calls *atomic.Int32) (*ent.Channel, *biz.Channel) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"resp_%s","object":"response","model":%q,"status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`, name, modelID)
		}))
		t.Cleanup(upstream.Close)
		ch := db.Channel.Create().
			SetName(name).
			SetType(channel.TypeOpenaiResponses).
			SetStatus(channel.StatusEnabled).
			SetBaseURL(upstream.URL).
			SetCredentials(objects.ChannelCredentials{APIKey: "synthetic"}).
			SetSupportedModels([]string{modelID}).
			SetDefaultTestModel(modelID).
			SetTags(tags).
			SaveX(ctx)
		outbound, err := responses.NewOutboundTransformer(upstream.URL, "synthetic")
		require.NoError(t, err)
		return ch, &biz.Channel{Channel: ch, Outbound: outbound}
	}

	makeRawChannel := func(name, resource string, tags []string, calls *atomic.Int32) (*ent.Channel, *biz.Channel) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"ok":true,"resource":%q}`, resource)
		}))
		t.Cleanup(upstream.Close)
		ch := db.Channel.Create().
			SetName(name).
			SetType(channel.TypeOpenai).
			SetStatus(channel.StatusEnabled).
			SetBaseURL(upstream.URL).
			SetCredentials(objects.ChannelCredentials{APIKey: "raw-upstream-secret"}).
			SetSupportedModels([]string{resource}).
			SetDefaultTestModel(resource).
			SetTags(tags).
			SetSettings(&objects.ChannelSettings{
				RawHTTP: &objects.ChannelRawHTTP{
					Enabled:    true,
					Resource:   resource,
					AuthType:   "header",
					AuthHeader: "x-api-key",
				},
			}).
			SaveX(ctx)
		return ch, &biz.Channel{Channel: ch}
	}

	// Channels: shared across both groups, Ren-only, and Cao-only.
	// Deliberately zero rows in `models` table to prove pure channel-derived projection.
	_, sharedRoute := makeAnthropicChannel("shared-swe", "swe-2.1", []string{"我们组", "共享曹"}, &callsSharedLLM)
	_, renOnlyRoute := makeResponsesChannel("ren-gpt", "gpt-6.2-sol", []string{"我们组"}, &callsRenLLM)
	_, caoOnlyRoute := makeAnthropicChannel("cao-gemini", "gemini-4-neon", []string{"共享曹"}, &callsCaoLLM)
	sharedRawEnt, sharedRawRoute := makeRawChannel("shared-exa", "exa", []string{"我们组", "共享曹"}, &callsSharedRaw)
	renRawEnt, renRawRoute := makeRawChannel("ren-tavily", "tavily", []string{"我们组"}, &callsRenRaw)

	// Two native Projects whose active profiles carry channel tags + explicit model upper bounds.
	renModels := []string{"swe-2.1", "gpt-6.2-sol", "exa", "tavily"}
	renGroup := db.Project.Create().
		SetName("任组").
		SetProfiles(&objects.ProjectProfiles{
			ActiveProfile: "default",
			Profiles: []objects.ProjectProfile{{
				Name:        "default",
				ChannelTags: []string{"我们组"},
				ModelIDs:    &renModels,
			}},
		}).
		SaveX(ctx)

	caoModels := []string{"swe-2.1", "gemini-4-neon", "exa"}
	caoGroup := db.Project.Create().
		SetName("曹组").
		SetProfiles(&objects.ProjectProfiles{
			ActiveProfile: "default",
			Profiles: []objects.ProjectProfile{{
				Name:        "default",
				ChannelTags: []string{"共享曹"},
				ModelIDs:    &caoModels,
			}},
		}).
		SaveX(ctx)

	renUser := db.User.Create().SetEmail("ren@example.test").SetPassword("synthetic").SetAccessMode(user.AccessModePortal).SaveX(ctx)
	caoUser := db.User.Create().SetEmail("cao@example.test").SetPassword("synthetic").SetAccessMode(user.AccessModePortal).SaveX(ctx)
	db.UserProject.Create().SetUserID(renUser.ID).SetProjectID(renGroup.ID).SaveX(ctx)
	db.UserProject.Create().SetUserID(caoUser.ID).SetProjectID(caoGroup.ID).SaveX(ctx)

	channels := biz.NewChannelServiceForTest(db)
	defer channels.Stop()
	channels.SetEnabledChannelsForTest([]*biz.Channel{sharedRoute, renOnlyRoute, caoOnlyRoute, sharedRawRoute, renRawRoute})

	cache := xcache.Config{Mode: xcache.ModeMemory}
	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("synthetic-group-inherit-secret").SaveX(ctx)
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

	db.DataStorage.Create().SetName("primary").SetDescription("synthetic").SetType(datastorage.TypeDatabase).SetPrimary(true).SetSettings(&objects.DataStorageSettings{}).SaveX(ctx)
	usage := biz.NewUsageLogService(db, system, channels)
	storage := &biz.DataStorageService{AbstractService: &biz.AbstractService{}, SystemService: system, Cache: xcache.NewFromConfig[ent.DataStorage](cache)}
	requests := biz.NewRequestService(db, system, usage, storage, biz.NewLiveStreamRegistry())
	selector := orchestrator.NewDefaultSelector(channels, models, system)
	anthOrch := orchestrator.NewChatCompletionOrchestrator(channels, selector, requests, httpclient.NewHttpClient(), anthropic.NewInboundTransformer(), system, usage, nil, quota, nil, nil, orchestrator.NewChannelLimiterManager(), nil)
	anthOrch.PromptProtecter = nil
	anthOrch.PromptProvider = wsPromptProvider{}
	respOrch := orchestrator.NewChatCompletionOrchestrator(channels, selector, requests, httpclient.NewHttpClient(), responses.NewInboundTransformer(), system, usage, nil, quota, nil, nil, orchestrator.NewChannelLimiterManager(), nil)
	respOrch.PromptProtecter = nil
	respOrch.PromptProvider = wsPromptProvider{}

	anthHandler := &ChatCompletionHandlers{ChatCompletionOrchestrator: anthOrch}
	respHandler := &ChatCompletionHandlers{ChatCompletionOrchestrator: respOrch}
	rawHandler := NewRawHTTPHandlers(RawHTTPHandlersParams{ChannelService: channels, Ent: db, SystemService: system})
	pgql := portalgql.NewGraphqlHandlers(portal, users)
	openai := &OpenAIHandlers{ModelService: models, SystemService: system, EntClient: db}

	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	router.POST("/v1/messages", middleware.WithAPIKeyConfig(auth, nil), anthHandler.ChatCompletion)
	router.POST("/v1/responses", middleware.WithAPIKeyConfig(auth, nil), respHandler.ChatCompletion)
	router.GET("/v1/models", middleware.WithAPIKeyConfig(auth, nil), openai.ListModels)
	router.POST("/raw/:channelID/*path", middleware.WithAPIKeyConfig(auth, nil), rawHandler.Proxy)
	router.POST("/portal/graphql", middleware.WithJWTAuth(auth), func(c *gin.Context) { pgql.Graphql.ServeHTTP(c.Writer, c.Request) })

	// Snapshot models & channels counts before any portal operations.
	require.Equal(t, 0, db.Model.Query().CountX(ctx))
	channelCountBefore := db.Channel.Query().CountX(ctx)
	require.Equal(t, 5, channelCountBefore)

	// 1. Issue default subscription keys via real portal_subscription.go path (no copied tags/models).
	renCtx := contexts.WithUser(ctx, renUser)
	caoCtx := contexts.WithUser(ctx, caoUser)
	renSubView, err := portal.EnsureSubscription(renCtx, renGroup.ID)
	require.NoError(t, err)
	caoSubView, err := portal.EnsureSubscription(caoCtx, caoGroup.ID)
	require.NoError(t, err)

	renSubKey := db.APIKey.GetX(ctx, renSubView.KeyID)
	caoSubKey := db.APIKey.GetX(ctx, caoSubView.KeyID)
	for _, tc := range []struct {
		key       *ent.APIKey
		projectID int
		wantTags  []string
	}{
		{renSubKey, renGroup.ID, []string{"我们组"}},
		{caoSubKey, caoGroup.ID, []string{"共享曹"}},
	} {
		require.Equal(t, apikey.TypePersonal, tc.key.Type)
		require.True(t, tc.key.PortalManaged)
		require.Equal(t, tc.projectID, tc.key.ProjectID)
		ap := tc.key.GetActiveProfile()
		require.NotNil(t, ap)
		require.Equal(t, tc.wantTags, ap.ChannelTags, "portal subscription key must explicitly carry its group channel tags")
		require.Equal(t, objects.ChannelTagsMatchModeAny, ap.ChannelTagsMatchMode)
		require.Empty(t, ap.ChannelIDs, "default subscription key must not copy project channel IDs")
		require.Empty(t, ap.ModelIDs, "default subscription key must not copy project model allowlist")
	}

	renJWT, err := auth.GenerateJWTToken(ctx, renUser)
	require.NoError(t, err)
	caoJWT, err := auth.GenerateJWTToken(ctx, caoUser)
	require.NoError(t, err)

	serve := func(method, targetPath, credential, body string) *closeNotifyRecorder {
		r := httptest.NewRequest(method, targetPath, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+credential)
		r.Header.Set("Content-Type", "application/json")
		rec := newCloseNotifyRecorder()
		router.ServeHTTP(rec, r)
		return rec
	}

	assertConsistentCatalog := func(jwtToken string, groupID int, key *ent.APIKey, wantAllIDs []string, wantSeriesFormats map[string][]string) {
		t.Helper()
		// A. /v1/models
		rec := serve(http.MethodGet, "/v1/models", key.Key, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var v1Models struct{ Data []OpenAIModel }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v1Models))
		v1IDs := make([]string, 0, len(v1Models.Data))
		for _, m := range v1Models.Data {
			v1IDs = append(v1IDs, m.ID)
		}
		sort.Strings(v1IDs)
		sortedWant := append([]string(nil), wantAllIDs...)
		sort.Strings(sortedWant)
		require.Equal(t, sortedWant, v1IDs, "/v1/models must match authorized catalog")

		// B. Portal GraphQL models + modelChannels + poolQuotas (live apiFormats + family grouping without ent.Model rows)
		q := fmt.Sprintf(`{"query":"{models(projectID:%d,keyID:%d){id developer apiFormats} modelChannels(projectID:%d,keyID:%d){id name models{id}} poolQuotas(projectID:%d){slug title models apiFormats expectedQuota whenToUse}}"}`, groupID, key.ID, groupID, key.ID, groupID)
		rec = serve(http.MethodPost, "/portal/graphql", jwtToken, q)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var gqlResp struct {
			Data struct {
				Models        []*objects.PortalModel
				ModelChannels []*objects.PortalModelChannel
				PoolQuotas    []*objects.PortalSeriesQuota
			}
			Errors json.RawMessage
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &gqlResp))
		require.Empty(t, gqlResp.Errors, rec.Body.String())

		portalIDs := make([]string, 0, len(gqlResp.Data.Models))
		for _, m := range gqlResp.Data.Models {
			portalIDs = append(portalIDs, m.ID)
			require.NotEmpty(t, m.Developer, "channel-backed model %s must infer family developer without ent.Model row", m.ID)
		}
		sort.Strings(portalIDs)
		require.Equal(t, sortedWant, portalIDs, "portal models directory must match /v1/models")

		for _, fam := range gqlResp.Data.ModelChannels {
			require.NotEqual(t, "family-other", fam.ID, "known channel-backed models must group into real families, not family-other")
		}

		if wantSeriesFormats != nil {
			gotSeries := map[string]*objects.PortalSeriesQuota{}
			for _, sq := range gqlResp.Data.PoolQuotas {
				gotSeries[sq.Slug] = sq
			}
			require.Len(t, gotSeries, len(wantSeriesFormats), "poolQuotas must only project authorized series")
			for slug, wantFmts := range wantSeriesFormats {
				sq, ok := gotSeries[slug]
				require.True(t, ok, "expected series %s in poolQuotas", slug)
				require.Equal(t, wantFmts, sq.APIFormats, "live apiFormats for series %s", slug)
				if slug == "swe-2-1" {
					require.Equal(t, "SWE-2.1", sq.Title)
					require.Contains(t, sq.ExpectedQuota, "限时提供至 2026-12-19")
					require.NotContains(t, sq.ExpectedQuota, "免费")
					require.NotContains(t, sq.WhenToUse, "免费")
				}
			}
		}
	}

	// 2. Directory + /v1/models + live apiFormats parity for Ren vs Cao.
	assertConsistentCatalog(
		renJWT, renGroup.ID, renSubKey,
		[]string{"swe-2.1", "gpt-6.2-sol", "exa", "tavily"},
		map[string][]string{
			"swe-2-1": {"anthropic/messages"},
			"sol":     {"openai/responses"},
		},
	)
	assertConsistentCatalog(
		caoJWT, caoGroup.ID, caoSubKey,
		[]string{"swe-2.1", "gemini-4-neon", "exa"},
		map[string][]string{
			"swe-2-1": {"anthropic/messages"},
			"g4n":     {"anthropic/messages"},
		},
	)

	// 3. Real end-to-end HTTP inference pipeline (selectCandidates + GroupAccessSelector +
	// WithChannelTagsFilterSelector): positive (shared & own-only) and negative (other-group-only).
	rec := serve(http.MethodPost, "/v1/messages", renSubKey.Key, `{"model":"swe-2.1","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int32(1), callsSharedLLM.Load())

	rec = serve(http.MethodPost, "/v1/responses", renSubKey.Key, `{"model":"gpt-6.2-sol","input":"hi"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int32(1), callsRenLLM.Load())

	beforeCaoCalls := callsCaoLLM.Load()
	rec = serve(http.MethodPost, "/v1/messages", renSubKey.Key, `{"model":"gemini-4-neon","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	require.NotEqual(t, http.StatusOK, rec.Code, "Ren key must not invoke Cao-only model")
	require.Equal(t, beforeCaoCalls, callsCaoLLM.Load())

	rec = serve(http.MethodPost, "/v1/messages", caoSubKey.Key, `{"model":"swe-2.1","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int32(2), callsSharedLLM.Load())

	rec = serve(http.MethodPost, "/v1/messages", caoSubKey.Key, `{"model":"gemini-4-neon","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int32(1), callsCaoLLM.Load())

	beforeRenCalls := callsRenLLM.Load()
	rec = serve(http.MethodPost, "/v1/responses", caoSubKey.Key, `{"model":"gpt-6.2-sol","input":"hi"}`)
	require.NotEqual(t, http.StatusOK, rec.Code, "Cao key must not invoke Ren-only model")
	require.Equal(t, beforeRenCalls, callsRenLLM.Load())

	// 4. Existing Raw HTTP path authorization parity (shared exa allowed for both; Ren-only tavily allowed for Ren, 403 for Cao).
	rec = serve(http.MethodPost, fmt.Sprintf("/raw/%d/search", sharedRawEnt.ID), renSubKey.Key, `{"q":"test"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rec = serve(http.MethodPost, fmt.Sprintf("/raw/%d/search", sharedRawEnt.ID), caoSubKey.Key, `{"q":"test"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int32(2), callsSharedRaw.Load())

	rec = serve(http.MethodPost, fmt.Sprintf("/raw/%d/search", renRawEnt.ID), renSubKey.Key, `{"q":"test"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int32(1), callsRenRaw.Load())
	rec = serve(http.MethodPost, fmt.Sprintf("/raw/%d/search", renRawEnt.ID), caoSubKey.Key, `{"q":"test"}`)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Equal(t, int32(1), callsRenRaw.Load(), "unauthorized Raw request must never reach upstream")

	// 5. Self-created portal keys can ONLY narrow within group authorization.
	_, err = portal.CreateKey(renCtx, renGroup.ID, objects.PortalKeyInput{
		Name:     "expand-attempt",
		ModelIDs: []string{"gemini-4-neon"},
	})
	require.Error(t, err, "self-created key must reject models outside group authorization")

	narrowDTO, err := portal.CreateKey(renCtx, renGroup.ID, objects.PortalKeyInput{
		Name:     "swe-only",
		ModelIDs: []string{"swe-2.1"},
	})
	require.NoError(t, err)
	narrowKey := db.APIKey.GetX(ctx, narrowDTO.ID)
	require.Equal(t, []string{"我们组"}, narrowKey.GetActiveProfile().ChannelTags)
	require.Equal(t, objects.ChannelTagsMatchModeAny, narrowKey.GetActiveProfile().ChannelTagsMatchMode)
	// UpdateKey must preserve the group's channel tags while updating narrowing models.
	_, err = portal.UpdateKey(renCtx, narrowDTO.ID, objects.PortalKeyInput{
		Name:     "swe-only-renamed",
		ModelIDs: []string{"swe-2.1"},
	})
	require.NoError(t, err)
	narrowKey = db.APIKey.GetX(ctx, narrowDTO.ID)
	require.Equal(t, []string{"我们组"}, narrowKey.GetActiveProfile().ChannelTags)
	assertConsistentCatalog(renJWT, renGroup.ID, narrowKey, []string{"swe-2.1"}, nil)
	rec = serve(http.MethodPost, fmt.Sprintf("/raw/%d/search", sharedRawEnt.ID), narrowKey.Key, `{"q":"blocked"}`)
	require.Equal(t, http.StatusForbidden, rec.Code, "narrowed key must block excluded raw resource")

	// 6. Shared invite code (`amgroup_in_zju`) routes `ren-group` -> Ren Project (`我们组`) and
	// `cao-group` -> Cao Project (`共享曹`), while pinned single-group invites block cross-group escalation.
	ownerAdmin := db.User.Create().SetEmail("owner@example.test").SetPassword("synthetic").SetIsOwner(true).SetScopes([]string{"*"}).SaveX(ctx)
	ownerCtx := contexts.WithUser(ctx, ownerAdmin)
	_, err = auth.SetInvitationRegistration(ownerCtx, true)
	require.NoError(t, err)
	sharedInv, err := auth.CreateRegistrationInvite(ownerCtx, objects.RegistrationInviteInput{
		ProjectID: renGroup.ID,
		Code:      "amgroup_in_zju",
		MaxUses:   100,
		Cohort:    "lab-core",
		Note:      "shared lab invite",
	})
	require.NoError(t, err)

	require.NoError(t, auth.RegisterWithInvite(ctx, objects.RegistrationInput{
		Email:           "ren-signup@example.test",
		Password:        "LabPass2026!",
		ConfirmPassword: "LabPass2026!",
		FullName:        "王小明",
		LabGroup:        "ren-group",
		InviteCode:      sharedInv.Code,
	}))
	require.NoError(t, auth.RegisterWithInvite(ctx, objects.RegistrationInput{
		Email:           "cao-signup@example.test",
		Password:        "LabPass2026!",
		ConfirmPassword: "LabPass2026!",
		FullName:        "李小红",
		LabGroup:        "cao-group",
		InviteCode:      sharedInv.Code,
	}))

	renSignedUser := db.User.Query().Where(user.EmailEQ("ren-signup@example.test")).OnlyX(ctx)
	caoSignedUser := db.User.Query().Where(user.EmailEQ("cao-signup@example.test")).OnlyX(ctx)
	require.Equal(t, "ren-group", renSignedUser.Cohort)
	require.Equal(t, "cao-group", caoSignedUser.Cohort)

	renSignedKey := db.APIKey.Query().Where(apikey.UserIDEQ(renSignedUser.ID)).OnlyX(ctx)
	caoSignedKey := db.APIKey.Query().Where(apikey.UserIDEQ(caoSignedUser.ID)).OnlyX(ctx)
	require.Equal(t, renGroup.ID, renSignedKey.ProjectID)
	require.Equal(t, caoGroup.ID, caoSignedKey.ProjectID, "cao-group signup on shared amgroup_in_zju must bind to Cao Project (共享曹)")
	require.Equal(t, []string{"我们组"}, renSignedKey.GetActiveProfile().ChannelTags)
	require.Equal(t, []string{"共享曹"}, caoSignedKey.GetActiveProfile().ChannelTags)

	pinnedCaoInv, err := auth.CreateRegistrationInvite(ownerCtx, objects.RegistrationInviteInput{
		ProjectID: caoGroup.ID,
		Code:      "cao_only_invite",
		MaxUses:   5,
		Cohort:    "cao-group",
	})
	require.NoError(t, err)
	require.ErrorIs(t, auth.RegisterWithInvite(ctx, objects.RegistrationInput{
		Email:           "escalate@example.test",
		Password:        "LabPass2026!",
		ConfirmPassword: "LabPass2026!",
		FullName:        "测试越权",
		LabGroup:        "ren-group",
		InviteCode:      pinnedCaoInv.Code,
	}), biz.ErrRegistrationInput)

	// 7. Portal operations must never write to models or channels tables.
	require.Equal(t, 0, db.Model.Query().CountX(ctx), "portal operations must never insert into models table")
	require.Equal(t, channelCountBefore, db.Channel.Query().CountX(ctx), "portal operations must never insert/delete channels")
}
