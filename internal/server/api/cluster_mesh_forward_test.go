package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/ent/enttest"
	entmodel "github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/cluster"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

// TestClusterMeshForward_OneHopInferenceSSEAndRawHTTP proves that 3 httptest
// AxonHub nodes ("lag" control + "gcp-nailong-usw1" peer + "gcp-kiki-usw1" peer)
// forward POST /v1/messages, SSE POST /v1/responses, and POST /raw/:id/search
// seamlessly in 1 hop over PeerMeshURLs while preventing 2-hop loops and
// stripping untrusted external X-Axon-Mesh-Hop headers.
func TestClusterMeshForward_OneHopInferenceSSEAndRawHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:mesh-forward-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	cache := xcache.Config{Mode: xcache.ModeMemory}

	db.DataStorage.Create().
		SetName("primary").
		SetDescription("mesh test primary").
		SetType(datastorage.TypeDatabase).
		SetPrimary(true).
		SetSettings(&objects.DataStorageSettings{}).
		SaveX(ctx)

	var anthropicHits, responsesHits, rawHits atomic.Int32

	// Upstream mock 1: Anthropic Messages (owned by gcp-nailong-usw1).
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anthropicHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_mesh_1","type":"message","role":"assistant","model":"gemini-4-neon","content":[{"type":"text","text":"hello-from-nailong"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":3}}`)
	}))
	defer anthropicUpstream.Close()

	// Upstream mock 2: OpenAI Responses SSE streaming (owned by gcp-kiki-usw1).
	responsesUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responsesHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"from-kiki\"}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_mesh_1\",\"object\":\"response\",\"model\":\"gpt-6.2-sol\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":2,\"total_tokens\":7}}}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer responsesUpstream.Close()

	// Upstream mock 3: Raw HTTP Exa search (owned by gcp-nailong-usw1).
	rawUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawHits.Add(1)
		require.Equal(t, "/search", r.URL.Path)
		require.Equal(t, "exa-upstream-secret", r.Header.Get("x-api-key"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"results":[{"title":"Axon Mesh Search"}]}`)
	}))
	defer rawUpstream.Close()

	// Create Ent channels and models shared across the cluster DB.
	chNailong := db.Channel.Create().
		SetName("nailong-gemini").
		SetType(channel.TypeAnthropic).
		SetStatus(channel.StatusEnabled).
		SetBaseURL(anthropicUpstream.URL).
		SetCredentials(objects.ChannelCredentials{APIKey: "nailong-upstream-key"}).
		SetSupportedModels([]string{"gemini-4-neon"}).
		SetDefaultTestModel("gemini-4-neon").
		SaveX(ctx)
	chKiki := db.Channel.Create().
		SetName("kiki-codex").
		SetType(channel.TypeOpenaiResponses).
		SetStatus(channel.StatusEnabled).
		SetBaseURL(responsesUpstream.URL).
		SetCredentials(objects.ChannelCredentials{APIKey: "kiki-upstream-key"}).
		SetSupportedModels([]string{"gpt-6.2-sol"}).
		SetDefaultTestModel("gpt-6.2-sol").
		SaveX(ctx)
	chRawExa := db.Channel.Create().
		SetName("nailong-exa-raw").
		SetType(channel.TypeOpenai).
		SetStatus(channel.StatusEnabled).
		SetBaseURL(rawUpstream.URL).
		SetCredentials(objects.ChannelCredentials{APIKey: "exa-upstream-secret"}).
		SetSupportedModels([]string{"raw/exa"}).
		SetDefaultTestModel("raw/exa").
		SetSettings(&objects.ChannelSettings{
			RawHTTP: &objects.ChannelRawHTTP{
				Enabled:    true,
				Resource:   "raw/exa",
				AuthType:   "header",
				AuthHeader: "x-api-key",
			},
		}).
		SaveX(ctx)

	for _, spec := range []struct {
		id   string
		chID int
	}{
		{"gemini-4-neon", chNailong.ID},
		{"gpt-6.2-sol", chKiki.ID},
	} {
		db.Model.Create().
			SetModelID(spec.id).
			SetName(spec.id).
			SetType(entmodel.TypeChat).
			SetStatus(entmodel.StatusEnabled).
			SetDeveloper("lab").
			SetIcon("OpenAI").
			SetGroup("lab").
			SetModelCard(&objects.ModelCard{}).
			SetSettings(&objects.ModelSettings{
				Associations: []*objects.ModelAssociation{
					{Type: "channel_model", ChannelModel: &objects.ChannelModelAssociation{ChannelID: spec.chID, ModelID: spec.id}},
				},
			}).
			SaveX(ctx)
	}

	proj := db.Project.Create().SetName("Mesh Project").SaveX(ctx)
	apiKey := db.APIKey.Create().
		SetName("mesh-client-key").
		SetKey("ah-mesh-client-token").
		SetType(apikey.TypeUser).
		SetProjectID(proj.ID).
		SetScopes([]string{"read_channels", "write_requests"}).
		SaveX(ctx)

	anthropicOut, err := anthropic.NewOutboundTransformer(anthropicUpstream.URL, "nailong-upstream-key")
	require.NoError(t, err)
	responsesOut, err := responses.NewOutboundTransformer(responsesUpstream.URL, "kiki-upstream-key")
	require.NoError(t, err)

	var (
		nailongPeerHopObserved atomic.Bool
		kikiPeerHopObserved    atomic.Bool
	)

	buildNode := func(nodeID string, peerMeshURLs map[string]string, hopFlag *atomic.Bool) *httptest.Server {
		clusterCfg := cluster.Config{
			Enabled:     true,
			NodeID:      nodeID,
			ControlNode: "lag",
			Nodes: map[string]string{
				"lag":              "http://127.0.0.1:18091",
				"gcp-nailong-usw1": "http://127.0.0.1:18093",
				"gcp-kiki-usw1":    "http://127.0.0.1:18094",
			},
			PeerMeshURLs: peerMeshURLs,
			Channels: map[int]cluster.ChannelBinding{
				chNailong.ID: {Owner: "gcp-nailong-usw1", Identity: "id-nailong-gem"},
				chKiki.ID:    {Owner: "gcp-kiki-usw1", Identity: "id-kiki-sol"},
				chRawExa.ID:  {Owner: "gcp-nailong-usw1", Identity: "id-nailong-exa"},
			},
		}

		system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
		users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
		projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
		keysSvc := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
		t.Cleanup(keysSvc.Stop)
		authSvc := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keysSvc})

		chSvc := biz.NewChannelService(biz.ChannelServiceParams{
			Ent:           db,
			CacheConfig:   cache,
			SystemService: system,
			HttpClient:    httpclient.NewHttpClient(),
			Node:          clusterCfg,
		})
		t.Cleanup(chSvc.Stop)

		nailongEntry := &biz.Channel{Channel: chNailong, Outbound: anthropicOut, Outbounds: map[string]transformer.Outbound{}}
		if nodeID != "gcp-nailong-usw1" {
			nailongEntry.RemoteOwner = "gcp-nailong-usw1"
			nailongEntry.Outbound = nil
		}
		kikiEntry := &biz.Channel{Channel: chKiki, Outbound: responsesOut, Outbounds: map[string]transformer.Outbound{}}
		if nodeID != "gcp-kiki-usw1" {
			kikiEntry.RemoteOwner = "gcp-kiki-usw1"
			kikiEntry.Outbound = nil
		}
		chSvc.SetEnabledChannelsForTest([]*biz.Channel{nailongEntry, kikiEntry})

		modelSvc := biz.NewModelService(biz.ModelServiceParams{Ent: db, SystemService: system, ChannelService: chSvc})
		quotaSvc := biz.NewQuotaService(db, system)
		usageSvc := biz.NewUsageLogService(db, system, chSvc)
		storageSvc := &biz.DataStorageService{AbstractService: &biz.AbstractService{}, SystemService: system, Cache: xcache.NewFromConfig[ent.DataStorage](cache)}
		reqSvc := biz.NewRequestService(db, system, usageSvc, storageSvc, biz.NewLiveStreamRegistry())
		selector := orchestrator.NewDefaultSelector(chSvc, modelSvc, system)

		anthOrch := orchestrator.NewChatCompletionOrchestrator(chSvc, selector, reqSvc, httpclient.NewHttpClient(), anthropic.NewInboundTransformer(), system, usageSvc, nil, quotaSvc, nil, nil, orchestrator.NewChannelLimiterManager(), nil)
		anthOrch.PromptProtecter = nil
		anthOrch.PromptProvider = wsPromptProvider{}
		anthHandler := &ChatCompletionHandlers{ChatCompletionOrchestrator: anthOrch}

		respOrch := orchestrator.NewChatCompletionOrchestrator(chSvc, selector, reqSvc, httpclient.NewHttpClient(), responses.NewInboundTransformer(), system, usageSvc, nil, quotaSvc, nil, nil, orchestrator.NewChannelLimiterManager(), nil)
		respOrch.PromptProtecter = nil
		respOrch.PromptProvider = wsPromptProvider{}
		respHandler := &ChatCompletionHandlers{ChatCompletionOrchestrator: respOrch}

		rawHandler := NewRawHTTPHandlers(RawHTTPHandlersParams{ChannelService: chSvc, Ent: db, Node: clusterCfg})

		router := gin.New()
		router.Use(WithMeshHopGuard(clusterCfg))
		router.Use(middleware.WithEntClient(db))
		if hopFlag != nil {
			router.Use(func(c *gin.Context) {
				if c.GetHeader(MeshHopHeader) == "1" {
					hopFlag.Store(true)
				}
				c.Next()
			})
		}

		apiGroup := router.Group("/",
			middleware.WithAPIKeyConfig(authSvc, nil),
			WithClusterMeshForward(clusterCfg, modelSvc),
		)
		apiGroup.POST("/v1/messages", anthHandler.ChatCompletion)
		apiGroup.POST("/v1/responses", respHandler.ChatCompletion)

		rawGroup := router.Group("/raw", middleware.WithAPIKeyConfig(authSvc, nil))
		rawGroup.POST("/:channelID/*path", rawHandler.Proxy)

		srv := httptest.NewServer(router)
		t.Cleanup(srv.Close)
		return srv
	}

	peerTrustLag := map[string]string{"lag": "http://127.0.0.1:18091"}
	nailongSrv := buildNode("gcp-nailong-usw1", peerTrustLag, &nailongPeerHopObserved)
	kikiSrv := buildNode("gcp-kiki-usw1", peerTrustLag, &kikiPeerHopObserved)
	lagSrv := buildNode("lag", map[string]string{
		"gcp-nailong-usw1": nailongSrv.URL,
		"gcp-kiki-usw1":    kikiSrv.URL,
	}, nil)

	// 1. POST /v1/messages -> lag forwards 1 hop to gcp-nailong-usw1.
	// Even if the client sends Connection: X-Axon-Mesh-Hop, ReverseProxy.Rewrite
	// strips hop-by-hop headers first and stamps X-Axon-Mesh-Hop: 1 afterward.
	msgReq, err := http.NewRequest(http.MethodPost, lagSrv.URL+"/v1/messages", strings.NewReader(`{"model":"gemini-4-neon","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	msgReq.Header.Set("Content-Type", "application/json")
	msgReq.Header.Set("Authorization", "Bearer "+apiKey.Key)
	msgReq.Header.Set("Connection", MeshHopHeader)
	msgResp, err := http.DefaultClient.Do(msgReq)
	require.NoError(t, err)
	msgBody, _ := io.ReadAll(msgResp.Body)
	_ = msgResp.Body.Close()
	require.Equal(t, http.StatusOK, msgResp.StatusCode, string(msgBody))
	require.Contains(t, string(msgBody), "hello-from-nailong")
	require.EqualValues(t, 1, anthropicHits.Load())
	require.True(t, nailongPeerHopObserved.Load(), "peer must observe X-Axon-Mesh-Hop: 1")

	// 2. POST /v1/responses (SSE streaming) -> lag stream-forwards 1 hop to gcp-kiki-usw1.
	sseReq, err := http.NewRequest(http.MethodPost, lagSrv.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-6.2-sol","stream":true,"input":"hi"}`))
	require.NoError(t, err)
	sseReq.Header.Set("Content-Type", "application/json")
	sseReq.Header.Set("Authorization", "Bearer "+apiKey.Key)
	sseResp, err := http.DefaultClient.Do(sseReq)
	require.NoError(t, err)
	sseBody, _ := io.ReadAll(sseResp.Body)
	_ = sseResp.Body.Close()
	require.Equal(t, http.StatusOK, sseResp.StatusCode, string(sseBody))
	require.True(t, strings.HasPrefix(sseResp.Header.Get("Content-Type"), "text/event-stream"))
	require.Contains(t, string(sseBody), "from-kiki")
	require.Contains(t, string(sseBody), "response.completed")
	require.EqualValues(t, 1, responsesHits.Load())
	require.True(t, kikiPeerHopObserved.Load())

	// 3. POST /raw/:id/search -> lag forwards 1 hop to gcp-nailong-usw1.
	rawReq, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/raw/%d/search", lagSrv.URL, chRawExa.ID), bytes.NewBufferString(`{"query":"axonhub"}`))
	require.NoError(t, err)
	rawReq.Header.Set("Content-Type", "application/json")
	rawReq.Header.Set("Authorization", "Bearer "+apiKey.Key)
	rawResp, err := http.DefaultClient.Do(rawReq)
	require.NoError(t, err)
	rawBody, _ := io.ReadAll(rawResp.Body)
	_ = rawResp.Body.Close()
	require.Equal(t, http.StatusOK, rawResp.StatusCode, string(rawBody))
	require.Contains(t, string(rawBody), "Axon Mesh Search")
	require.EqualValues(t, 1, rawHits.Load())

	// 4. Loop prevention: a request arriving with X-Axon-Mesh-Hop: 1 from a trusted loopback peer MUST NOT forward again.
	loopReq, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/raw/%d/search", lagSrv.URL, chRawExa.ID), bytes.NewBufferString(`{"query":"loop"}`))
	require.NoError(t, err)
	loopReq.Header.Set("Content-Type", "application/json")
	loopReq.Header.Set("Authorization", "Bearer "+apiKey.Key)
	loopReq.Header.Set(MeshHopHeader, "1")
	loopResp, err := http.DefaultClient.Do(loopReq)
	require.NoError(t, err)
	loopBody, _ := io.ReadAll(loopResp.Body)
	_ = loopResp.Body.Close()
	require.Equal(t, http.StatusConflict, loopResp.StatusCode, string(loopBody))
	require.EqualValues(t, 1, rawHits.Load(), "2nd hop must never execute")

	// 5. Untrusted external AND non-configured loopback X-Axon-Mesh-Hop headers are stripped at ingress!
	guardRouter := gin.New()
	guardRouter.Use(WithMeshHopGuard(cluster.Config{
		PeerMeshURLs: map[string]string{"gcp-nailong-usw1": "http://10.77.48.3:18091"},
	}))
	guardRouter.GET("/check", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"hop": c.GetHeader(MeshHopHeader)})
	})
	for _, remoteAddr := range []string{"203.0.113.42:54321", "127.0.0.1:54321"} {
		spoofReq := httptest.NewRequest(http.MethodGet, "/check", nil)
		spoofReq.RemoteAddr = remoteAddr
		spoofReq.Header.Set(MeshHopHeader, "1")
		spoofRec := httptest.NewRecorder()
		guardRouter.ServeHTTP(spoofRec, spoofReq)
		var spoofOut map[string]string
		require.NoError(t, json.Unmarshal(spoofRec.Body.Bytes(), &spoofOut))
		require.Empty(t, spoofOut["hop"], "untrusted X-Axon-Mesh-Hop from %s must be stripped", remoteAddr)
	}
	trustedReq := httptest.NewRequest(http.MethodGet, "/check", nil)
	trustedReq.RemoteAddr = "10.77.48.3:54321"
	trustedReq.Header.Set(MeshHopHeader, "1")
	trustedRec := httptest.NewRecorder()
	guardRouter.ServeHTTP(trustedRec, trustedReq)
	var trustedOut map[string]string
	require.NoError(t, json.Unmarshal(trustedRec.Body.Bytes(), &trustedOut))
	require.Equal(t, "1", trustedOut["hop"], "configured WireGuard peer IP keeps X-Axon-Mesh-Hop")
}

type closeNotifyRecorder struct {
	*httptest.ResponseRecorder
}

func (r *closeNotifyRecorder) CloseNotify() <-chan bool {
	return make(chan bool)
}

func newCloseNotifyRecorder() *closeNotifyRecorder {
	return &closeNotifyRecorder{ResponseRecorder: httptest.NewRecorder()}
}

func TestClusterMeshForward_PreservesOriginalClientIPAcrossPeerAuthAndBlocklist(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := enttest.NewEntClient(t, "sqlite3", "file:mesh-ip-"+uuid.NewString()+"?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(authz.WithTestBypass(t.Context()), db)
	cache := xcache.Config{Mode: xcache.ModeMemory}

	db.DataStorage.Create().
		SetName("primary").
		SetDescription("mesh ip primary").
		SetType(datastorage.TypeDatabase).
		SetPrimary(true).
		SetSettings(&objects.DataStorageSettings{}).
		SaveX(ctx)

	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Empty(t, r.Header.Get(MeshClientIPHeader))
		require.Empty(t, r.Header.Get(MeshClientIPSigHeader))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_ip_1","type":"message","role":"assistant","model":"gemini-4-neon","content":[{"type":"text","text":"ip-preserved-ok"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":3}}`)
	}))
	defer anthropicUpstream.Close()

	rawUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Empty(t, r.Header.Get(MeshClientIPHeader))
		require.Empty(t, r.Header.Get(MeshClientIPSigHeader))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer rawUpstream.Close()

	chNailong := db.Channel.Create().
		SetName("nailong-gem").
		SetType(channel.TypeAnthropic).
		SetStatus(channel.StatusEnabled).
		SetBaseURL(anthropicUpstream.URL).
		SetCredentials(objects.ChannelCredentials{APIKey: "k"}).
		SetSupportedModels([]string{"gemini-4-neon"}).
		SetDefaultTestModel("gemini-4-neon").
		SaveX(ctx)
	chRaw := db.Channel.Create().
		SetName("nailong-raw").
		SetType(channel.TypeOpenai).
		SetStatus(channel.StatusEnabled).
		SetBaseURL(rawUpstream.URL).
		SetCredentials(objects.ChannelCredentials{APIKey: "k"}).
		SetSupportedModels([]string{"raw/exa"}).
		SetDefaultTestModel("raw/exa").
		SetSettings(&objects.ChannelSettings{
			RawHTTP: &objects.ChannelRawHTTP{Enabled: true, Resource: "raw/exa", AuthType: "bearer"},
		}).
		SaveX(ctx)
	db.Model.Create().
		SetModelID("gemini-4-neon").
		SetName("gemini-4-neon").
		SetType(entmodel.TypeChat).
		SetStatus(entmodel.StatusEnabled).
		SetDeveloper("google").
		SetIcon("Google").
		SetGroup("google").
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{
			Associations: []*objects.ModelAssociation{
				{Type: "channel_model", ChannelModel: &objects.ChannelModelAssociation{ChannelID: chNailong.ID, ModelID: "gemini-4-neon"}},
			},
		}).
		SaveX(ctx)

	proj := db.Project.Create().SetName("IP Project").SaveX(ctx)
	// Restrict key strictly to 198.51.100.77 — NOT loopback 127.0.0.1!
	apiKey := db.APIKey.Create().
		SetName("ip-restricted-key").
		SetKey("ah-mesh-ip-restricted-key").
		SetType(apikey.TypeUser).
		SetProjectID(proj.ID).
		SetAllowedIps([]string{"198.51.100.77"}).
		SetScopes([]string{"read_channels", "write_requests"}).
		SaveX(ctx)

	anthropicOut, err := anthropic.NewOutboundTransformer(anthropicUpstream.URL, "k")
	require.NoError(t, err)

	sharedSecret := "cluster-mesh-test-secret-012345"

	buildEngine := func(nodeID string, peerMeshURLs map[string]string) (*gin.Engine, *biz.SystemService) {
		clusterCfg := cluster.Config{
			Enabled:     true,
			NodeID:      nodeID,
			ControlNode: "lag",
			Nodes: map[string]string{
				"lag":              "http://127.0.0.1:18091",
				"gcp-nailong-usw1": "http://127.0.0.1:18093",
			},
			PeerMeshURLs: peerMeshURLs,
			Channels: map[int]cluster.ChannelBinding{
				chNailong.ID: {Owner: "gcp-nailong-usw1", Identity: "id-gem"},
				chRaw.ID:     {Owner: "gcp-nailong-usw1", Identity: "id-raw"},
			},
			CompactAccounting: cluster.CompactAccountingConfig{
				SharedSecret: sharedSecret,
			},
		}

		system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: cache})
		users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: cache})
		projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
		keysSvc := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects, KeyPrefix: "ah"})
		t.Cleanup(keysSvc.Stop)
		authSvc := biz.NewAuthService(biz.AuthServiceParams{Ent: db, SystemService: system, UserService: users, APIKeyService: keysSvc})
		chSvc := biz.NewChannelService(biz.ChannelServiceParams{Ent: db, CacheConfig: cache, SystemService: system, HttpClient: httpclient.NewHttpClient(), Node: clusterCfg})
		t.Cleanup(chSvc.Stop)

		gemEntry := &biz.Channel{Channel: chNailong, Outbound: anthropicOut, Outbounds: map[string]transformer.Outbound{}}
		if nodeID != "gcp-nailong-usw1" {
			gemEntry.RemoteOwner = "gcp-nailong-usw1"
			gemEntry.Outbound = nil
		}
		chSvc.SetEnabledChannelsForTest([]*biz.Channel{gemEntry})

		modelSvc := biz.NewModelService(biz.ModelServiceParams{Ent: db, SystemService: system, ChannelService: chSvc})
		quotaSvc := biz.NewQuotaService(db, system)
		usageSvc := biz.NewUsageLogService(db, system, chSvc)
		storageSvc := &biz.DataStorageService{AbstractService: &biz.AbstractService{}, SystemService: system, Cache: xcache.NewFromConfig[ent.DataStorage](cache)}
		reqSvc := biz.NewRequestService(db, system, usageSvc, storageSvc, biz.NewLiveStreamRegistry())
		selector := orchestrator.NewDefaultSelector(chSvc, modelSvc, system)
		orch := orchestrator.NewChatCompletionOrchestrator(chSvc, selector, reqSvc, httpclient.NewHttpClient(), anthropic.NewInboundTransformer(), system, usageSvc, nil, quotaSvc, nil, nil, orchestrator.NewChannelLimiterManager(), nil)
		orch.PromptProtecter = nil
		orch.PromptProvider = wsPromptProvider{}
		anthHandler := &ChatCompletionHandlers{ChatCompletionOrchestrator: orch}
		rawHandler := NewRawHTTPHandlers(RawHTTPHandlersParams{ChannelService: chSvc, Ent: db, SystemService: system, Node: clusterCfg})

		router := gin.New()
		router.Use(WithMeshHopGuard(clusterCfg, system))
		router.Use(middleware.WithEntClient(db))
		apiGroup := router.Group("/",
			middleware.WithIPBlocklist(system),
			middleware.WithAPIKeyConfig(authSvc, nil),
			WithClusterMeshForward(clusterCfg, modelSvc, system),
		)
		apiGroup.POST("/v1/messages", anthHandler.ChatCompletion)
		rawGroup := router.Group("/raw",
			middleware.WithIPBlocklist(system),
			middleware.WithAPIKeyConfig(authSvc, nil),
		)
		rawGroup.POST("/:channelID/*path", rawHandler.Proxy)
		return router, system
	}

	peerEngine, peerSys := buildEngine("gcp-nailong-usw1", map[string]string{"lag": "http://127.0.0.1:18091"})
	peerSrv := httptest.NewServer(peerEngine)
	defer peerSrv.Close()

	lagEngine, _ := buildEngine("lag", map[string]string{"gcp-nailong-usw1": peerSrv.URL})

	// 1. Authorized caller (198.51.100.77) hits lag -> forwarded over loopback (127.0.0.1) to peer -> 200 OK for both /v1/messages and /raw!
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gemini-4-neon","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	req.RemoteAddr = "198.51.100.77:54321"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey.Key)
	rec := newCloseNotifyRecorder()
	lagEngine.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "ip-preserved-ok")

	rawReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/raw/%d/search", chRaw.ID), strings.NewReader(`{"q":"hi"}`))
	rawReq.RemoteAddr = "198.51.100.77:54321"
	rawReq.Header.Set("Content-Type", "application/json")
	rawReq.Header.Set("Authorization", "Bearer "+apiKey.Key)
	rawRec := newCloseNotifyRecorder()
	lagEngine.ServeHTTP(rawRec, rawReq)
	require.Equal(t, http.StatusOK, rawRec.Code, rawRec.Body.String())

	// 2. Spoofed X-Axon-Mesh-Client-IP without valid cluster shared secret signature is strictly ignored -> 403!
	for _, tc := range []struct {
		name       string
		remoteAddr string
		sig        string
	}{
		{"untrusted external IP without sig", "203.0.113.9:1111", ""},
		{"untrusted external IP with bad sig", "203.0.113.9:1111", "1700000000.deadbeef"},
		{"peer IP without sig", "127.0.0.1:1111", ""},
		{"peer IP with wrong secret sig", "127.0.0.1:1111", "1795550000.0000000000000000000000000000000000000000000000000000000000000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spoof := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gemini-4-neon","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
			spoof.RemoteAddr = tc.remoteAddr
			spoof.Header.Set("Content-Type", "application/json")
			spoof.Header.Set("Authorization", "Bearer "+apiKey.Key)
			spoof.Header.Set(MeshClientIPHeader, "198.51.100.77")
			if tc.sig != "" {
				spoof.Header.Set(MeshClientIPSigHeader, tc.sig)
			}
			sRec := newCloseNotifyRecorder()
			peerEngine.ServeHTTP(sRec, spoof)
			require.Equal(t, http.StatusForbidden, sRec.Code, sRec.Body.String())
		})
	}

	// 3. Peer's IP blocklist still evaluates the preserved original client IP (198.51.100.77) and blocks with 403!
	sec := *peerSys.SecuritySettingsOrDefault(ctx)
	sec.BlockedIPs = []string{"198.51.100.77"}
	require.NoError(t, peerSys.SetSecuritySettings(ctx, sec))
	blockedReq := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gemini-4-neon","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	blockedReq.RemoteAddr = "198.51.100.77:54321"
	blockedReq.Header.Set("Content-Type", "application/json")
	blockedReq.Header.Set("Authorization", "Bearer "+apiKey.Key)
	blockedRec := newCloseNotifyRecorder()
	lagEngine.ServeHTTP(blockedRec, blockedReq)
	require.Equal(t, http.StatusForbidden, blockedRec.Code, blockedRec.Body.String())
}
