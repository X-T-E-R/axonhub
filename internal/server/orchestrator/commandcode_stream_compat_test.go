package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	anthropictransformer "github.com/looplj/axonhub/llm/transformer/anthropic"
	openaitransformer "github.com/looplj/axonhub/llm/transformer/openai"
	responsestransformer "github.com/looplj/axonhub/llm/transformer/openai/responses"
)

type openAICompatTestChannelSpec struct {
	name     string
	baseURL  string
	settings *objects.ChannelSettings
}

type openAICompatStreamFixture struct {
	ctx          context.Context
	client       *ent.Client
	orchestrator *ChatCompletionOrchestrator
	errCapture   *capturingOutboundErrorMW
}

func newOpenAICompatStreamFixture(
	t *testing.T,
	inbound transformer.Inbound,
	retryPolicy *biz.RetryPolicy,
	specs ...openAICompatTestChannelSpec,
) *openAICompatStreamFixture {
	t.Helper()

	ctx := authz.WithTestBypass(context.Background())
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })
	ctx = ent.NewContext(ctx, client)
	createOutboundTestPrimaryDataStorage(t, ctx, client)

	project := createTestProject(t, ctx, client)
	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)
	require.NoError(t, systemService.SetStoragePolicy(ctx, &biz.StoragePolicy{
		StoreChunks:       true,
		StoreRequestBody:  true,
		StoreResponseBody: true,
	}))
	if retryPolicy != nil {
		require.NoError(t, systemService.SetRetryPolicy(ctx, retryPolicy))
	}

	bizChannels := make([]*biz.Channel, 0, len(specs))
	for _, spec := range specs {
		chBuilder := client.Channel.Create().
			SetType(channel.TypeOpenai).
			SetName(spec.name).
			SetBaseURL(spec.baseURL).
			SetCredentials(objects.ChannelCredentials{APIKey: "test-api-key"}).
			SetSupportedModels([]string{"deepseek-v4.1-flash"}).
			SetDefaultTestModel("deepseek-v4.1-flash")
		if spec.settings != nil {
			chBuilder = chBuilder.SetSettings(spec.settings)
		}
		chRow, err := chBuilder.Save(ctx)
		require.NoError(t, err)

		outbound, err := openaitransformer.NewOutboundTransformer(spec.baseURL, chRow.Credentials.APIKey)
		require.NoError(t, err)
		bizChannels = append(bizChannels, &biz.Channel{Channel: chRow, Outbound: outbound})
	}

	errCapture := &capturingOutboundErrorMW{DummyMiddleware: &pipeline.DummyMiddleware{}}

	return &openAICompatStreamFixture{
		ctx:        contexts.WithProjectID(ctx, project.ID),
		client:     client,
		errCapture: errCapture,
		orchestrator: &ChatCompletionOrchestrator{
			channelSelector: &staticChannelSelector{
				candidates: channelsToTestCandidates(bizChannels, "deepseek-v4.1-flash"),
			},
			Inbound:               inbound,
			RequestService:        requestService,
			ChannelService:        channelService,
			PromptProvider:        &stubPromptProvider{},
			SystemService:         systemService,
			UsageLogService:       usageLogService,
			PipelineFactory:       pipeline.NewFactory(httpclient.NewHttpClient()),
			ModelMapper:           NewModelMapper(),
			channelLimiterManager: NewChannelLimiterManager(),
			Middlewares:           []pipeline.Middleware{errCapture},
		},
	}
}

func writeOpenAISSEData(w http.ResponseWriter, flusher http.Flusher, data string) {
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
	flusher.Flush()
}

func buildResponsesToolCompatRequest() *httpclient.Request {
	body := []byte(`{
		"model":"deepseek-v4.1-flash",
		"stream":true,
		"input":"Continue after tool output",
		"tools":[
			{"type":"custom","name":"apply_patch","description":"Apply a patch"},
			{"type":"namespace","name":"functions","description":"Workspace tools","tools":[
				{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}
			]},
			{"type":"function","name":"echo_text","parameters":{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}}
		]
	}`)
	return &httpclient.Request{
		Method:  http.MethodPost,
		Path:    "/v1/responses",
		URL:     "/v1/responses",
		Headers: http.Header{"Content-Type": {"application/json"}},
		Body:    body,
	}
}

func buildResponsesPlainFunctionOnlyRequest() *httpclient.Request {
	body := []byte(`{
		"model":"deepseek-v4.1-flash",
		"stream":true,
		"input":"Read README.md",
		"tools":[
			{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}
		]
	}`)
	return &httpclient.Request{
		Method:  http.MethodPost,
		Path:    "/v1/responses",
		URL:     "/v1/responses",
		Headers: http.Header{"Content-Type": {"application/json"}},
		Body:    body,
	}
}

func writeRawChunkedSSEFrame(buf *strings.Builder, data string) {
	payload := fmt.Sprintf("data: %s\n\n", data)
	fmt.Fprintf(buf, "%x\r\n%s\r\n", len(payload), payload)
}

func buildOpenAIChatStreamRequest() *httpclient.Request {
	return &httpclient.Request{
		Method:  http.MethodPost,
		Path:    "/v1/chat/completions",
		URL:     "/v1/chat/completions",
		Headers: http.Header{"Content-Type": {"application/json"}},
		Body: []byte(`{
			"model":"deepseek-v4.1-flash",
			"stream":true,
			"messages":[{"role":"user","content":"call apply_patch"}],
			"tools":[{"type":"function","function":{"name":"apply_patch","parameters":{"type":"object","properties":{"input":{"type":"string"}}}}}]
		}`),
	}
}

func buildAnthropicMessagesStreamRequest() *httpclient.Request {
	return &httpclient.Request{
		Method:  http.MethodPost,
		Path:    "/v1/messages",
		URL:     "/v1/messages",
		Headers: http.Header{"Content-Type": {"application/json"}},
		Body: []byte(`{
			"model":"deepseek-v4.1-flash",
			"max_tokens":256,
			"stream":true,
			"messages":[{"role":"user","content":"call tool"}],
			"tools":[{"name":"get_weather","description":"Weather","input_schema":{"type":"object","properties":{"city":{"type":"string"}}}}]
		}`),
	}
}

func decodeResponsesStreamEvents(t *testing.T, raw []*httpclient.StreamEvent) []responsestransformer.StreamEvent {
	t.Helper()
	out := make([]responsestransformer.StreamEvent, 0, len(raw))
	for _, ev := range raw {
		var decoded responsestransformer.StreamEvent
		require.NoError(t, json.Unmarshal(ev.Data, &decoded))
		out = append(out, decoded)
	}
	return out
}

// M1 & M2: P0-1 regression — >16 tool_call delta chunks with no preamble text or
// reasoning_content must never fail mid-stream during preReadLlmStream probing.
func TestCommandCodeCompat_M1_M2_LongToolCallStreamsBeyondProbeLimit(t *testing.T) {
	t.Run("M1 custom apply_patch 25 chunks without reasoning succeeds with usage", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)

			// 25 delta.tool_calls chunks (> probeLimit=16), no text, no reasoning_content.
			writeOpenAISSEData(w, flusher, `{"id":"chat_m1","object":"chat.completion.chunk","created":1700000001,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_patch_1","type":"function","function":{"name":"apply_patch","arguments":"{\"input\":\""}}]},"finish_reason":null}]}`)
			for i := 0; i < 23; i++ {
				writeOpenAISSEData(w, flusher, fmt.Sprintf(`{"id":"chat_m1","object":"chat.completion.chunk","created":1700000001,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"L%02d\\n"}}]},"finish_reason":null}]}`, i))
			}
			writeOpenAISSEData(w, flusher, `{"id":"chat_m1","object":"chat.completion.chunk","created":1700000001,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"end\"}"}}]},"finish_reason":null}]}`)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m1","object":"chat.completion.chunk","created":1700000001,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m1","object":"chat.completion.chunk","created":1700000001,"model":"deepseek-v4.1-flash","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}`)
			writeOpenAISSEData(w, flusher, `[DONE]`)
		}))
		defer srv.Close()

		fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), &biz.RetryPolicy{
			Enabled:                        true,
			MaxSingleChannelRetries:        2,
			MaxChannelRetries:              0,
			StreamFirstEventTimeoutSeconds: 30,
		}, openAICompatTestChannelSpec{
			name:     "commandcode-deepseek",
			baseURL:  srv.URL,
			settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
		})

		res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
		require.NoError(t, err)
		require.NotNil(t, res.ChatCompletionStream)

		rawEvents, err := streams.All(res.ChatCompletionStream)
		require.NoError(t, err)
		require.NoError(t, res.ChatCompletionStream.Close())
		require.EqualValues(t, 1, attempts.Load())

		events := decodeResponsesStreamEvents(t, rawEvents)
		var (
			sawAdded, sawDelta, sawInputDone, sawItemDone bool
			inputDeltas                                   strings.Builder
			completed                                     *responsestransformer.Response
		)
		for _, ev := range events {
			switch ev.Type {
			case responsestransformer.StreamEventTypeOutputItemAdded:
				if ev.Item != nil && ev.Item.Type == "custom_tool_call" {
					sawAdded = true
				}
			case responsestransformer.StreamEventTypeCustomToolCallInputDelta:
				sawDelta = true
				inputDeltas.WriteString(ev.Delta)
			case responsestransformer.StreamEventTypeCustomToolCallInputDone:
				sawInputDone = true
			case responsestransformer.StreamEventTypeOutputItemDone:
				if ev.Item != nil && ev.Item.Type == "custom_tool_call" {
					sawItemDone = true
					require.Equal(t, "call_patch_1", ev.Item.CallID)
					require.Equal(t, "apply_patch", ev.Item.Name)
				}
			case responsestransformer.StreamEventTypeResponseCompleted:
				completed = ev.Response
			}
		}
		require.True(t, sawAdded)
		require.True(t, sawDelta)
		require.True(t, sawInputDone)
		require.True(t, sawItemDone)
		require.NotNil(t, completed)
		require.NotNil(t, completed.Usage)
		require.Equal(t, int64(100), completed.Usage.InputTokens)
		require.Equal(t, int64(50), completed.Usage.OutputTokens)
		require.Equal(t, int64(150), completed.Usage.TotalTokens)
		require.Contains(t, inputDeltas.String(), "L00\n")
		require.Contains(t, inputDeltas.String(), "L22\nend")

		execs, err := fixture.client.RequestExecution.Query().All(fixture.ctx)
		require.NoError(t, err)
		require.Len(t, execs, 1)
		require.Equal(t, requestexecution.StatusCompleted, execs[0].Status)

		reqs, err := fixture.client.Request.Query().All(fixture.ctx)
		require.NoError(t, err)
		require.Len(t, reqs, 1)
		require.Equal(t, request.StatusCompleted, reqs[0].Status)
	})

	t.Run("M2 ordinary function tool 20 chunks buffered under active bindings succeeds", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)

			writeOpenAISSEData(w, flusher, `{"id":"chat_m2","object":"chat.completion.chunk","created":1700000002,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_fn_1","type":"function","function":{"name":"echo_text","arguments":"{\"text\":\""}}]},"finish_reason":null}]}`)
			for i := 0; i < 18; i++ {
				writeOpenAISSEData(w, flusher, `{"id":"chat_m2","object":"chat.completion.chunk","created":1700000002,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"x"}}]},"finish_reason":null}]}`)
			}
			writeOpenAISSEData(w, flusher, `{"id":"chat_m2","object":"chat.completion.chunk","created":1700000002,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"}"}}]},"finish_reason":null}]}`)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m2","object":"chat.completion.chunk","created":1700000002,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
			writeOpenAISSEData(w, flusher, `[DONE]`)
		}))
		defer srv.Close()

		fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), &biz.RetryPolicy{
			Enabled:                        true,
			MaxSingleChannelRetries:        1,
			StreamFirstEventTimeoutSeconds: 30,
		}, openAICompatTestChannelSpec{
			name:     "commandcode-deepseek",
			baseURL:  srv.URL,
			settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
		})

		res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
		require.NoError(t, err)
		rawEvents, err := streams.All(res.ChatCompletionStream)
		require.NoError(t, err)
		require.NoError(t, res.ChatCompletionStream.Close())
		require.EqualValues(t, 1, attempts.Load())

		events := decodeResponsesStreamEvents(t, rawEvents)
		var fnDone *responsestransformer.Item
		for _, ev := range events {
			if ev.Type == responsestransformer.StreamEventTypeOutputItemDone && ev.Item != nil && ev.Item.Type == "function_call" {
				fnDone = ev.Item
			}
		}
		require.NotNil(t, fnDone)
		require.Equal(t, "call_fn_1", fnDone.CallID)
		require.Equal(t, "echo_text", fnDone.Name)
		require.JSONEq(t, `{"text":"xxxxxxxxxxxxxxxxxx"}`, fnDone.Arguments)
	})
}

// M3 & M4: Pure EOF without finish_reason or [DONE] must stay fail-closed
// whether the JSON is truncated (M3) or complete (M4), both pre-commit and post-commit.
func TestCommandCodeCompat_M3_M4_PureEOFFailsClosed(t *testing.T) {
	cases := []struct {
		name       string
		chunks     int
		complete   bool
		postCommit bool
	}{
		{name: "M3a 5 chunks truncated JSON pure EOF fails pre-commit", chunks: 5, complete: false, postCommit: false},
		{name: "M3b 20 chunks truncated JSON pure EOF fails post-commit", chunks: 20, complete: false, postCommit: true},
		{name: "M4a 5 chunks complete JSON pure EOF fails pre-commit", chunks: 5, complete: true, postCommit: false},
		{name: "M4b 20 chunks complete JSON pure EOF fails post-commit", chunks: 20, complete: true, postCommit: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)

				writeOpenAISSEData(w, flusher, `{"id":"chat_eof","object":"chat.completion.chunk","created":1700000003,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_eof","type":"function","function":{"name":"apply_patch","arguments":"{\"input\":\"a"}}]},"finish_reason":null}]}`)
				for i := 1; i < tc.chunks-1; i++ {
					writeOpenAISSEData(w, flusher, `{"id":"chat_eof","object":"chat.completion.chunk","created":1700000003,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"b"}}]},"finish_reason":null}]}`)
				}
				if tc.complete {
					writeOpenAISSEData(w, flusher, `{"id":"chat_eof","object":"chat.completion.chunk","created":1700000003,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"}"}}]},"finish_reason":null}]}`)
				} else {
					writeOpenAISSEData(w, flusher, `{"id":"chat_eof","object":"chat.completion.chunk","created":1700000003,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"c"}}]},"finish_reason":null}]}`)
				}
				// Deliberately NO finish_reason and NO [DONE]: abrupt EOF.
			}))
			defer srv.Close()

			fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), &biz.RetryPolicy{
				Enabled:                        true,
				MaxSingleChannelRetries:        0,
				MaxChannelRetries:              0,
				StreamFirstEventTimeoutSeconds: 30,
			}, openAICompatTestChannelSpec{
				name:     "commandcode-deepseek",
				baseURL:  srv.URL,
				settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
			})

			res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
			if !tc.postCommit {
				require.ErrorIs(t, err, transformer.ErrIncompleteToolCall)
				require.Nil(t, res.ChatCompletionStream)
			} else {
				require.NoError(t, err)
				require.NotNil(t, res.ChatCompletionStream)
				rawEvents, streamErr := streams.All(res.ChatCompletionStream)
				require.NoError(t, streamErr)
				require.NoError(t, res.ChatCompletionStream.Close())

				events := decodeResponsesStreamEvents(t, rawEvents)
				var sawFailed bool
				for _, ev := range events {
					require.NotEqual(t, responsestransformer.StreamEventTypeOutputItemDone, ev.Type)
					require.NotEqual(t, responsestransformer.StreamEventTypeResponseCompleted, ev.Type)
					if ev.Type == responsestransformer.StreamEventTypeResponseFailed {
						sawFailed = true
						require.NotNil(t, ev.Response)
						require.NotNil(t, ev.Response.Error)
						require.Equal(t, "tool_call_integrity", ev.Response.Error.Code)
					}
				}
				require.True(t, sawFailed, "post-commit pure EOF must emit response.failed(code=tool_call_integrity)")
			}

			execs, qErr := fixture.client.RequestExecution.Query().All(fixture.ctx)
			require.NoError(t, qErr)
			require.Len(t, execs, 1)
			require.Equal(t, requestexecution.StatusFailed, execs[0].Status)
			require.Contains(t, execs[0].ErrorMessage, "unfinished Chat tool calls")
			require.NotContains(t, execs[0].ErrorMessage, "stream ended without terminal event")
		})
	}
}

// M5: P0-2 PG fidelity — pre-commit failures must persist the real causal error
// in request_executions.error_message, never overwritten by Close().
func TestCommandCodeCompat_M5_PreCommitErrorPreservedInExecutionDB(t *testing.T) {
	cases := []struct {
		name            string
		emptyDetection  bool
		writeUpstream   func(w http.ResponseWriter, flusher http.Flusher)
		wantErrContains string
	}{
		{
			name: "M5a SSE provider error frame on 3rd frame",
			writeUpstream: func(w http.ResponseWriter, flusher http.Flusher) {
				writeOpenAISSEData(w, flusher, `{"id":"chat_err","object":"chat.completion.chunk","created":1700000010,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`)
				writeOpenAISSEData(w, flusher, `{"id":"chat_err","object":"chat.completion.chunk","created":1700000010,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"content":""},"finish_reason":null}]}`)
				writeOpenAISSEData(w, flusher, `{"error":{"message":"upstream overloaded","type":"server_error"}}`)
			},
			wantErrContains: "upstream overloaded",
		},
		{
			name: "M5b 5 frames truncated tool_call plus EOF",
			writeUpstream: func(w http.ResponseWriter, flusher http.Flusher) {
				writeOpenAISSEData(w, flusher, `{"id":"chat_trunc","object":"chat.completion.chunk","created":1700000011,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"apply_patch","arguments":"{\"input\":\""}}]},"finish_reason":null}]}`)
				for i := 0; i < 4; i++ {
					writeOpenAISSEData(w, flusher, `{"id":"chat_trunc","object":"chat.completion.chunk","created":1700000011,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"part"}}]},"finish_reason":null}]}`)
				}
			},
			wantErrContains: "tool call integrity failure: unfinished Chat tool calls",
		},
		{
			name:           "M5c preamble only plus DONE triggers ErrEmptyResponse",
			emptyDetection: true,
			writeUpstream: func(w http.ResponseWriter, flusher http.Flusher) {
				writeOpenAISSEData(w, flusher, `{"id":"chat_empty","object":"chat.completion.chunk","created":1700000012,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`)
				writeOpenAISSEData(w, flusher, `[DONE]`)
			},
			wantErrContains: "empty response detected",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				tc.writeUpstream(w, flusher)
			}))
			defer srv.Close()

			fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), &biz.RetryPolicy{
				Enabled:                        true,
				MaxSingleChannelRetries:        0,
				MaxChannelRetries:              0,
				EmptyResponseDetection:         tc.emptyDetection,
				StreamFirstEventTimeoutSeconds: 30,
			}, openAICompatTestChannelSpec{
				name:     "commandcode-deepseek",
				baseURL:  srv.URL,
				settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
			})

			res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
			require.Error(t, err)
			require.Nil(t, res.ChatCompletionStream)

			execs, qErr := fixture.client.RequestExecution.Query().All(fixture.ctx)
			require.NoError(t, qErr)
			require.Len(t, execs, 1)
			require.Equal(t, requestexecution.StatusFailed, execs[0].Status)
			require.Contains(t, execs[0].ErrorMessage, tc.wantErrContains)
			require.NotContains(t, execs[0].ErrorMessage, "stream ended without terminal event or completed response")
		})
	}
}

// M6: P0-2 direct pass-through path — pre-commit SSE 429 error on /v1/chat/completions
// must preserve "rate limited" in attempt 1 execution DB and trigger channel failover.
func TestCommandCodeCompat_M6_DirectPassThroughPreCommitErrorPreservedAndFailsOver(t *testing.T) {
	var ch1Attempts, ch2Attempts atomic.Int32

	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch1Attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeOpenAISSEData(w, flusher, `{"id":"chat_rl","object":"chat.completion.chunk","created":1700000020,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`)
		writeOpenAISSEData(w, flusher, `{"error":{"message":"rate limited","code":"rate_limit_error"}}`)
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch2Attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeOpenAISSEData(w, flusher, `{"id":"chat_ok","object":"chat.completion.chunk","created":1700000021,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"failover ok"},"finish_reason":null}]}`)
		writeOpenAISSEData(w, flusher, `{"id":"chat_ok","object":"chat.completion.chunk","created":1700000021,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
		writeOpenAISSEData(w, flusher, `[DONE]`)
	}))
	defer srv2.Close()

	fixture := newOpenAICompatStreamFixture(t, openaitransformer.NewInboundTransformer(), &biz.RetryPolicy{
		Enabled:                        true,
		MaxSingleChannelRetries:        2,
		MaxChannelRetries:              1,
		StreamFirstEventTimeoutSeconds: 30,
	},
		openAICompatTestChannelSpec{name: "ch1-pt", baseURL: srv1.URL, settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)}},
		openAICompatTestChannelSpec{name: "ch2-pt", baseURL: srv2.URL, settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)}},
	)

	res, err := fixture.orchestrator.Process(fixture.ctx, buildOpenAIChatStreamRequest())
	require.NoError(t, err)
	require.NotNil(t, res.ChatCompletionStream)
	events, err := streams.All(res.ChatCompletionStream)
	require.NoError(t, err)
	require.NoError(t, res.ChatCompletionStream.Close())

	require.EqualValues(t, 1, ch1Attempts.Load())
	require.EqualValues(t, 1, ch2Attempts.Load())

	var combined string
	for _, ev := range events {
		combined += string(ev.Data)
	}
	require.Contains(t, combined, "failover ok")
	require.NotContains(t, combined, "rate limited")

	execs, err := fixture.client.RequestExecution.Query().Order(ent.Asc(requestexecution.FieldID)).All(fixture.ctx)
	require.NoError(t, err)
	require.Len(t, execs, 2)
	require.Equal(t, requestexecution.StatusFailed, execs[0].Status)
	require.Contains(t, execs[0].ErrorMessage, "rate limited")
	require.NotContains(t, execs[0].ErrorMessage, "stream ended without terminal event")
	require.Equal(t, requestexecution.StatusCompleted, execs[1].Status)
}

// M7: P1-1 — repeated full tool name, incremental fragments, and cumulative prefix
// all restore to exact "apply_patch" on both /v1/responses and /v1/chat/completions.
func TestCommandCodeCompat_M7_ToolCallNameDeduplication(t *testing.T) {
	variants := []struct {
		name   string
		frames []string
	}{
		{
			name: "repeated full name on every frame",
			frames: []string{
				`{"id":"chat_m7a","object":"chat.completion.chunk","created":1700000030,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_m7","type":"function","function":{"name":"apply_patch","arguments":"{\"input\":\"a"}}]},"finish_reason":null}]}`,
				`{"id":"chat_m7a","object":"chat.completion.chunk","created":1700000030,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_m7","type":"function","function":{"name":"apply_patch","arguments":"b\"}"}}]},"finish_reason":null}]}`,
				`{"id":"chat_m7a","object":"chat.completion.chunk","created":1700000030,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				`[DONE]`,
			},
		},
		{
			name: "incremental fragments",
			frames: []string{
				`{"id":"chat_m7b","object":"chat.completion.chunk","created":1700000031,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_m7","type":"function","function":{"name":"ap","arguments":""}}]},"finish_reason":null}]}`,
				`{"id":"chat_m7b","object":"chat.completion.chunk","created":1700000031,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"ply_patch","arguments":"{\"input\":\"ab\"}"}}]},"finish_reason":null}]}`,
				`{"id":"chat_m7b","object":"chat.completion.chunk","created":1700000031,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				`[DONE]`,
			},
		},
		{
			name: "cumulative prefix snapshot",
			frames: []string{
				`{"id":"chat_m7c","object":"chat.completion.chunk","created":1700000032,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_m7","type":"function","function":{"name":"ap","arguments":""}}]},"finish_reason":null}]}`,
				`{"id":"chat_m7c","object":"chat.completion.chunk","created":1700000032,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"apply_patch","arguments":"{\"input\":\"ab\"}"}}]},"finish_reason":null}]}`,
				`{"id":"chat_m7c","object":"chat.completion.chunk","created":1700000032,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				`[DONE]`,
			},
		},
	}

	for _, variant := range variants {
		t.Run("responses/"+variant.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				for _, frame := range variant.frames {
					writeOpenAISSEData(w, flusher, frame)
				}
			}))
			defer srv.Close()

			fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
				name:     "commandcode-deepseek",
				baseURL:  srv.URL,
				settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
			})

			res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
			require.NoError(t, err)
			rawEvents, err := streams.All(res.ChatCompletionStream)
			require.NoError(t, err)
			require.NoError(t, res.ChatCompletionStream.Close())

			events := decodeResponsesStreamEvents(t, rawEvents)
			var doneItem *responsestransformer.Item
			for _, ev := range events {
				if ev.Type == responsestransformer.StreamEventTypeOutputItemDone && ev.Item != nil && ev.Item.Type == "custom_tool_call" {
					doneItem = ev.Item
				}
			}
			require.NotNil(t, doneItem)
			require.Equal(t, "apply_patch", doneItem.Name)
			require.Equal(t, "ab", lo.FromPtr(doneItem.Input))
		})

		t.Run("chat_completions/"+variant.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				for _, frame := range variant.frames {
					writeOpenAISSEData(w, flusher, frame)
				}
			}))
			defer srv.Close()

			fixture := newOpenAICompatStreamFixture(t, openaitransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
				name:     "commandcode-deepseek",
				baseURL:  srv.URL,
				settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
			})

			res, err := fixture.orchestrator.Process(fixture.ctx, buildOpenAIChatStreamRequest())
			require.NoError(t, err)
			rawEvents, err := streams.All(res.ChatCompletionStream)
			require.NoError(t, err)
			require.NoError(t, res.ChatCompletionStream.Close())

			// Simulate a standard OpenAI Chat client concatenating delta.tool_calls[0].function.name & arguments.
			var gotName, gotArgs string
			for _, ev := range rawEvents {
				if strings.TrimSpace(string(ev.Data)) == "[DONE]" {
					continue
				}
				var chunk openaitransformer.Response
				require.NoError(t, json.Unmarshal(ev.Data, &chunk))
				for _, ch := range chunk.Choices {
					if ch.Delta == nil {
						continue
					}
					for _, tc := range ch.Delta.ToolCalls {
						gotName += tc.Function.Name
						gotArgs += tc.Function.Arguments
					}
				}
			}
			require.Equal(t, "apply_patch", gotName)
			require.JSONEq(t, `{"input":"ab"}`, gotArgs)
		})
	}
}

// M8: P1-2 — explicit [DONE] (including trailing space) without finish_reason
// cleanly finalizes text and valid complete tool calls, while truncated JSON or
// empty arguments + [DONE] and pure text EOF without [DONE] stay fail-closed.
func TestCommandCodeCompat_M8_ExplicitDoneWithoutFinishReason(t *testing.T) {
	t.Run("M8a text delta plus trailing-space DONE closes cleanly", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m8a","object":"chat.completion.chunk","created":1700000040,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"hello world"},"finish_reason":null}]}`)
			writeOpenAISSEData(w, flusher, `[DONE] `)
		}))
		defer srv.Close()

		fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
			name:     "commandcode-deepseek",
			baseURL:  srv.URL,
			settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
		})

		res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
		require.NoError(t, err)
		rawEvents, err := streams.All(res.ChatCompletionStream)
		require.NoError(t, err)
		require.NoError(t, res.ChatCompletionStream.Close())

		events := decodeResponsesStreamEvents(t, rawEvents)
		var sawTextDone, sawItemDone, sawCompleted bool
		for _, ev := range events {
			switch ev.Type {
			case responsestransformer.StreamEventTypeOutputTextDone:
				sawTextDone = true
				require.Equal(t, "hello world", ev.Text)
			case responsestransformer.StreamEventTypeOutputItemDone:
				sawItemDone = true
			case responsestransformer.StreamEventTypeResponseCompleted:
				sawCompleted = true
			}
		}
		require.True(t, sawTextDone)
		require.True(t, sawItemDone)
		require.True(t, sawCompleted)
	})

	t.Run("M8b valid complete tool calls plus explicit DONE flushes and completes", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m8b","object":"chat.completion.chunk","created":1700000041,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_patch_done","type":"function","function":{"name":"apply_patch","arguments":"{\"input\":\"done_patch\"}"}}]},"finish_reason":null}]}`)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m8b","object":"chat.completion.chunk","created":1700000041,"model":"deepseek-v4.1-flash","choices":[],"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45}}`)
			writeOpenAISSEData(w, flusher, `[DONE] `)
		}))
		defer srv.Close()

		fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
			name:     "commandcode-deepseek",
			baseURL:  srv.URL,
			settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
		})

		res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
		require.NoError(t, err)
		rawEvents, err := streams.All(res.ChatCompletionStream)
		require.NoError(t, err)
		require.NoError(t, res.ChatCompletionStream.Close())

		events := decodeResponsesStreamEvents(t, rawEvents)
		var completed *responsestransformer.Response
		var doneItem *responsestransformer.Item
		for _, ev := range events {
			if ev.Type == responsestransformer.StreamEventTypeOutputItemDone && ev.Item != nil && ev.Item.Type == "custom_tool_call" {
				doneItem = ev.Item
			}
			if ev.Type == responsestransformer.StreamEventTypeResponseCompleted {
				completed = ev.Response
			}
		}
		require.NotNil(t, doneItem)
		require.Equal(t, "done_patch", lo.FromPtr(doneItem.Input))
		require.NotNil(t, completed)
		require.NotNil(t, completed.Usage)
		require.Equal(t, int64(45), completed.Usage.TotalTokens)
	})

	t.Run("M8c truncated JSON or empty arguments plus explicit DONE fails closed", func(t *testing.T) {
		for _, args := range []string{`{"input":`, ``} {
			t.Run("args="+args, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					flusher := w.(http.Flusher)
					payload, err := json.Marshal(args)
					require.NoError(t, err)
					writeOpenAISSEData(w, flusher, fmt.Sprintf(`{"id":"chat_m8c","object":"chat.completion.chunk","created":1700000042,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_bad","type":"function","function":{"name":"apply_patch","arguments":%s}}]},"finish_reason":null}]}`, string(payload)))
					writeOpenAISSEData(w, flusher, `[DONE]`)
				}))
				defer srv.Close()

				fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), &biz.RetryPolicy{
					Enabled:                        true,
					MaxSingleChannelRetries:        0,
					MaxChannelRetries:              0,
					StreamFirstEventTimeoutSeconds: 30,
				}, openAICompatTestChannelSpec{
					name:     "commandcode-deepseek",
					baseURL:  srv.URL,
					settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
				})

				res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
				require.ErrorIs(t, err, transformer.ErrToolCallIntegrity)
				require.Nil(t, res.ChatCompletionStream)
			})
		}
	})

	t.Run("M8d pure text EOF without DONE does not synthesize response.completed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m8d","object":"chat.completion.chunk","created":1700000043,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"truncated text"},"finish_reason":null}]}`)
		}))
		defer srv.Close()

		fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
			name:     "commandcode-deepseek",
			baseURL:  srv.URL,
			settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
		})

		res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
		require.NoError(t, err)
		rawEvents, err := streams.All(res.ChatCompletionStream)
		require.NoError(t, err)
		require.NoError(t, res.ChatCompletionStream.Close())

		for _, ev := range decodeResponsesStreamEvents(t, rawEvents) {
			require.NotEqual(t, responsestransformer.StreamEventTypeResponseCompleted, ev.Type)
		}
	})

	t.Run("M8e plain function only without custom or namespace bindings", func(t *testing.T) {
		t.Run("valid complete JSON plus explicit DONE completes cleanly", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				writeOpenAISSEData(w, flusher, `{"id":"chat_m8e_ok","object":"chat.completion.chunk","created":1700000044,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_fn_ok","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"README.md\"}"}}]},"finish_reason":null}]}`)
				writeOpenAISSEData(w, flusher, `{"id":"chat_m8e_ok","object":"chat.completion.chunk","created":1700000044,"model":"deepseek-v4.1-flash","choices":[],"usage":{"prompt_tokens":18,"completion_tokens":7,"total_tokens":25}}`)
				writeOpenAISSEData(w, flusher, `[DONE] `)
			}))
			defer srv.Close()

			fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
				name:     "commandcode-deepseek",
				baseURL:  srv.URL,
				settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
			})

			res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesPlainFunctionOnlyRequest())
			require.NoError(t, err)
			rawEvents, err := streams.All(res.ChatCompletionStream)
			require.NoError(t, err)
			require.NoError(t, res.ChatCompletionStream.Close())

			events := decodeResponsesStreamEvents(t, rawEvents)
			var doneItem *responsestransformer.Item
			var completed *responsestransformer.Response
			for _, ev := range events {
				require.NotEqual(t, responsestransformer.StreamEventTypeResponseFailed, ev.Type)
				if ev.Type == responsestransformer.StreamEventTypeOutputItemDone && ev.Item != nil {
					doneItem = ev.Item
				}
				if ev.Type == responsestransformer.StreamEventTypeResponseCompleted {
					completed = ev.Response
				}
			}
			require.NotNil(t, doneItem)
			require.Equal(t, "function_call", doneItem.Type)
			require.Equal(t, "call_fn_ok", doneItem.CallID)
			require.Equal(t, "read_file", doneItem.Name)
			require.JSONEq(t, `{"path":"README.md"}`, doneItem.Arguments)
			require.NotNil(t, completed)
			require.Equal(t, "completed", lo.FromPtr(completed.Status))
			require.NotNil(t, completed.Usage)
			require.Equal(t, int64(25), completed.Usage.TotalTokens)

			execs, err := fixture.client.RequestExecution.Query().All(fixture.ctx)
			require.NoError(t, err)
			require.Len(t, execs, 1)
			require.Equal(t, requestexecution.StatusCompleted, execs[0].Status)
		})

		for _, args := range []string{`{"path":`, ``} {
			t.Run("truncated JSON or empty arguments plus explicit DONE fails closed/"+args, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					flusher := w.(http.Flusher)
					payload, err := json.Marshal(args)
					require.NoError(t, err)
					writeOpenAISSEData(w, flusher, fmt.Sprintf(`{"id":"chat_m8e_bad","object":"chat.completion.chunk","created":1700000045,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_fn_bad","type":"function","function":{"name":"read_file","arguments":%s}}]},"finish_reason":null}]}`, string(payload)))
					writeOpenAISSEData(w, flusher, `[DONE]`)
				}))
				defer srv.Close()

				fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
					name:     "commandcode-deepseek",
					baseURL:  srv.URL,
					settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
				})

				res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesPlainFunctionOnlyRequest())
				require.NoError(t, err)
				rawEvents, err := streams.All(res.ChatCompletionStream)
				require.NoError(t, err)
				require.NoError(t, res.ChatCompletionStream.Close())

				var failed *responsestransformer.Response
				for _, ev := range decodeResponsesStreamEvents(t, rawEvents) {
					require.NotEqual(t, responsestransformer.StreamEventTypeOutputItemDone, ev.Type)
					require.NotEqual(t, responsestransformer.StreamEventTypeResponseCompleted, ev.Type)
					if ev.Type == responsestransformer.StreamEventTypeResponseFailed {
						failed = ev.Response
					}
				}
				require.NotNil(t, failed)
				require.NotNil(t, failed.Error)
				require.Equal(t, "tool_call_integrity", failed.Error.Code)

				reqs, err := fixture.client.Request.Query().All(fixture.ctx)
				require.NoError(t, err)
				require.Len(t, reqs, 1)
				require.Equal(t, request.StatusFailed, reqs[0].Status)
			})
		}

		t.Run("valid complete JSON plus pure EOF without DONE fails closed", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				writeOpenAISSEData(w, flusher, `{"id":"chat_m8e_eof","object":"chat.completion.chunk","created":1700000046,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_fn_eof","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"README.md\"}"}}]},"finish_reason":null}]}`)
			}))
			defer srv.Close()

			fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
				name:     "commandcode-deepseek",
				baseURL:  srv.URL,
				settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
			})

			res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesPlainFunctionOnlyRequest())
			require.NoError(t, err)
			rawEvents, err := streams.All(res.ChatCompletionStream)
			require.NoError(t, err)
			require.NoError(t, res.ChatCompletionStream.Close())

			var failed *responsestransformer.Response
			for _, ev := range decodeResponsesStreamEvents(t, rawEvents) {
				require.NotEqual(t, responsestransformer.StreamEventTypeOutputItemDone, ev.Type)
				require.NotEqual(t, responsestransformer.StreamEventTypeResponseCompleted, ev.Type)
				if ev.Type == responsestransformer.StreamEventTypeResponseFailed {
					failed = ev.Response
				}
			}
			require.NotNil(t, failed)
			require.NotNil(t, failed.Error)
			require.Equal(t, "tool_call_integrity", failed.Error.Code)

			reqs, err := fixture.client.Request.Query().All(fixture.ctx)
			require.NoError(t, err)
			require.Len(t, reqs, 1)
			require.Equal(t, request.StatusFailed, reqs[0].Status)
		})
	})
}

// M4c: F3 — real HTTP chunked premature EOF (Hijack close without terminating 0\r\n\r\n chunk)
// mid-tool-call must preserve both ErrIncompleteToolCall and io.ErrUnexpectedEOF and emit
// response.failed(code="tool_call_integrity") downstream.
func TestCommandCodeCompat_M4c_ChunkedPrematureEOFPreservesToolCallIntegrity(t *testing.T) {
	newHijackedChunkedServer := func(t *testing.T, frames []string) *httptest.Server {
		t.Helper()
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Drain request body before hijacking so TCP sends a clean FIN rather than RST on Windows.
			_, _ = io.Copy(io.Discard, r.Body)
			hijacker, ok := w.(http.Hijacker)
			require.True(t, ok)
			conn, bufrw, err := hijacker.Hijack()
			require.NoError(t, err)
			var raw strings.Builder
			raw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
			for _, frame := range frames {
				writeRawChunkedSSEFrame(&raw, frame)
			}
			// Deliberately omit the terminating 0\r\n\r\n chunk so net/http returns io.ErrUnexpectedEOF.
			_, _ = bufrw.WriteString(raw.String())
			_ = bufrw.Flush()
			if cw, ok := conn.(interface{ CloseWrite() error }); ok {
				_ = cw.CloseWrite()
			}
			_ = conn.Close()
		}))
	}

	t.Run("pre-commit responsesToolStream wraps both ErrIncompleteToolCall and io.ErrUnexpectedEOF", func(t *testing.T) {
		srv := newHijackedChunkedServer(t, []string{
			`{"id":"chat_chunked_pre","object":"chat.completion.chunk","created":1700000070,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"apply_patch","arguments":"{\"input\":\"a"}}]},"finish_reason":null}]}`,
			`{"id":"chat_chunked_pre","object":"chat.completion.chunk","created":1700000070,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"b"}}]},"finish_reason":null}]}`,
		})
		defer srv.Close()

		fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), &biz.RetryPolicy{
			Enabled:                        true,
			MaxSingleChannelRetries:        0,
			MaxChannelRetries:              0,
			StreamFirstEventTimeoutSeconds: 30,
		}, openAICompatTestChannelSpec{
			name:     "commandcode-deepseek",
			baseURL:  srv.URL,
			settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
		})

		res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
		require.Nil(t, res.ChatCompletionStream)
		require.ErrorIs(t, err, transformer.ErrIncompleteToolCall)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)

		execs, qErr := fixture.client.RequestExecution.Query().All(fixture.ctx)
		require.NoError(t, qErr)
		require.Len(t, execs, 1)
		require.Equal(t, requestexecution.StatusFailed, execs[0].Status)
		require.Contains(t, execs[0].ErrorMessage, "unfinished Chat tool calls")
	})

	t.Run("post-commit responsesToolStream emits response.failed with tool_call_integrity", func(t *testing.T) {
		srv := newHijackedChunkedServer(t, []string{
			`{"id":"chat_chunked_post","object":"chat.completion.chunk","created":1700000071,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"starting patch"},"finish_reason":null}]}`,
			`{"id":"chat_chunked_post","object":"chat.completion.chunk","created":1700000071,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"apply_patch","arguments":"{\"input\":\"a"}}]},"finish_reason":null}]}`,
		})
		defer srv.Close()

		fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), &biz.RetryPolicy{
			Enabled:                        true,
			MaxSingleChannelRetries:        0,
			MaxChannelRetries:              0,
			StreamFirstEventTimeoutSeconds: 30,
		}, openAICompatTestChannelSpec{
			name:     "commandcode-deepseek",
			baseURL:  srv.URL,
			settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
		})

		res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
		require.NoError(t, err)
		require.NotNil(t, res.ChatCompletionStream)
		rawEvents, streamErr := streams.All(res.ChatCompletionStream)
		require.NoError(t, streamErr)
		require.NoError(t, res.ChatCompletionStream.Close())

		var failed *responsestransformer.Response
		for _, ev := range decodeResponsesStreamEvents(t, rawEvents) {
			require.NotEqual(t, responsestransformer.StreamEventTypeResponseCompleted, ev.Type)
			if ev.Type == responsestransformer.StreamEventTypeResponseFailed {
				failed = ev.Response
			}
		}
		require.NotNil(t, failed)
		require.NotNil(t, failed.Error)
		require.Equal(t, "tool_call_integrity", failed.Error.Code)

		execs, qErr := fixture.client.RequestExecution.Query().All(fixture.ctx)
		require.NoError(t, qErr)
		require.Len(t, execs, 1)
		require.Equal(t, requestexecution.StatusFailed, execs[0].Status)
	})

	t.Run("post-commit plain function only emits response.failed with tool_call_integrity", func(t *testing.T) {
		srv := newHijackedChunkedServer(t, []string{
			`{"id":"chat_chunked_fn","object":"chat.completion.chunk","created":1700000072,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_fn_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":"}}]},"finish_reason":null}]}`,
		})
		defer srv.Close()

		fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
			name:     "commandcode-deepseek",
			baseURL:  srv.URL,
			settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
		})

		res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesPlainFunctionOnlyRequest())
		require.NoError(t, err)
		require.NotNil(t, res.ChatCompletionStream)
		rawEvents, streamErr := streams.All(res.ChatCompletionStream)
		require.NoError(t, streamErr)
		require.NoError(t, res.ChatCompletionStream.Close())

		var failed *responsestransformer.Response
		for _, ev := range decodeResponsesStreamEvents(t, rawEvents) {
			require.NotEqual(t, responsestransformer.StreamEventTypeOutputItemDone, ev.Type)
			require.NotEqual(t, responsestransformer.StreamEventTypeResponseCompleted, ev.Type)
			if ev.Type == responsestransformer.StreamEventTypeResponseFailed {
				failed = ev.Response
			}
		}
		require.NotNil(t, failed)
		require.NotNil(t, failed.Error)
		require.Equal(t, "tool_call_integrity", failed.Error.Code)

		execs, qErr := fixture.client.RequestExecution.Query().All(fixture.ctx)
		require.NoError(t, qErr)
		require.Len(t, execs, 1)
		require.Equal(t, requestexecution.StatusFailed, execs[0].Status)
	})
}

// M9: P1-3 — Anthropic /v1/messages inbound stream normalizes finish_reason:"stop"
// with client tool_calls to stop_reason:"tool_use", while preserving "length"->"max_tokens".
func TestCommandCodeCompat_M9_AnthropicStopReasonWithToolCalls(t *testing.T) {
	cases := []struct {
		finishReason   string
		wantStopReason string
	}{
		{finishReason: "stop", wantStopReason: "tool_use"},
		{finishReason: "length", wantStopReason: "max_tokens"},
	}

	for _, tc := range cases {
		t.Run("finish_reason="+tc.finishReason, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				writeOpenAISSEData(w, flusher, `{"id":"chat_m9","object":"chat.completion.chunk","created":1700000050,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_w1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"NYC\"}"}}]},"finish_reason":null}]}`)
				writeOpenAISSEData(w, flusher, fmt.Sprintf(`{"id":"chat_m9","object":"chat.completion.chunk","created":1700000050,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{},"finish_reason":%q}]}`, tc.finishReason))
				writeOpenAISSEData(w, flusher, `{"id":"chat_m9","object":"chat.completion.chunk","created":1700000050,"model":"deepseek-v4.1-flash","choices":[],"usage":{"prompt_tokens":20,"completion_tokens":10,"total_tokens":30}}`)
				writeOpenAISSEData(w, flusher, `[DONE]`)
			}))
			defer srv.Close()

			fixture := newOpenAICompatStreamFixture(t, anthropictransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
				name:     "commandcode-deepseek",
				baseURL:  srv.URL,
				settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
			})

			res, err := fixture.orchestrator.Process(fixture.ctx, buildAnthropicMessagesStreamRequest())
			require.NoError(t, err)
			rawEvents, err := streams.All(res.ChatCompletionStream)
			require.NoError(t, err)
			require.NoError(t, res.ChatCompletionStream.Close())

			var gotStopReason string
			for _, ev := range rawEvents {
				if ev.Type != "message_delta" {
					continue
				}
				var decoded anthropictransformer.StreamEvent
				require.NoError(t, json.Unmarshal(ev.Data, &decoded))
				if decoded.Delta != nil && decoded.Delta.StopReason != nil {
					gotStopReason = *decoded.Delta.StopReason
				}
			}
			require.Equal(t, tc.wantStopReason, gotStopReason)
		})
	}
}

// M10: P1-4 — zero placeholder usage on the finish_reason frame must not seal
// the stream early and drop the subsequent real usage frame on either /v1/responses
// or /v1/messages; single-frame non-zero usage without [DONE] still seals immediately.
func TestCommandCodeCompat_M10_PlaceholderZeroUsageDeferredToRealUsage(t *testing.T) {
	t.Run("responses zero placeholder defers to real usage frame", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m10r","object":"chat.completion.chunk","created":1700000060,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"answer"},"finish_reason":null}]}`)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m10r","object":"chat.completion.chunk","created":1700000060,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m10r","object":"chat.completion.chunk","created":1700000060,"model":"deepseek-v4.1-flash","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}`)
			writeOpenAISSEData(w, flusher, `[DONE]`)
		}))
		defer srv.Close()

		fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
			name:     "commandcode-deepseek",
			baseURL:  srv.URL,
			settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
		})

		res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
		require.NoError(t, err)
		rawEvents, err := streams.All(res.ChatCompletionStream)
		require.NoError(t, err)
		require.NoError(t, res.ChatCompletionStream.Close())

		events := decodeResponsesStreamEvents(t, rawEvents)
		var completed *responsestransformer.Response
		for _, ev := range events {
			if ev.Type == responsestransformer.StreamEventTypeResponseCompleted {
				completed = ev.Response
			}
		}
		require.NotNil(t, completed)
		require.NotNil(t, completed.Usage)
		require.Equal(t, int64(100), completed.Usage.InputTokens)
		require.Equal(t, int64(50), completed.Usage.OutputTokens)
		require.Equal(t, int64(150), completed.Usage.TotalTokens)
	})

	t.Run("anthropic zero placeholder defers to real usage frame", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m10a","object":"chat.completion.chunk","created":1700000061,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"answer"},"finish_reason":null}]}`)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m10a","object":"chat.completion.chunk","created":1700000061,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m10a","object":"chat.completion.chunk","created":1700000061,"model":"deepseek-v4.1-flash","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}`)
			writeOpenAISSEData(w, flusher, `[DONE]`)
		}))
		defer srv.Close()

		fixture := newOpenAICompatStreamFixture(t, anthropictransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
			name:     "commandcode-deepseek",
			baseURL:  srv.URL,
			settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
		})

		res, err := fixture.orchestrator.Process(fixture.ctx, buildAnthropicMessagesStreamRequest())
		require.NoError(t, err)
		rawEvents, err := streams.All(res.ChatCompletionStream)
		require.NoError(t, err)
		require.NoError(t, res.ChatCompletionStream.Close())

		var deltaUsage *anthropictransformer.Usage
		for _, ev := range rawEvents {
			if ev.Type != "message_delta" {
				continue
			}
			var decoded anthropictransformer.StreamEvent
			require.NoError(t, json.Unmarshal(ev.Data, &decoded))
			deltaUsage = decoded.Usage
		}
		require.NotNil(t, deltaUsage)
		require.Equal(t, int64(100), deltaUsage.InputTokens)
		require.Equal(t, int64(50), deltaUsage.OutputTokens)
	})

	t.Run("single-frame non-zero usage without DONE seals immediately without blocking", func(t *testing.T) {
		releaseUpstream := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			writeOpenAISSEData(w, flusher, `{"id":"chat_m10s","object":"chat.completion.chunk","created":1700000062,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"fast"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)
			select {
			case <-releaseUpstream:
			case <-r.Context().Done():
			}
		}))
		defer func() {
			close(releaseUpstream)
			srv.Close()
		}()

		fixture := newOpenAICompatStreamFixture(t, responsestransformer.NewInboundTransformer(), nil, openAICompatTestChannelSpec{
			name:     "commandcode-deepseek",
			baseURL:  srv.URL,
			settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(false)},
		})

		res, err := fixture.orchestrator.Process(fixture.ctx, buildResponsesToolCompatRequest())
		require.NoError(t, err)

		var completed *responsestransformer.Response
		for res.ChatCompletionStream.Next() {
			var ev responsestransformer.StreamEvent
			require.NoError(t, json.Unmarshal(res.ChatCompletionStream.Current().Data, &ev))
			if ev.Type == responsestransformer.StreamEventTypeResponseCompleted {
				completed = ev.Response
				break
			}
		}
		require.NoError(t, res.ChatCompletionStream.Close())
		require.NotNil(t, completed, "single-frame non-zero usage must emit response.completed immediately without waiting for [DONE]")
		require.NotNil(t, completed.Usage)
		require.Equal(t, int64(15), completed.Usage.TotalTokens)
	})
}
