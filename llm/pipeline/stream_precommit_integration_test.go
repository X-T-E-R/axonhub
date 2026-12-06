package pipeline_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
)

type directPassThroughTestOutbound struct {
	transformer.Outbound
	directPassThrough   bool
	channelFirstTimeout time.Duration
	canRetry            func(error) bool
	prepareCalls        atomic.Int32
}

func (o *directPassThroughTestOutbound) ShouldDirectPassThroughStream(context.Context, *httpclient.Request) bool {
	return o.directPassThrough
}

func (o *directPassThroughTestOutbound) WrapDirectPassThroughOutboundStream(
	_ context.Context,
	_ *httpclient.Request,
	stream streams.Stream[*httpclient.StreamEvent],
) (streams.Stream[*httpclient.StreamEvent], error) {
	return stream, nil
}

func (o *directPassThroughTestOutbound) ChannelFirstEventTimeout() time.Duration {
	return o.channelFirstTimeout
}

func (o *directPassThroughTestOutbound) CanRetry(err error) bool {
	if o.canRetry != nil {
		return o.canRetry(err)
	}
	return errors.Is(err, pipeline.ErrStreamFirstEventTimeout)
}

func (o *directPassThroughTestOutbound) PrepareForRetry(context.Context) error {
	o.prepareCalls.Add(1)
	return nil
}

type directPassThroughTestInbound struct {
	transformer.Inbound
}

func (i *directPassThroughTestInbound) WrapDirectPassThroughInboundStream(
	_ context.Context,
	stream streams.Stream[*httpclient.StreamEvent],
) (streams.Stream[*httpclient.StreamEvent], error) {
	return stream, nil
}

type capturingErrorMiddleware struct {
	*pipeline.DummyMiddleware
	errs []error
}

func (m *capturingErrorMiddleware) OnOutboundRawError(_ context.Context, err error) {
	m.errs = append(m.errs, err)
}

func writeAnthropicSSE(w http.ResponseWriter, flusher http.Flusher, eventType, data string) {
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, data)
	flusher.Flush()
}

func TestPipeline_PreCommitStallAfterEmptyThinking_TimeoutAndSameChannelRetry(t *testing.T) {
	for _, directPassThrough := range []bool{true, false} {
		name := "non-passthrough"
		if directPassThrough {
			name = "direct-passthrough"
		}
		t.Run(name, func(t *testing.T) {
			var attempts atomic.Int32
			attempt1Canceled := make(chan struct{})

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := attempts.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				flusher, ok := w.(http.Flusher)
				require.True(t, ok)

				if attempt == 1 {
					writeAnthropicSSE(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_stall","type":"message","role":"assistant","model":"test-model","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}`)
					writeAnthropicSSE(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
					<-r.Context().Done()
					close(attempt1Canceled)
					return
				}

				writeAnthropicSSE(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_ok","type":"message","role":"assistant","model":"test-model","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}`)
				writeAnthropicSSE(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
				writeAnthropicSSE(w, flusher, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"reasoning"}}`)
				writeAnthropicSSE(w, flusher, "content_block_stop", `{"type":"content_block_stop","index":0}`)
				writeAnthropicSSE(w, flusher, "content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)
				writeAnthropicSSE(w, flusher, "content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"recovered"}}`)
				writeAnthropicSSE(w, flusher, "content_block_stop", `{"type":"content_block_stop","index":1}`)
				writeAnthropicSSE(w, flusher, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`)
				writeAnthropicSSE(w, flusher, "message_stop", `{"type":"message_stop"}`)
			}))
			defer srv.Close()

			baseOutbound, err := anthropic.NewOutboundTransformer(srv.URL, "test-key")
			require.NoError(t, err)
			outbound := &directPassThroughTestOutbound{
				Outbound:            baseOutbound,
				directPassThrough:   directPassThrough,
				channelFirstTimeout: 40 * time.Millisecond,
			}
			inbound := &directPassThroughTestInbound{Inbound: anthropic.NewInboundTransformer()}

			errMW := &capturingErrorMiddleware{DummyMiddleware: &pipeline.DummyMiddleware{}}
			p := pipeline.NewFactory(httpclient.NewHttpClient()).Pipeline(
				inbound,
				outbound,
				pipeline.WithRetry(0, 1, 0),
				pipeline.WithResponseTimeouts(5*time.Second, 0),
				pipeline.WithMiddlewares(errMW),
			)

			req := &httpclient.Request{
				Method: http.MethodPost,
				URL:    "/v1/messages",
				Headers: http.Header{
					"Content-Type": {"application/json"},
				},
				Body: []byte(`{"model":"test-model","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			}

			res, err := p.Process(context.Background(), req)
			require.NoError(t, err)
			require.NotNil(t, res)
			require.True(t, res.Stream)

			select {
			case <-attempt1Canceled:
			case <-time.After(2 * time.Second):
				t.Fatal("attempt 1 was not canceled by per-channel first-event timeout")
			}

			events, err := streams.All(res.EventStream)
			require.NoError(t, err)
			require.NoError(t, res.EventStream.Close())

			require.EqualValues(t, 2, attempts.Load())
			require.EqualValues(t, 1, outbound.prepareCalls.Load())
			require.Len(t, errMW.errs, 1)
			require.ErrorIs(t, errMW.errs[0], pipeline.ErrStreamFirstEventTimeout)

			var combined string
			for _, ev := range events {
				combined += string(ev.Data)
			}
			require.NotContains(t, combined, "msg_stall")
			require.Contains(t, combined, "recovered")
		})
	}
}

func TestPipeline_DirectPassThrough_PostCommitErrorForwardsOnceAndReportsCanonicalStatus(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		require.True(t, ok)

		writeAnthropicSSE(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_committed","type":"message","role":"assistant","model":"test-model","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}`)
		writeAnthropicSSE(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
		writeAnthropicSSE(w, flusher, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"already committed"}}`)
		writeAnthropicSSE(w, flusher, "error", `{"type":"error","error":{"type":"api_error","message":"late mid-stream failure"}}`)
	}))
	defer srv.Close()

	baseOutbound, err := anthropic.NewOutboundTransformer(srv.URL, "test-key")
	require.NoError(t, err)
	outbound := &directPassThroughTestOutbound{
		Outbound:          baseOutbound,
		directPassThrough: true,
		canRetry:          func(error) bool { return true },
	}
	inbound := &directPassThroughTestInbound{Inbound: anthropic.NewInboundTransformer()}

	errMW := &capturingErrorMiddleware{DummyMiddleware: &pipeline.DummyMiddleware{}}
	p := pipeline.NewFactory(httpclient.NewHttpClient()).Pipeline(
		inbound,
		outbound,
		pipeline.WithRetry(1, 2, 0),
		pipeline.WithMiddlewares(errMW),
	)

	req := &httpclient.Request{
		Method:  http.MethodPost,
		URL:     "/v1/messages",
		Headers: http.Header{"Content-Type": {"application/json"}},
		Body:    []byte(`{"model":"test-model","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	}

	res, err := p.Process(context.Background(), req)
	require.NoError(t, err)
	require.NotNil(t, res)

	events, err := streams.All(res.EventStream)
	require.NoError(t, err)
	require.NoError(t, res.EventStream.Close())

	require.EqualValues(t, 1, attempts.Load(), "post-commit error must never retry")
	require.Zero(t, outbound.prepareCalls.Load())

	errorFrames := 0
	for _, ev := range events {
		if ev.Type == "error" {
			errorFrames++
			require.JSONEq(t, `{"type":"error","error":{"type":"api_error","message":"late mid-stream failure"}}`, string(ev.Data))
		}
	}
	require.Equal(t, 1, errorFrames, "raw event: error frame must be forwarded downstream verbatim once")

	require.Len(t, errMW.errs, 1)
	var respErr *llm.ResponseError
	require.ErrorAs(t, errMW.errs[0], &respErr)
	require.Equal(t, http.StatusInternalServerError, respErr.StatusCode)
	require.Equal(t, "api_error", respErr.Detail.Type)
	require.Equal(t, "late mid-stream failure", respErr.Detail.Message)
}

func TestPipeline_ChannelFirstEventTimeout_FallbackToGlobal(t *testing.T) {
	var attempts atomic.Int32
	attempt1Canceled := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		if attempt == 1 {
			writeAnthropicSSE(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_global_stall","type":"message","role":"assistant","model":"test-model","content":[]}}`)
			<-r.Context().Done()
			close(attempt1Canceled)
			return
		}
		writeAnthropicSSE(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_ok","type":"message","role":"assistant","model":"test-model","content":[]}}`)
		writeAnthropicSSE(w, flusher, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"ok"}}`)
		writeAnthropicSSE(w, flusher, "message_stop", `{"type":"message_stop"}`)
	}))
	defer srv.Close()

	baseOutbound, err := anthropic.NewOutboundTransformer(srv.URL, "test-key")
	require.NoError(t, err)
	outbound := &directPassThroughTestOutbound{
		Outbound:            baseOutbound,
		directPassThrough:   true,
		channelFirstTimeout: 0,
	}
	inbound := &directPassThroughTestInbound{Inbound: anthropic.NewInboundTransformer()}

	p := pipeline.NewFactory(httpclient.NewHttpClient()).Pipeline(
		inbound,
		outbound,
		pipeline.WithRetry(0, 1, 0),
		pipeline.WithResponseTimeouts(40*time.Millisecond, 0),
	)

	req := &httpclient.Request{
		Method:  http.MethodPost,
		URL:     "/v1/messages",
		Headers: http.Header{"Content-Type": {"application/json"}},
		Body:    []byte(`{"model":"test-model","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	}

	res, err := p.Process(context.Background(), req)
	require.NoError(t, err)
	select {
	case <-attempt1Canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("attempt 1 was not canceled by global first-event timeout fallback")
	}
	events, err := streams.All(res.EventStream)
	require.NoError(t, err)
	require.NoError(t, res.EventStream.Close())
	require.EqualValues(t, 2, attempts.Load())
	require.NotEmpty(t, events)
}

type orderRecordingRawStream struct {
	streams.Stream[*httpclient.StreamEvent]
	record func(string)
	once   sync.Once
}

func (s *orderRecordingRawStream) Close() error {
	s.once.Do(func() {
		s.record("close")
	})
	return s.Stream.Close()
}

type orderRecordingMiddleware struct {
	*pipeline.DummyMiddleware
	mu    sync.Mutex
	order []string
}

func (m *orderRecordingMiddleware) record(step string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.order = append(m.order, step)
}

func (m *orderRecordingMiddleware) OnOutboundRawStream(_ context.Context, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*httpclient.StreamEvent], error) {
	return &orderRecordingRawStream{Stream: stream, record: m.record}, nil
}

func (m *orderRecordingMiddleware) OnOutboundRawError(_ context.Context, _ error) {
	m.record("on_error")
}

func TestPipeline_PreCommitErrorNotifiesMiddlewareBeforeClosingStream(t *testing.T) {
	for _, directPassThrough := range []bool{false, true} {
		name := "non-passthrough"
		if directPassThrough {
			name = "direct-passthrough"
		}
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				writeAnthropicSSE(w, flusher, "message_start", `{"type":"message_start","message":{"id":"msg_err","type":"message","role":"assistant","model":"test-model","content":[]}}`)
				writeAnthropicSSE(w, flusher, "error", `{"type":"error","error":{"type":"api_error","message":"upstream overloaded"}}`)
			}))
			defer srv.Close()

			baseOutbound, err := anthropic.NewOutboundTransformer(srv.URL, "test-key")
			require.NoError(t, err)
			outbound := &directPassThroughTestOutbound{
				Outbound:          baseOutbound,
				directPassThrough: directPassThrough,
			}
			inbound := &directPassThroughTestInbound{Inbound: anthropic.NewInboundTransformer()}
			orderMW := &orderRecordingMiddleware{DummyMiddleware: &pipeline.DummyMiddleware{}}

			p := pipeline.NewFactory(httpclient.NewHttpClient()).Pipeline(
				inbound,
				outbound,
				pipeline.WithResponseTimeouts(5*time.Second, 0),
				pipeline.WithMiddlewares(orderMW),
			)

			_, err = p.Process(context.Background(), &httpclient.Request{
				Method:  http.MethodPost,
				URL:     "/v1/messages",
				Headers: http.Header{"Content-Type": {"application/json"}},
				Body:    []byte(`{"model":"test-model","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			})
			require.Error(t, err)

			orderMW.mu.Lock()
			gotOrder := append([]string(nil), orderMW.order...)
			orderMW.mu.Unlock()
			require.Equal(t, []string{"on_error", "close"}, gotOrder)
		})
	}
}
