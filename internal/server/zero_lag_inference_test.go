package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestInferenceHTTPWSAndRawPathsAvoidSQLWhenPrimaryDriverHangs(t *testing.T) {
	var upstreamCalls atomic.Int64
	upstream := func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(r.URL.Path, "/responses") && !strings.Contains(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintln(w, `event: response.completed`)
			_, _ = fmt.Fprintln(w, `data: {"type":"response.completed","response":{"id":"resp_blackhole","object":"response","model":"fixture-model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
			_, _ = fmt.Fprintln(w)
			return
		}
		if strings.Contains(string(body), `"messages"`) {
			writeOpenAIChatSSE(w, "fixture-model", "ok", 1, 1)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"raw-blackhole","ok":true}`)
	}
	h, upstreamServer, _ := newBlackholeRewriteMatrixHarness(t, upstream, upstream)
	t.Cleanup(h.blocker.Disarm)
	ch := h.addChannel("blackhole-openai", channel.TypeOpenai, upstreamServer.URL, 100, []string{"fixture-model"}, nil)
	rawChannel := h.db.Channel.Create().SetType(channel.TypeOpenai).SetName("blackhole-raw").SetStatus(channel.StatusEnabled).SetBaseURL(upstreamServer.URL).SetCredentials(objects.ChannelCredentials{APIKey: "raw-upstream-key"}).SetSupportedModels([]string{"fixture-model"}).SetDefaultTestModel("fixture-model").SetSettings(&objects.ChannelSettings{RawHTTP: &objects.ChannelRawHTTP{Enabled: true, Resource: "fixture-model", AuthType: "bearer"}, Proxy: &httpclient.ProxyConfig{Type: httpclient.ProxyTypeDisabled}}).SaveX(h.ctx)
	require.NoError(t, h.channels.StartExecutionSnapshot(h.ctx))
	require.True(t, h.channels.OwnsChannel(ch.ID))
	require.True(t, h.channels.OwnsChannel(rawChannel.ID))
	addConfiguredBlackholeModel(t, h, ch)

	key, err := h.keys.GetAPIKey(h.ctx, h.apiKey)
	require.NoError(t, err)
	require.Equal(t, h.project.ID, key.Edges.Project.ID)
	limit := &objects.APIKeyQuota{Requests: lo.ToPtr(int64(100)), Period: objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime}}
	strictKey := h.db.APIKey.Create().SetName("hard-quota").SetKey("hard-quota-blackhole-fixture").SetType(apikey.TypeServiceAccount).
		SetUserID(key.UserID).SetProjectID(h.project.ID).SetScopes(key.Scopes).
		SetProfiles(&objects.APIKeyProfiles{ActiveProfile: "default", Profiles: []objects.APIKeyProfile{{Name: "default", Quota: limit}}}).SaveX(h.ctx)
	require.NoError(t, h.auth.RefreshAuthorizationSnapshot(h.ctx))
	sqlCount := func() int64 {
		return h.blocker.queryCount.Load() + h.blocker.execCount.Load() + h.blocker.txCount.Load()
	}
	h.blocker.armed.Store(true)
	defer h.blocker.Disarm()
	before := sqlCount()
	lookupCtx, cancelLookup := context.WithTimeout(h.ctx, 100*time.Millisecond)
	startedLookup := time.Now()
	got, err := h.keys.GetAPIKey(lookupCtx, h.apiKey)
	require.NoError(t, err)
	require.Equal(t, h.project.ID, got.Edges.Project.ID)
	gotProject, err := h.projects.GetProjectByID(lookupCtx, h.project.ID)
	cancelLookup()
	require.NoError(t, err)
	require.Equal(t, h.project.ID, gotProject.ID)
	require.Less(t, time.Since(startedLookup), 50*time.Millisecond)
	require.Equal(t, before, sqlCount())

	body := `{"model":"fixture-model","stream":true,"messages":[{"role":"user","content":"hello"}]}`
	first, data, elapsed := blackholeHTTPDo(t, h, http.MethodPost, "/v1/chat/completions", body, strictKey.Key)
	require.Equal(t, http.StatusOK, first.StatusCode, string(data))
	require.Contains(t, string(data), "[DONE]")
	require.GreaterOrEqual(t, elapsed, 1400*time.Millisecond)
	require.Less(t, elapsed, 1800*time.Millisecond, "the request owns one bounded quota DB wait")
	t.Logf("first hard-quota HTTP request: %s", elapsed)
	before = sqlCount()

	second, data, elapsed := blackholeHTTPDo(t, h, http.MethodPost, "/v1/chat/completions", body, strictKey.Key)
	require.Equal(t, http.StatusOK, second.StatusCode, string(data))
	require.Contains(t, string(data), "[DONE]")
	require.Less(t, elapsed, 50*time.Millisecond, "open breaker must suppress another quota wait")

	for _, tc := range []struct{ path, body string }{
		{"/v1/messages", `{"model":"configured-model","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"hello"}]}`},
		{"/v1/chat/completions", `{"model":"fixture-model","stream":true,"messages":[{"role":"user","content":"hello"}]}`},
		{"/v1/responses", `{"model":"configured-model","stream":true,"input":"hello"}`},
		{"/v1beta/models/fixture-model:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`},
	} {
		resp, data, elapsed := blackholeHTTPDo(t, h, http.MethodPost, tc.path, tc.body, h.apiKey)
		require.Equal(t, http.StatusOK, resp.StatusCode, "route %s: %s", tc.path, data)
		require.Contains(t, string(data), "ok")
		t.Logf("%s: %s", tc.path, elapsed)
		require.Less(t, elapsed, 50*time.Millisecond, "route %s must not wait for SQL", tc.path)
	}

	ws, handshake := blackholeWSRequest(t, h)
	require.Equal(t, http.StatusSwitchingProtocols, handshake.StatusCode)
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	require.NoError(t, ws.WriteJSON(map[string]any{"type": "response.create", "model": "unsupported-no-channel", "input": "hello"}))
	started := time.Now()
	var event map[string]json.RawMessage
	require.NoError(t, ws.ReadJSON(&event))
	var kind string
	_ = json.Unmarshal(event["type"], &kind)
	require.Equal(t, "error", kind, "unknown channel-only models must take the cache-only fallback error path")
	require.Less(t, time.Since(started), 50*time.Millisecond, "WebSocket auth and model lookup must not wait for SQL")

	_, directAuthErr := h.auth.AuthenticateAPIKey(h.ctx, "definitely-invalid")
	require.Error(t, directAuthErr)
	invalidBefore := h.blocker.queryCount.Load() + h.blocker.execCount.Load() + h.blocker.txCount.Load()
	invalidResp, _, invalidElapsed := blackholeHTTPDo(t, h, http.MethodPost, "/v1/messages", `{"model":"fixture-model","max_tokens":8,"messages":[{"role":"user","content":"x"}]}`, "definitely-invalid")
	require.Equal(t, invalidBefore, h.blocker.queryCount.Load()+h.blocker.execCount.Load()+h.blocker.txCount.Load())
	require.Equal(t, http.StatusUnauthorized, invalidResp.StatusCode)
	require.Less(t, invalidElapsed, 50*time.Millisecond, "invalid-key auth and no-auth fallback must not query SQL")

	rawResp, _, rawElapsed := blackholeHTTPDo(t, h, http.MethodGet, fmt.Sprintf("/raw/%d/v1/models", rawChannel.ID), "", h.apiKey)
	require.Equal(t, http.StatusOK, rawResp.StatusCode)
	require.Less(t, rawElapsed, 50*time.Millisecond, "raw proxy must not wait for SQL")
	after := sqlCount()
	require.Equal(t, before, after, "all warmed inference, WS, raw and invalid-key requests must issue zero synchronous SQL reads/writes")
	require.GreaterOrEqual(t, upstreamCalls.Load(), int64(7))
}

func blackholeHTTPDo(t *testing.T, h *rewriteMatrixHarness, method, path, body, key string) (*http.Response, []byte, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, h.server.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("x-api-key", key)
	req.Header.Set("x-goog-api-key", key)
	req.Header.Set("AH-Thread-Id", "blackhole-thread")
	req.Header.Set("AH-Trace-Id", "blackhole-trace")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	started := time.Now()
	resp, err := h.server.Client().Do(req)
	require.NoErrorf(t, err, "SQL counts query=%d exec=%d tx=%d", h.blocker.queryCount.Load(), h.blocker.execCount.Load(), h.blocker.txCount.Load())
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.NoError(t, err)
	return resp, data, time.Since(started)
}

func blackholeWSRequest(t *testing.T, h *rewriteMatrixHarness) (*websocket.Conn, *http.Response) {
	t.Helper()
	headers := http.Header{"Authorization": []string{"Bearer " + h.apiKey}, "AH-Thread-Id": []string{"blackhole-ws-thread"}, "AH-Trace-Id": []string{"blackhole-ws-trace"}}
	dialer := websocket.Dialer{HandshakeTimeout: 2 * time.Second}
	wsURL := "ws" + strings.TrimPrefix(h.server.URL, "http") + "/v1/responses"
	conn, resp, err := dialer.Dial(wsURL, headers)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn, resp
}

func addConfiguredBlackholeModel(t *testing.T, h *rewriteMatrixHarness, ch *ent.Channel) {
	t.Helper()
	created, err := h.models.CreateModel(h.ctx, ent.CreateModelInput{
		Developer: "gateway-tests",
		ModelID:   "configured-model",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "Configured Blackhole Test Model",
		Icon:      "test",
		Group:     "test",
		ModelCard: &objects.ModelCard{},
		Settings: &objects.ModelSettings{Associations: []*objects.ModelAssociation{{
			Type: "channel_model", ChannelModel: &objects.ChannelModelAssociation{ChannelID: ch.ID, ModelID: "fixture-model"},
		}}},
	})
	require.NoError(t, err)
	created, err = h.models.UpdateModelStatus(h.ctx, created.ID, model.StatusEnabled)
	require.NoError(t, err)
	cached, err := h.models.GetModelByModelID(h.ctx, "configured-model", model.StatusEnabled)
	require.NoError(t, err)
	require.Equal(t, created.ID, cached.ID)
}
