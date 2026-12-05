package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

func TestHTTPWire_AnthropicStreamPreCommitRetryAndExhaustedEnvelope(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("recovers on attempt 2 after empty thinking and api_error", func(t *testing.T) {
		var (
			attempts       atomic.Int32
			mu             sync.Mutex
			receivedBodies [][]byte
			receivedKeys   []string
		)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempt := attempts.Add(1)
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			mu.Lock()
			receivedBodies = append(receivedBodies, body)
			receivedKeys = append(receivedKeys, r.Header.Get("X-Api-Key"))
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			if attempt == 1 {
				_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fail_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"fixture-model\",\"content\":[]}}\n\n")
				_, _ = fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n")
				_, _ = fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"unknown error, 100 (1000)\"}}\n\n")
				flusher.Flush()
				return
			}
			_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_ok_2\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"fixture-model\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n")
			_, _ = fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n")
			_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"ok\"}}\n\n")
			_, _ = fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			_, _ = fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"wire-ok\"}}\n\n")
			_, _ = fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n")
			_, _ = fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n")
			_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			flusher.Flush()
		}))
		defer upstream.Close()

		ctx := authz.WithTestBypass(context.Background())
		client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
		defer client.Close()
		ctx = ent.NewContext(ctx, client)
		project := createTestProjectForAPI(t, ctx, client)
		ctx = contexts.WithProjectID(ctx, project.ID)

		outbound, err := anthropic.NewOutboundTransformer(upstream.URL, "fixture-key")
		require.NoError(t, err)
		handler := setupErrorPassthroughHandler(t, ctx, client, channel.TypeAnthropic, upstream.URL, true, anthropic.NewInboundTransformer(), outbound, &biz.RetryPolicy{
			Enabled:                 true,
			MaxSingleChannelRetries: 1,
		})

		reqBody := `{"model":"fixture-model","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"ping"}]}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(reqBody)).WithContext(ctx)
		c.Request.Header.Set("Content-Type", "application/json")

		handler.ChatCompletion(c)

		require.Equal(t, http.StatusOK, rec.Code)
		require.EqualValues(t, 2, attempts.Load())
		require.Len(t, receivedBodies, 2)
		for i := range receivedBodies {
			require.Equal(t, "fixture-key", receivedKeys[i])
			require.JSONEq(t, reqBody, string(receivedBodies[i]))
		}
		wire := rec.Body.String()
		require.NotContains(t, wire, "msg_fail_1")
		require.NotContains(t, wire, "unknown error, 100 (1000)")
		require.Contains(t, wire, "msg_ok_2")
		require.Contains(t, wire, "wire-ok")
	})

	t.Run("exhausted retries return HTTP 500 with canonical Anthropic error body", func(t *testing.T) {
		var attempts atomic.Int32
		const errPayload = `{"type":"error","error":{"type":"api_error","message":"unknown error, 100 (1000)"}}`
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fail\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"fixture-model\",\"content\":[]}}\n\n")
			_, _ = fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n")
			_, _ = fmt.Fprintf(w, "event: error\ndata: %s\n\n", errPayload)
			flusher.Flush()
		}))
		defer upstream.Close()

		ctx := authz.WithTestBypass(context.Background())
		client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
		defer client.Close()
		ctx = ent.NewContext(ctx, client)
		project := createTestProjectForAPI(t, ctx, client)
		ctx = contexts.WithProjectID(ctx, project.ID)

		outbound, err := anthropic.NewOutboundTransformer(upstream.URL, "fixture-key")
		require.NoError(t, err)
		handler := setupErrorPassthroughHandler(t, ctx, client, channel.TypeAnthropic, upstream.URL, true, anthropic.NewInboundTransformer(), outbound, &biz.RetryPolicy{
			Enabled:                 true,
			MaxSingleChannelRetries: 1,
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"fixture-model","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"ping"}]}`)).WithContext(ctx)
		c.Request.Header.Set("Content-Type", "application/json")

		handler.ChatCompletion(c)

		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.EqualValues(t, 2, attempts.Load())
		require.JSONEq(t, errPayload, rec.Body.String())
	})
}

func TestHTTPWire_ResponsesPreCommitEmptyItemAndFlatErrorEnvelope(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("direct pass-through empty output_item.done + flat error retries and returns HTTP error envelope", func(t *testing.T) {
		var attempts atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.Contains(t, string(body), `"model":"fixture-model"`)
			require.Equal(t, "Bearer fixture-key", r.Header.Get("Authorization"))

			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
			_, _ = fmt.Fprint(w, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"id\":\"msg_1\",\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"\"}]}}\n\n")
			_, _ = fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"upstream boom\"}\n\n")
			flusher.Flush()
		}))
		defer upstream.Close()

		ctx := authz.WithTestBypass(context.Background())
		client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
		defer client.Close()
		ctx = ent.NewContext(ctx, client)
		project := createTestProjectForAPI(t, ctx, client)
		ctx = contexts.WithProjectID(ctx, project.ID)

		outbound, err := responses.NewOutboundTransformer(upstream.URL, "fixture-key")
		require.NoError(t, err)
		handler := setupErrorPassthroughHandler(t, ctx, client, channel.TypeOpenaiResponses, upstream.URL, true, responses.NewInboundTransformer(), outbound, &biz.RetryPolicy{
			Enabled:                 true,
			MaxSingleChannelRetries: 1,
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"fixture-model","stream":true,"input":"hi"}`)).WithContext(ctx)
		c.Request.Header.Set("Content-Type", "application/json")

		handler.ChatCompletion(c)

		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.EqualValues(t, 2, attempts.Load(), "empty output_item.done must not commit before error")

		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
		require.Equal(t, "server_error", envelope.Error.Code)
		require.Equal(t, "upstream boom", envelope.Error.Message)
	})

	t.Run("transformed response.failed with structured server_error retries pre-commit", func(t *testing.T) {
		var attempts atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempt := attempts.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			if attempt == 1 {
				_, _ = fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_fail\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
				_, _ = fmt.Fprint(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_fail\",\"status\":\"failed\",\"output\":[],\"error\":{\"code\":\"server_error\",\"message\":\"transient failure\"}}}\n\n")
				flusher.Flush()
				return
			}
			_, _ = fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_ok\",\"model\":\"fixture-model\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
			_, _ = fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_ok\",\"output_index\":0,\"content_index\":0,\"delta\":\"recovered-responses\"}\n\n")
			_, _ = fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"model\":\"fixture-model\",\"status\":\"completed\",\"output\":[{\"id\":\"msg_ok\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"recovered-responses\"}]}],\"usage\":{\"input_tokens\":3,\"output_tokens\":2,\"total_tokens\":5}}}\n\n")
			flusher.Flush()
		}))
		defer upstream.Close()

		ctx := authz.WithTestBypass(context.Background())
		client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
		defer client.Close()
		ctx = ent.NewContext(ctx, client)
		project := createTestProjectForAPI(t, ctx, client)
		ctx = contexts.WithProjectID(ctx, project.ID)

		outbound, err := responses.NewOutboundTransformer(upstream.URL, "fixture-key")
		require.NoError(t, err)
		handler := setupErrorPassthroughHandler(t, ctx, client, channel.TypeOpenaiResponses, upstream.URL, false, responses.NewInboundTransformer(), outbound, &biz.RetryPolicy{
			Enabled:                 true,
			MaxSingleChannelRetries: 1,
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"fixture-model","stream":true,"input":"hi"}`)).WithContext(ctx)
		c.Request.Header.Set("Content-Type", "application/json")

		handler.ChatCompletion(c)

		require.Equal(t, http.StatusOK, rec.Code)
		require.EqualValues(t, 2, attempts.Load())
		wire := rec.Body.String()
		require.NotContains(t, wire, "resp_fail")
		require.Contains(t, wire, "recovered-responses")
	})
}

func createTestProjectForAPI(t *testing.T, ctx context.Context, client *ent.Client) *ent.Project {
	t.Helper()
	return client.Project.Create().SetName("stream-retry-api-test-project").SaveX(ctx)
}
