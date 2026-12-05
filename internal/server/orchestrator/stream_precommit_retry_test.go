package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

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
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	anthropictransformer "github.com/looplj/axonhub/llm/transformer/anthropic"
)

func writeSSEFrame(w http.ResponseWriter, flusher http.Flusher, eventType, data string) {
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, data)
	flusher.Flush()
}

func writeValidAnthropicStream(w http.ResponseWriter, flusher http.Flusher, msgID, text string) {
	writeSSEFrame(w, flusher, "message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":%q,"type":"message","role":"assistant","model":"minimax-m4","content":[],"usage":{"input_tokens":12,"output_tokens":0}}}`, msgID))
	writeSSEFrame(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
	writeSSEFrame(w, flusher, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"step 1"}}`)
	writeSSEFrame(w, flusher, "content_block_stop", `{"type":"content_block_stop","index":0}`)
	writeSSEFrame(w, flusher, "content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)
	writeSSEFrame(w, flusher, "content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":%q}}`, text))
	writeSSEFrame(w, flusher, "content_block_stop", `{"type":"content_block_stop","index":1}`)
	writeSSEFrame(w, flusher, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":8}}`)
	writeSSEFrame(w, flusher, "message_stop", `{"type":"message_stop"}`)
}

type anthropicStreamRetryFixture struct {
	ctx          context.Context
	client       *ent.Client
	orchestrator *ChatCompletionOrchestrator
	errCapture   *capturingOutboundErrorMW
}

type capturingOutboundErrorMW struct {
	*pipeline.DummyMiddleware
	errs []error
}

func (m *capturingOutboundErrorMW) OnOutboundRawError(_ context.Context, err error) {
	m.errs = append(m.errs, err)
}

type anthropicTestChannelSpec struct {
	name     string
	baseURL  string
	settings *objects.ChannelSettings
}

func newAnthropicStreamRetryFixture(
	t *testing.T,
	retryPolicy *biz.RetryPolicy,
	specs ...anthropicTestChannelSpec,
) *anthropicStreamRetryFixture {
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
	require.NoError(t, systemService.SetRetryPolicy(ctx, retryPolicy))

	bizChannels := make([]*biz.Channel, 0, len(specs))
	for _, spec := range specs {
		chBuilder := client.Channel.Create().
			SetType(channel.TypeAnthropic).
			SetName(spec.name).
			SetBaseURL(spec.baseURL).
			SetCredentials(objects.ChannelCredentials{APIKey: "test-api-key"}).
			SetSupportedModels([]string{"minimax-m4"}).
			SetDefaultTestModel("minimax-m4")
		if spec.settings != nil {
			chBuilder = chBuilder.SetSettings(spec.settings)
		}
		chRow, err := chBuilder.Save(ctx)
		require.NoError(t, err)

		outbound, err := anthropictransformer.NewOutboundTransformer(spec.baseURL, chRow.Credentials.APIKey)
		require.NoError(t, err)
		bizChannels = append(bizChannels, &biz.Channel{Channel: chRow, Outbound: outbound})
	}

	errCapture := &capturingOutboundErrorMW{DummyMiddleware: &pipeline.DummyMiddleware{}}

	return &anthropicStreamRetryFixture{
		ctx:        contexts.WithProjectID(ctx, project.ID),
		client:     client,
		errCapture: errCapture,
		orchestrator: &ChatCompletionOrchestrator{
			channelSelector: &staticChannelSelector{
				candidates: channelsToTestCandidates(bizChannels, "minimax-m4"),
			},
			Inbound:               anthropictransformer.NewInboundTransformer(),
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

func buildTestAnthropicStreamRequest() *httpclient.Request {
	return &httpclient.Request{
		Method: http.MethodPost,
		Path:   "/v1/messages",
		URL:    "/v1/messages",
		Headers: http.Header{
			"Content-Type": {"application/json"},
		},
		Body: []byte(`{"model":"minimax-m4","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"hello"}]}`),
	}
}

func TestOrchestrator_AnthropicDirectPassThrough_PreCommitTransientErrorRetriesSameChannel(t *testing.T) {
	cases := []struct {
		name         string
		errType      string
		errMessage   string
		expectedCode int
	}{
		{
			name:         "api_error unknown error 100 (1000)",
			errType:      "api_error",
			errMessage:   "unknown error, 100 (1000)",
			expectedCode: http.StatusInternalServerError,
		},
		{
			name:         "api_error unknown error 715 (1000)",
			errType:      "api_error",
			errMessage:   "unknown error, 715 (1000)",
			expectedCode: http.StatusInternalServerError,
		},
		{
			name:         "overloaded_error 529",
			errType:      "overloaded_error",
			errMessage:   "Overloaded",
			expectedCode: 529,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := attempts.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				flusher, ok := w.(http.Flusher)
				require.True(t, ok)

				if attempt == 1 {
					writeSSEFrame(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_attempt_1","type":"message","role":"assistant","model":"minimax-m4","content":[],"usage":{"input_tokens":12,"output_tokens":0}}}`)
					writeSSEFrame(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
					writeSSEFrame(w, flusher, "error", fmt.Sprintf(`{"type":"error","error":{"type":%q,"message":%q}}`, tc.errType, tc.errMessage))
					return
				}

				writeValidAnthropicStream(w, flusher, "msg_attempt_2", "clean recovery")
			}))
			defer srv.Close()

			fixture := newAnthropicStreamRetryFixture(t, &biz.RetryPolicy{
				Enabled:                 true,
				MaxSingleChannelRetries: 2,
				MaxChannelRetries:       0,
			}, anthropicTestChannelSpec{
				name:    "minimax-direct-pt",
				baseURL: srv.URL,
				settings: &objects.ChannelSettings{
					PassThroughBody: lo.ToPtr(true),
				},
			})

			res, err := fixture.orchestrator.Process(fixture.ctx, buildTestAnthropicStreamRequest())
			require.NoError(t, err)
			require.NotNil(t, res.ChatCompletionStream)

			events, err := streams.All(res.ChatCompletionStream)
			require.NoError(t, err)
			require.NoError(t, res.ChatCompletionStream.Close())

			require.EqualValues(t, 2, attempts.Load())
			var combined string
			for _, ev := range events {
				require.NotEqual(t, "error", ev.Type, "downstream must never see attempt 1 error frame")
				combined += string(ev.Data)
			}
			require.NotContains(t, combined, "msg_attempt_1")
			require.Contains(t, combined, "msg_attempt_2")
			require.Contains(t, combined, "clean recovery")

			require.Len(t, fixture.errCapture.errs, 1)
			var respErr *llm.ResponseError
			require.ErrorAs(t, fixture.errCapture.errs[0], &respErr)
			require.Equal(t, tc.expectedCode, respErr.StatusCode)

			reqs, err := fixture.client.Request.Query().All(fixture.ctx)
			require.NoError(t, err)
			require.Len(t, reqs, 1)
			require.Equal(t, request.StatusCompleted, reqs[0].Status)

			execs, err := fixture.client.RequestExecution.Query().All(fixture.ctx)
			require.NoError(t, err)
			require.Len(t, execs, 2)
			require.Equal(t, requestexecution.StatusFailed, execs[0].Status)
			require.Equal(t, requestexecution.StatusCompleted, execs[1].Status)
		})
	}
}

func TestOrchestrator_AnthropicDirectPassThrough_PreCommitClientErrorsFailFastWithCanonicalStatus(t *testing.T) {
	cases := []struct {
		name       string
		errType    string
		errMessage string
		wantStatus int
	}{
		{name: "invalid_request_error 400", errType: "invalid_request_error", errMessage: "invalid schema", wantStatus: http.StatusBadRequest},
		{name: "authentication_error 401", errType: "authentication_error", errMessage: "invalid api key", wantStatus: http.StatusUnauthorized},
		{name: "permission_error 403", errType: "permission_error", errMessage: "model forbidden", wantStatus: http.StatusForbidden},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			rawErrJSON := fmt.Sprintf(`{"type":"error","error":{"type":%q,"message":%q}}`, tc.errType, tc.errMessage)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				writeSSEFrame(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_err","type":"message","role":"assistant","model":"minimax-m4","content":[]}}`)
				writeSSEFrame(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
				writeSSEFrame(w, flusher, "error", rawErrJSON)
			}))
			defer srv.Close()

			fixture := newAnthropicStreamRetryFixture(t, &biz.RetryPolicy{
				Enabled:                 true,
				MaxSingleChannelRetries: 2,
				MaxChannelRetries:       0,
			}, anthropicTestChannelSpec{
				name:    "single-key-ch",
				baseURL: srv.URL,
				settings: &objects.ChannelSettings{
					PassThroughBody: lo.ToPtr(true),
				},
			})

			res, err := fixture.orchestrator.Process(fixture.ctx, buildTestAnthropicStreamRequest())
			require.Error(t, err)
			require.Nil(t, res.ChatCompletionStream)
			require.EqualValues(t, 1, attempts.Load(), "non-retryable client SSE error must fail fast on 1 attempt")

			httpErr := fixture.orchestrator.Inbound.TransformError(fixture.ctx, err)
			require.NotNil(t, httpErr)
			require.Equal(t, tc.wantStatus, httpErr.StatusCode)
			require.JSONEq(t, rawErrJSON, string(httpErr.Body))
		})
	}
}

func TestOrchestrator_AnthropicDirectPassThrough_PreCommitRateLimitSwitchesChannel(t *testing.T) {
	var ch1Attempts, ch2Attempts atomic.Int32
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch1Attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeSSEFrame(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_rl","type":"message","role":"assistant","model":"minimax-m4","content":[]}}`)
		writeSSEFrame(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
		writeSSEFrame(w, flusher, "error", `{"type":"error","error":{"type":"rate_limit_error","message":"too many requests"}}`)
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch2Attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeValidAnthropicStream(w, flusher, "msg_ch2", "switched channel")
	}))
	defer srv2.Close()

	fixture := newAnthropicStreamRetryFixture(t, &biz.RetryPolicy{
		Enabled:                 true,
		MaxSingleChannelRetries: 2,
		MaxChannelRetries:       1,
	},
		anthropicTestChannelSpec{name: "ch1", baseURL: srv1.URL, settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)}},
		anthropicTestChannelSpec{name: "ch2", baseURL: srv2.URL, settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)}},
	)

	res, err := fixture.orchestrator.Process(fixture.ctx, buildTestAnthropicStreamRequest())
	require.NoError(t, err)
	events, err := streams.All(res.ChatCompletionStream)
	require.NoError(t, err)
	require.NoError(t, res.ChatCompletionStream.Close())

	require.EqualValues(t, 1, ch1Attempts.Load(), "single-key 429 must skip same-channel retry")
	require.EqualValues(t, 1, ch2Attempts.Load(), "429 must switch to backup channel")
	var combined string
	for _, ev := range events {
		combined += string(ev.Data)
	}
	require.Contains(t, combined, "switched channel")
}

func TestOrchestrator_AnthropicDirectPassThrough_RetriesExhaustedReturnsCanonical500(t *testing.T) {
	var attempts atomic.Int32
	rawErrJSON := `{"type":"error","error":{"type":"api_error","message":"unknown error, 100 (1000)"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeSSEFrame(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_fail","type":"message","role":"assistant","model":"minimax-m4","content":[]}}`)
		writeSSEFrame(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
		writeSSEFrame(w, flusher, "error", rawErrJSON)
	}))
	defer srv.Close()

	fixture := newAnthropicStreamRetryFixture(t, &biz.RetryPolicy{
		Enabled:                 true,
		MaxSingleChannelRetries: 1,
		MaxChannelRetries:       0,
	}, anthropicTestChannelSpec{
		name:    "ch-exhaust",
		baseURL: srv.URL,
		settings: &objects.ChannelSettings{
			PassThroughBody: lo.ToPtr(true),
		},
	})

	_, err := fixture.orchestrator.Process(fixture.ctx, buildTestAnthropicStreamRequest())
	require.Error(t, err)
	require.EqualValues(t, 2, attempts.Load())

	httpErr := fixture.orchestrator.Inbound.TransformError(fixture.ctx, err)
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusInternalServerError, httpErr.StatusCode, "retries-exhausted pre-commit api_error must return canonical 500, not 0")
	require.JSONEq(t, rawErrJSON, string(httpErr.Body))
}

func TestOrchestrator_AnthropicDirectPassThrough_PostCommitErrorNeverRetries(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeSSEFrame(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_post","type":"message","role":"assistant","model":"minimax-m4","content":[]}}`)
		writeSSEFrame(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
		writeSSEFrame(w, flusher, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"real thought"}}`)
		writeSSEFrame(w, flusher, "error", `{"type":"error","error":{"type":"api_error","message":"mid-stream failure"}}`)
	}))
	defer srv.Close()

	fixture := newAnthropicStreamRetryFixture(t, &biz.RetryPolicy{
		Enabled:                 true,
		MaxSingleChannelRetries: 2,
		MaxChannelRetries:       1,
	}, anthropicTestChannelSpec{
		name:    "ch-post-commit",
		baseURL: srv.URL,
		settings: &objects.ChannelSettings{
			PassThroughBody: lo.ToPtr(true),
		},
	})

	res, err := fixture.orchestrator.Process(fixture.ctx, buildTestAnthropicStreamRequest())
	require.NoError(t, err)
	require.NotNil(t, res.ChatCompletionStream)

	events, err := streams.All(res.ChatCompletionStream)
	require.NoError(t, err)
	require.NoError(t, res.ChatCompletionStream.Close())

	require.EqualValues(t, 1, attempts.Load())
	errCount := 0
	for _, ev := range events {
		if ev.Type == "error" {
			errCount++
			require.JSONEq(t, `{"type":"error","error":{"type":"api_error","message":"mid-stream failure"}}`, string(ev.Data))
		}
	}
	require.Equal(t, 1, errCount)

	require.Len(t, fixture.errCapture.errs, 1)
	var respErr *llm.ResponseError
	require.ErrorAs(t, fixture.errCapture.errs[0], &respErr)
	require.Equal(t, http.StatusInternalServerError, respErr.StatusCode)
}

func TestOrchestrator_AnthropicNonPassThrough_PreCommitApiErrorRetriesSameChannel(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		if attempt == 1 {
			writeSSEFrame(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_npt_1","type":"message","role":"assistant","model":"minimax-m4","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}`)
			writeSSEFrame(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
			writeSSEFrame(w, flusher, "error", `{"type":"error","error":{"type":"api_error","message":"unknown error, 100 (1000)"}}`)
			return
		}
		writeValidAnthropicStream(w, flusher, "msg_npt_2", "transformed recovery")
	}))
	defer srv.Close()

	fixture := newAnthropicStreamRetryFixture(t, &biz.RetryPolicy{
		Enabled:                 true,
		MaxSingleChannelRetries: 1,
		MaxChannelRetries:       0,
	}, anthropicTestChannelSpec{
		name:    "ch-non-pt",
		baseURL: srv.URL,
		settings: &objects.ChannelSettings{
			PassThroughBody: lo.ToPtr(false),
		},
	})

	res, err := fixture.orchestrator.Process(fixture.ctx, buildTestAnthropicStreamRequest())
	require.NoError(t, err)
	events, err := streams.All(res.ChatCompletionStream)
	require.NoError(t, err)
	require.NoError(t, res.ChatCompletionStream.Close())

	require.EqualValues(t, 2, attempts.Load())
	var combined string
	for _, ev := range events {
		combined += string(ev.Data)
	}
	require.NotContains(t, combined, "msg_npt_1")
	require.Contains(t, combined, "transformed recovery")
}

func TestOrchestrator_ChannelStreamFirstEventTimeout_SettingsAndRetryGuards(t *testing.T) {
	// Verify JSON round-trip and zero-value omission on objects.ChannelSettings.
	encodedZero, err := json.Marshal(objects.ChannelSettings{})
	require.NoError(t, err)
	require.NotContains(t, string(encodedZero), "streamFirstEventTimeoutSeconds")

	encodedSet, err := json.Marshal(objects.ChannelSettings{StreamFirstEventTimeoutSeconds: 45})
	require.NoError(t, err)
	require.Contains(t, string(encodedSet), `"streamFirstEventTimeoutSeconds":45`)

	var decoded objects.ChannelSettings
	require.NoError(t, json.Unmarshal(encodedSet, &decoded))
	require.Equal(t, 45, decoded.StreamFirstEventTimeoutSeconds)

	// Verify PersistentOutboundTransformer.ChannelFirstEventTimeout() override vs inherit.
	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{
				Channel: &biz.Channel{
					Channel: &ent.Channel{
						ID:       87,
						Settings: &objects.ChannelSettings{StreamFirstEventTimeoutSeconds: 45},
					},
				},
			},
		},
	}
	require.Equal(t, 45*time.Second, outbound.ChannelFirstEventTimeout())

	outbound.state.CurrentCandidate.Channel.Settings.StreamFirstEventTimeoutSeconds = 0
	require.Equal(t, time.Duration(0), outbound.ChannelFirstEventTimeout())

	// Verify ErrStreamFirstEventTimeout retryability & guards.
	require.True(t, isRetryableError(pipeline.ErrStreamFirstEventTimeout))
	require.True(t, outbound.CanRetry(pipeline.ErrStreamFirstEventTimeout))

	// Must still respect ExecutedAccountingError fence.
	execErr := &biz.ExecutedAccountingError{Cause: errors.New("db write failed")}
	require.False(t, isRetryableError(errors.Join(pipeline.ErrStreamFirstEventTimeout, execErr)))
	require.False(t, outbound.CanRetry(errors.Join(pipeline.ErrStreamFirstEventTimeout, execErr)))

	// Must still respect DisableRetries.
	outbound.state.CurrentCandidate.Channel.Settings.DisableRetries = true
	require.False(t, outbound.CanRetry(pipeline.ErrStreamFirstEventTimeout))

	// Verify ExtractErrorCode propagates canonical status codes from *llm.ResponseError
	// into performance/failure-policy reporting while keeping 500 fallback for status 0.
	require.Equal(t, 529, ExtractErrorCode(&llm.ResponseError{StatusCode: 529}))
	require.Equal(t, http.StatusTooManyRequests, ExtractErrorCode(&llm.ResponseError{StatusCode: http.StatusTooManyRequests}))
	require.Equal(t, http.StatusBadRequest, ExtractErrorCode(&llm.ResponseError{StatusCode: http.StatusBadRequest}))
	require.Equal(t, http.StatusInternalServerError, ExtractErrorCode(&llm.ResponseError{StatusCode: 0}))
}

func TestOrchestrator_AnthropicDirectPassThrough_PerChannelFirstEventTimeoutCancelsStallAndRetries(t *testing.T) {
	var attempts atomic.Int32
	attempt1Canceled := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		if attempt == 1 {
			writeSSEFrame(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_stall_ch","type":"message","role":"assistant","model":"minimax-m4","content":[]}}`)
			writeSSEFrame(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
			<-r.Context().Done()
			close(attempt1Canceled)
			return
		}

		writeValidAnthropicStream(w, flusher, "msg_recovered_ch", "after stall")
	}))
	defer srv.Close()

	fixture := newAnthropicStreamRetryFixture(t, &biz.RetryPolicy{
		Enabled:                        true,
		MaxSingleChannelRetries:        1,
		MaxChannelRetries:              0,
		StreamFirstEventTimeoutSeconds: 60, // global is long; per-channel 1s must override
	}, anthropicTestChannelSpec{
		name:    "fast-ttft-ch",
		baseURL: srv.URL,
		settings: &objects.ChannelSettings{
			PassThroughBody:                lo.ToPtr(true),
			StreamFirstEventTimeoutSeconds: 1,
		},
	})

	res, err := fixture.orchestrator.Process(fixture.ctx, buildTestAnthropicStreamRequest())
	require.NoError(t, err)
	require.NotNil(t, res.ChatCompletionStream)

	select {
	case <-attempt1Canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("stalled attempt 1 was not canceled by per-channel StreamFirstEventTimeoutSeconds")
	}

	events, err := streams.All(res.ChatCompletionStream)
	require.NoError(t, err)
	require.NoError(t, res.ChatCompletionStream.Close())

	require.EqualValues(t, 2, attempts.Load())
	var combined string
	for _, ev := range events {
		combined += string(ev.Data)
	}
	require.NotContains(t, combined, "msg_stall_ch")
	require.Contains(t, combined, "after stall")
}
