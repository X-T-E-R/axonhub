package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/metrics"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcontext"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

// OutboundPersistentStream wraps a stream and tracks all responses for final saving to database.
// It implements the streams.Stream interface and handles persistence in the Close method.
//
//nolint:containedctx // Checked.
type OutboundPersistentStream struct {
	ctx context.Context

	RequestService  *biz.RequestService
	UsageLogService *biz.UsageLogService

	stream      streams.Stream[*httpclient.StreamEvent]
	request     *ent.Request
	requestExec *ent.RequestExecution

	transformer     transformer.Outbound
	perf            *biz.PerformanceRecord
	responseChunks  []*httpclient.StreamEvent
	observation     *biz.ObservationStreamBuffer
	metadataOnly    bool
	streamMeta      llm.ResponseMeta
	usageMeta       streamObservationMeta
	currentEvent    *httpclient.StreamEvent
	usageCaptured   bool
	channel         *biz.Channel
	closed          bool
	state           *PersistenceState
	streamCompleted bool
	providerStatus  streamTerminalStatus
	failureInfoOnce sync.Once
	failureInfo     *biz.ExecutionErrorInfo
}

var _ streams.Stream[*httpclient.StreamEvent] = (*OutboundPersistentStream)(nil)

func NewOutboundPersistentStream(
	ctx context.Context,
	stream streams.Stream[*httpclient.StreamEvent],
	request *ent.Request,
	requestExec *ent.RequestExecution,
	requestService *biz.RequestService,
	usageLogService *biz.UsageLogService,
	outboundTransformer transformer.Outbound,
	perf *biz.PerformanceRecord,
	state *PersistenceState,
) *OutboundPersistentStream {
	var channel *biz.Channel
	if state != nil && state.CurrentCandidate != nil {
		channel = state.CurrentCandidate.Channel
	}
	obs := requestService.NewObservationStreamBuffer(ctx, channel, true)
	metadataOnly := false
	if obs == nil && requestService != nil && requestService.SystemService != nil && outboundTransformer != nil {
		switch outboundTransformer.APIFormat() {
		case llm.APIFormatAnthropicMessage, llm.APIFormatOpenAIChatCompletion, llm.APIFormatOpenAICompletion, llm.APIFormatOpenAIResponse:
			policyCtx := authz.WithSystemBypass(context.WithoutCancel(ctx), "outbound-stream-storage-policy")
			if policy, err := requestService.SystemService.StoragePolicy(policyCtx); err == nil && policy != nil {
				storeBody := policy.StoreResponseBody
				storeChunks := policy.StoreChunks
				if channel != nil && channel.Channel != nil && channel.Settings != nil {
					if channel.Settings.StoreExecutionResponseBody != nil {
						storeBody = *channel.Settings.StoreExecutionResponseBody
					}
					if channel.Settings.StoreExecutionStreamChunks != nil {
						storeChunks = *channel.Settings.StoreExecutionStreamChunks
					}
				}
				if !storeBody && !storeChunks {
					metadataOnly = true
				}
			}
		}
	}
	s := &OutboundPersistentStream{
		ctx:             ctx,
		stream:          stream,
		request:         request,
		requestExec:     requestExec,
		RequestService:  requestService,
		UsageLogService: usageLogService,
		transformer:     outboundTransformer,
		perf:            perf,
		closed:          false,
		state:           state,
		channel:         channel,
		observation:     obs,
		metadataOnly:    metadataOnly,
	}
	state.registerFailedStreamEvidence(s)

	return s
}

func captureProviderStreamResponse(outbound *PersistentOutboundTransformer) pipeline.Middleware {
	return pipeline.OnRawStream("capture-provider-stream-response", func(_ context.Context, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*httpclient.StreamEvent], error) {
		if outbound != nil && outbound.state != nil {
			if responseStream, ok := stream.(httpclient.ResponseStream); ok {
				outbound.state.ProviderStreamResponse = responseStream.ResponseMetadata()
			}
		}
		return stream, nil
	})
}

func (ts *OutboundPersistentStream) Next() bool {
	if !ts.stream.Next() {
		if ts.stream.Err() == nil {
			ts.captureUsageBeforeTerminal()
		}
		return false
	}
	event := ts.stream.Current()
	ts.currentEvent = event
	if event != nil {
		// For raw binary audio chunks (TTS stream_format=audio), persist only a size
		// summary to avoid buffering the full audio payload in memory.
		ts.usageMeta.observe(event)
		if ts.observation != nil {
			if event.Type == "speech.audio.done" || event.Type == httpclient.BinaryStreamDoneEventType {
				ts.streamMeta.ID = llm.SpeechStreamResponseID
			}
			ts.responseChunks = ts.observation.Append(httpclient.SummarizeBinaryChunk(event))
			if ClassifyStreamSemanticTerminal(event) == StreamSemanticSucceeded {
				ts.streamMeta.Completed = true
			}
		} else if ts.metadataOnly {
			if event.Type == "speech.audio.done" || event.Type == httpclient.BinaryStreamDoneEventType {
				ts.streamMeta.ID = llm.SpeechStreamResponseID
			} else if ts.streamMeta.ID == "" {
				ts.streamMeta.ID = extractStreamResponseID(event)
			}
			if ClassifyStreamSemanticTerminal(event) == StreamSemanticSucceeded {
				ts.streamMeta.Completed = true
			}
		} else {
			ts.responseChunks = append(ts.responseChunks, httpclient.SummarizeBinaryChunk(event))
		}
		// Check if this is a terminal event, which indicates the stream completed successfully.
		// For Chat Completions API this is the raw [DONE] event; for Responses API this is
		// response.completed; for Anthropic Messages API this is message_stop.
		if terminalStreamStatusForFormat(event, ts.transformer.APIFormat()) == streamTerminalCompleted {
			ts.streamCompleted = true
			ts.state.markStreamCompleted()
		} else if status := terminalStreamStatusForFormat(event, ts.transformer.APIFormat()); status != streamTerminalNone {
			ts.providerStatus = status
			ts.state.recordProviderTerminalStatus(status)
		}
	}

	// Capture the final usage projection on the provider's terminal, not an
	// individual choice's finish reason: usage can arrive in a later frame.
	if event != nil {
		kind := event.Type
		if kind == "" {
			kind = gjson.GetBytes(event.Data, "type").String()
		}
		// Anthropic seals its final usage with stop_reason; its inbound transformer
		// can emit message_stop from that frame before reading the raw message_stop.
		anthropicFinish := kind == "message_delta" && gjson.GetBytes(event.Data, "delta.stop_reason").Type == gjson.String
		if anthropicFinish || bytes.Equal(bytes.TrimSpace(event.Data), llm.DoneStreamEvent.Data) || kind == "response.completed" || kind == "message_stop" || kind == "speech.audio.done" || kind == httpclient.BinaryStreamDoneEventType {
			ts.captureUsageBeforeTerminal()
		}
	}
	return true
}

func (ts *OutboundPersistentStream) Current() *httpclient.StreamEvent { return ts.currentEvent }

func (ts *OutboundPersistentStream) Err() error { return ts.stream.Err() }

func (ts *OutboundPersistentStream) captureUsageBeforeTerminal() {
	if !biz.ForwardingAccountingEnabled(ts.ctx) {
		return
	}
	defer ts.state.providerUsageFinal.Store(true)
	if ts.usageCaptured || ts.requestExec == nil {
		return
	}
	meta := ts.streamMeta
	// These tiny projections contain the final provider usage even before its
	// transformer has consumed the held terminal. Never retain content here.
	if ts.usageMeta.chatUsage != nil && (ts.transformer.APIFormat() == llm.APIFormatOpenAIChatCompletion || ts.transformer.APIFormat() == llm.APIFormatOpenAICompletion) {
		// The chat aggregator requires a choice (even for usage-only frames).
		// Reuse its typed usage conversion without inventing response content.
		meta.Usage = ts.usageMeta.chatUsage.ToLLMUsage()
	} else if chunks := ts.usageMeta.chunks(); len(chunks) > 0 {
		if _, projected, err := ts.transformer.AggregateStreamChunks(ts.ctx, ts.state.RawProviderRequest, chunks); err == nil && projected.Usage != nil {
			meta.Usage = projected.Usage
		}
	}
	if meta.Usage == nil {
		return
	}
	ts.usageCaptured = true
	ctx, cancel := xcontext.DetachWithTimeout(ts.ctx, 10*time.Second)
	defer cancel()
	if _, err := ts.UsageLogService.CreateUsageLogFromRequest(ctx, ts.request, ts.requestExec, meta.Usage); err != nil {
		log.Warn(ctx, "Failed to submit forwarding usage", log.Cause(err))
	}
}

func (ts *OutboundPersistentStream) Close() error {
	if ts.closed {
		return nil
	}

	ts.closed = true
	defer ts.state.clearFailedStreamEvidence(ts)
	defer ts.observation.Close()
	defer func() { ts.responseChunks = nil }()
	// Close is the final lifecycle boundary for a provider stream. The context
	// callback is once-guarded by contexts, while this defer covers every return
	// below, including persistence and aggregation failures.
	defer func() {
		streamErr := ts.stream.Err()
		status := 0
		if ts.state != nil && ts.state.ProviderStreamResponse != nil {
			status = ts.state.ProviderStreamResponse.StatusCode
		}
		completed := ts.streamCompleted || (ts.state != nil && ts.state.isStreamCompletionConfirmed())
		providerCanceled := ts.providerStatus == streamTerminalCanceled
		requestCanceled := errors.Is(ts.ctx.Err(), context.Canceled) || errors.Is(ts.ctx.Err(), context.DeadlineExceeded)
		streamCanceled := errors.Is(streamErr, context.Canceled) || errors.Is(streamErr, context.DeadlineExceeded)
		canceled := !completed && (providerCanceled || requestCanceled || streamCanceled)
		failed := !completed && !canceled
		var httpErr *httpclient.Error
		if streamErr != nil && !canceled && !errors.As(streamErr, &httpErr) {
			// Once headers are established, a raw stream read failure is still a
			// transport failure rather than an upstream status response.
			status = 0
		}
		contexts.FinishChannelCredentialAttempt(ts.ctx, status, failed, canceled)
	}()

	ctx := ts.observation.Context(ts.ctx)
	ts.state.recordStreamLifecycle(ctx, "execution_persist_start")
	defer ts.state.recordStreamLifecycle(ctx, "execution_persist_end")

	streamCompleted := ts.streamCompleted || ts.state.isStreamCompletionConfirmed()
	log.Debug(ctx, "Closing persistent stream", log.Int("chunk_count", len(ts.responseChunks)), log.Bool("received_done", streamCompleted))

	streamErr := ts.stream.Err()
	ctxErr := ctx.Err()
	// Release transport and channel admission before doing any aggregation or
	// observation submission. The error snapshot above precedes our own close.
	closeErr := ts.stream.Close()

	if deferredErr, _, executionFailurePersisted := ts.state.deferredStreamFailure(); deferredErr != nil {
		if executionFailurePersisted {
			ts.persistTerminalStreamFailureChunks(ctx)
		} else {
			ts.persistTerminalStreamFailure(ctx, deferredErr)
		}

		return closeErr
	}

	if ts.providerStatus != streamTerminalNone {
		ts.persistProviderTerminalStatus(ctx, ts.providerStatus)
		return closeErr
	}

	// If we received the [DONE] event, treat the stream as successfully completed
	// even if there's a context cancellation error. This handles the case where
	// the client disconnects immediately after receiving the last chunk.
	if streamCompleted {
		ts.logFinalizationDecision(ctx, "terminal_event_completed", streamErr, ctxErr, true, nil)
		// Stream completed successfully - perform final persistence
		log.Debug(ctx, "Stream completed successfully (received [DONE]), performing final persistence")
		ts.persistResponseChunks(ctx)
		if acctErr := biz.LastForwardingAccountingError(ts.ctx); acctErr != nil && closeErr == nil {
			return acctErr
		}

		return closeErr
	}

	// If there's an explicit stream error (not just context cancellation), treat as failure
	// regardless of what chunks we have. Stream errors indicate the upstream response
	// was incomplete or corrupted.
	if streamErr != nil && !errors.Is(streamErr, context.Canceled) && !errors.Is(streamErr, context.DeadlineExceeded) {
		ts.logFinalizationDecision(ctx, "explicit_stream_error", streamErr, ctxErr, false, nil)
		ts.persistTerminalStreamFailure(ctx, streamErr)

		return closeErr
	}

	var responseBody []byte
	var meta llm.ResponseMeta
	var aggErr error
	aggregatedCompleted := false
	if (ts.metadataOnly || (ts.observation != nil && (!ts.observation.BodyEnabled || ts.observation.Unavailable))) && ts.streamMeta.Completed {
		streamCompleted = true
		ts.state.markStreamCompleted()
	}

	if len(ts.responseChunks) > 0 {
		responseBody, meta, aggErr = ts.transformer.AggregateStreamChunks(context.WithoutCancel(ctx), ts.state.RawProviderRequest, ts.responseChunks)
		aggregatedCompleted = aggErr == nil && isCompletedAggregated(responseBody, meta)
		ts.logFinalizationDecision(ctx, "aggregated_outbound_chunks", streamErr, ctxErr, aggregatedCompleted, aggErr)
		if aggregatedCompleted {
			log.Debug(ctx, "Stream has valid complete response without terminal event, treating as completed")
			ts.streamCompleted = true
			streamCompleted = true
			ts.state.markStreamCompleted()
		} else {
			ts.cacheTerminalStreamErrorInfo(responseBody, aggErr)
		}
	} else {
		ts.logFinalizationDecision(ctx, "no_outbound_chunks_to_aggregate", streamErr, ctxErr, false, nil)
	}

	// ended without a terminal event / complete aggregated response.
	if (ctxErr != nil || streamErr != nil) && !streamCompleted {
		ts.logFinalizationDecision(ctx, "incomplete_stream_with_error", streamErr, ctxErr, aggregatedCompleted, aggErr)

		errToReport := streamErr
		if errToReport == nil {
			errToReport = ctxErr
		}
		if errToReport == nil {
			errToReport = errors.New("stream ended without terminal event or completed response")
		}

		ts.persistTerminalStreamFailure(ctx, errToReport)

		return closeErr
	}

	if !streamCompleted {
		ts.logFinalizationDecision(ctx, "incomplete_stream_without_terminal_event", streamErr, ctxErr, aggregatedCompleted, aggErr)
		errToReport := errors.New("stream ended without terminal event or completed response")
		ts.persistTerminalStreamFailure(ctx, errToReport)

		return closeErr
	}

	// Stream completed successfully - perform final persistence
	log.Debug(ctx, "Stream completed successfully, performing final persistence")
	decision := "completed_after_aggregation"
	if len(responseBody) == 0 {
		decision = "completed_via_chunk_persistence"
	}
	ts.logFinalizationDecision(ctx, decision, streamErr, ctxErr, aggregatedCompleted, aggErr)

	if len(responseBody) > 0 {
		ts.persistAggregatedResponse(context.WithoutCancel(ctx), responseBody, meta)
	} else {
		ts.persistResponseChunks(ctx)
	}
	if acctErr := biz.LastForwardingAccountingError(ts.ctx); acctErr != nil && closeErr == nil {
		return acctErr
	}

	return closeErr
}

func (ts *OutboundPersistentStream) persistTerminalStreamFailure(ctx context.Context, streamErr error) {
	if ts.requestExec == nil {
		return
	}

	requestContextCause := context.Cause(ctx)
	streamErr = terminalErrorCause(streamErr, requestContextCause)
	errorInfo := ts.terminalStreamErrorInfo(ctx)
	ts.state.recordAttemptErrorInfo(errorInfo)

	// Give the terminal status its own persistence budget and store it first. A
	// blocked external chunk write must not leave the execution processing.
	statusCtx, cancelStatus := xcontext.DetachWithTimeout(ctx, 10*time.Second)
	if err := ts.RequestService.UpdateRequestExecutionStatusFromErrorDetailsWithMetrics(
		statusCtx,
		ts.requestExec.ID,
		streamErr,
		requestContextCause,
		streamFailureMessage(streamErr.Error(), ts.state.ProviderStreamResponse),
		errorInfo,
		failureLatencyMetrics(ts.perf),
	); err != nil {
		log.Warn(statusCtx, "Failed to update request execution status from error", log.Cause(err))
	}
	cancelStatus()

	ts.persistTerminalStreamFailureChunks(ctx)
}

func streamFailureMessage(message string, response *httpclient.Response) string {
	if response == nil {
		return message
	}
	if contentType := response.Headers.Get("Content-Type"); contentType != "" {
		return fmt.Sprintf("%s (upstream content-type %q)", message, contentType)
	}
	return message
}

func (ts *OutboundPersistentStream) terminalStreamErrorInfo(ctx context.Context) *biz.ExecutionErrorInfo {
	ts.failureInfoOnce.Do(func() {
		var body []byte
		var aggregateErr error
		bodyAvailable := ts.observation == nil && ts.RequestService.ShouldStoreExecutionResponseBody(ctx, ts.channel)
		if ts.observation != nil {
			bodyAvailable = ts.observation.BodyEnabled && !ts.observation.Unavailable
		}
		if bodyAvailable && len(ts.responseChunks) > 0 {
			body, _, aggregateErr = ts.transformer.AggregateStreamChunks(context.WithoutCancel(ctx), ts.state.RawProviderRequest, ts.responseChunks)
		}
		ts.failureInfo = ts.buildTerminalStreamErrorInfo(body, aggregateErr)
	})
	return ts.failureInfo
}

func (ts *OutboundPersistentStream) cacheTerminalStreamErrorInfo(body []byte, aggregateErr error) {
	ts.failureInfoOnce.Do(func() {
		ts.failureInfo = ts.buildTerminalStreamErrorInfo(body, aggregateErr)
	})
}

func (ts *OutboundPersistentStream) buildTerminalStreamErrorInfo(body []byte, aggregateErr error) *biz.ExecutionErrorInfo {
	info := &biz.ExecutionErrorInfo{}
	if ts.state != nil && ts.state.ProviderStreamResponse != nil {
		statusCode := ts.state.ProviderStreamResponse.StatusCode
		info.StatusCode = &statusCode
	}

	bodyAvailable := ts.observation == nil && ts.RequestService.ShouldStoreExecutionResponseBody(ts.ctx, ts.channel)
	if ts.observation != nil {
		bodyAvailable = ts.observation.BodyEnabled && !ts.observation.Unavailable
	}
	if bodyAvailable && aggregateErr == nil && len(body) > 0 {
		body, err := incompleteStreamEvidenceBody(body, ts.transformer.APIFormat(), ts.responseChunks)
		if err == nil {
			info.ResponseBody = body
		}
	}

	if info.StatusCode == nil && len(info.ResponseBody) == 0 {
		return nil
	}
	return info
}

type observedStreamTerminalFields struct {
	finishReasons   map[int]string
	responseStatus  *string
	stopReason      *string
	stopSequence    any
	stopSequenceSet bool
}

func observeStreamTerminalFields(chunks []*httpclient.StreamEvent) observedStreamTerminalFields {
	observed := observedStreamTerminalFields{finishReasons: make(map[int]string)}
	for _, chunk := range chunks {
		if chunk == nil || len(chunk.Data) == 0 {
			continue
		}
		gjson.GetBytes(chunk.Data, "choices").ForEach(func(_, choice gjson.Result) bool {
			finishReason := choice.Get("finish_reason")
			if finishReason.Type == gjson.String && finishReason.String() != "" {
				observed.finishReasons[int(choice.Get("index").Int())] = finishReason.String()
			}
			return true
		})
		if status := gjson.GetBytes(chunk.Data, "response.status"); status.Type == gjson.String && status.String() != "" {
			value := status.String()
			observed.responseStatus = &value
		}
		if reason := gjson.GetBytes(chunk.Data, "delta.stop_reason"); reason.Type == gjson.String && reason.String() != "" {
			value := reason.String()
			observed.stopReason = &value
		}
		if sequence := gjson.GetBytes(chunk.Data, "delta.stop_sequence"); sequence.Exists() {
			observed.stopSequence = sequence.Value()
			observed.stopSequenceSet = true
		}
	}
	return observed
}

func incompleteStreamEvidenceBody(body []byte, format llm.APIFormat, chunks []*httpclient.StreamEvent) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}

	observed := observeStreamTerminalFields(chunks)
	switch format {
	case llm.APIFormatOpenAIChatCompletion, llm.APIFormatOpenAICompletion:
		if choices, ok := value["choices"].([]any); ok {
			for position, choice := range choices {
				if item, ok := choice.(map[string]any); ok {
					index := position
					switch rawIndex := item["index"].(type) {
					case json.Number:
						if parsed, err := rawIndex.Int64(); err == nil {
							index = int(parsed)
						}
					case float64:
						index = int(rawIndex)
					}
					if reason, ok := observed.finishReasons[index]; ok {
						item["finish_reason"] = reason
					} else {
						item["finish_reason"] = nil
					}
				}
			}
		}
	case llm.APIFormatOpenAIResponse:
		if observed.responseStatus != nil {
			value["status"] = *observed.responseStatus
		} else if value["status"] == "completed" {
			delete(value, "status")
		}
	case llm.APIFormatAnthropicMessage:
		if observed.stopReason != nil {
			value["stop_reason"] = *observed.stopReason
		} else {
			value["stop_reason"] = nil
		}
		if observed.stopSequenceSet {
			value["stop_sequence"] = observed.stopSequence
		} else {
			value["stop_sequence"] = nil
		}
	}

	return json.Marshal(value)
}

func (ts *OutboundPersistentStream) persistProviderTerminalStatus(ctx context.Context, status streamTerminalStatus) {
	if ts.requestExec == nil {
		return
	}

	statusCtx, cancel := xcontext.DetachWithTimeout(ctx, 10*time.Second)
	defer cancel()
	message := "provider response failed"
	var err error
	switch status {
	case streamTerminalCanceled:
		message = "provider response canceled"
		err = ts.RequestService.UpdateRequestExecutionCanceled(statusCtx, ts.requestExec.ID, message)
	case streamTerminalIncomplete:
		message = "provider response incomplete"
		err = ts.RequestService.UpdateRequestExecutionFailedWithMetrics(statusCtx, ts.requestExec.ID, message, nil, failureLatencyMetrics(ts.perf))
	default:
		err = ts.RequestService.UpdateRequestExecutionFailedWithMetrics(statusCtx, ts.requestExec.ID, message, nil, failureLatencyMetrics(ts.perf))
	}
	if err != nil {
		log.Warn(statusCtx, "Failed to persist provider terminal execution status", log.Cause(err))
	}
	ts.persistTerminalStreamFailureChunks(ctx)
}

func (ts *OutboundPersistentStream) persistTerminalStreamFailureChunks(ctx context.Context) {
	if ts.requestExec == nil {
		return
	}

	channel := ts.channel

	chunksCtx, cancelChunks := xcontext.DetachWithTimeout(ctx, 10*time.Second)
	defer cancelChunks()

	// Preserve the captured chunks through the normal storage and filtering policy.
	// Do not aggregate them here: aggregation can produce response-body, completion,
	// usage, and latency side effects that are valid only for completed streams.
	if err := ts.RequestService.SaveRequestExecutionChunksForChannel(chunksCtx, ts.requestExec.ID, ts.responseChunks, channel); err != nil {
		log.Warn(chunksCtx, "Failed to save failed request execution chunks", log.Cause(err))
	}
}

func (ts *OutboundPersistentStream) logFinalizationDecision(ctx context.Context, decision string, streamErr error, ctxErr error, aggregatedCompleted bool, aggregatedErr error) {
	fields := []log.Field{
		log.String("decision", decision),
		log.Bool("terminal_event_seen", ts.streamCompleted),
		log.Int("chunk_count", len(ts.responseChunks)),
		log.String("api_format", string(ts.transformer.APIFormat())),
		log.Bool("aggregated_completed", aggregatedCompleted),
	}

	if streamErr != nil {
		fields = append(fields, log.String("stream_err", diagnosticErrorString(ctx, streamErr)))
	}
	if ctxErr != nil {
		fields = append(fields, log.String("ctx_err", diagnosticErrorString(ctx, ctxErr)))
	}
	if aggregatedErr != nil {
		fields = append(fields, log.String("aggregated_err", diagnosticErrorString(ctx, aggregatedErr)))
	}

	log.Debug(ctx, "Outbound stream finalization decision", fields...)
}

func (ts *OutboundPersistentStream) persistResponseChunks(ctx context.Context) {
	if ts.metadataOnly || (ts.observation != nil && (!ts.observation.BodyEnabled || ts.observation.Unavailable)) {
		if ts.usageMeta.chatUsage != nil && (ts.transformer.APIFormat() == llm.APIFormatOpenAIChatCompletion || ts.transformer.APIFormat() == llm.APIFormatOpenAICompletion) {
			ts.streamMeta.Usage = ts.usageMeta.chatUsage.ToLLMUsage()
			if ts.streamMeta.ID == "" && ts.usageMeta.chatID != "" {
				ts.streamMeta.ID = ts.usageMeta.chatID
			}
		} else if chunks := ts.usageMeta.chunks(); len(chunks) > 0 {
			if _, meta, err := ts.transformer.AggregateStreamChunks(ctx, ts.state.RawProviderRequest, chunks); err == nil {
				if meta.ID != "" {
					ts.streamMeta.ID = meta.ID
				}
				if meta.Usage != nil {
					ts.streamMeta.Usage = meta.Usage
				}
			}
		}
		ts.persistAggregatedResponse(context.WithoutCancel(ctx), nil, ts.streamMeta)
		return
	}
	defer func() {
		if cause := recover(); cause != nil {
			log.Warn(ctx, "Failed to persist outbound response chunks", diagnosticPanicField(ctx, "cause", cause))
			ts.persistAggregationIncomplete(ctx, fmt.Errorf("aggregation panic: %v", cause))
		}
	}()

	// Update request execution with aggregated chunks
	if ts.requestExec != nil {
		// Use context without cancellation to ensure persistence even if client canceled
		persistCtx, cancel := xcontext.DetachWithTimeout(ctx, 10*time.Second)
		defer cancel()

		responseBody, meta, err := ts.transformer.AggregateStreamChunks(persistCtx, ts.state.RawProviderRequest, ts.responseChunks)
		if err != nil {
			log.Warn(persistCtx, "Failed to aggregate chunks using transformer", diagnosticErrorField(persistCtx, "error", err))
			ts.persistAggregationIncomplete(persistCtx, err)
			return
		}

		ts.persistAggregatedResponse(persistCtx, responseBody, meta)
	}
}

func (ts *OutboundPersistentStream) persistAggregationIncomplete(ctx context.Context, aggregateErr error) {
	if ts.requestExec == nil {
		return
	}

	var latency *biz.LatencyMetrics
	if ts.perf != nil {
		firstTokenLatencyMs, requestLatencyMs, _ := ts.perf.Calculate()
		latency = &biz.LatencyMetrics{LatencyMs: &requestLatencyMs}
		if ts.perf.Stream && ts.perf.FirstTokenTime != nil {
			latency.FirstTokenLatencyMs = &firstTokenLatencyMs
		}
	}
	if err := ts.RequestService.UpdateRequestExecutionCompletedWithAggregationIncomplete(ctx, ts.requestExec.ID, latency); err != nil {
		log.Warn(ctx, "Failed to finalize execution after stream aggregation failure", log.Cause(err))
		ts.persistTerminalStreamFailureChunks(ctx)
		return
	}

	metrics.RecordStreamEvidenceAggregationIncomplete(ctx, string(ts.transformer.APIFormat()))
	log.Warn(ctx, "Stream completed but response aggregation evidence is incomplete",
		log.String("signal", "stream_evidence_aggregation_incomplete"),
		log.String("api_format", string(ts.transformer.APIFormat())),
		diagnosticErrorField(ctx, "error", aggregateErr))
	ts.persistTerminalStreamFailureChunks(ctx)
}

func (ts *OutboundPersistentStream) persistAggregatedResponse(ctx context.Context, responseBody []byte, meta llm.ResponseMeta) {
	if ts.requestExec == nil {
		return
	}

	if !ts.usageCaptured {
		if biz.ForwardingAccountingEnabled(ts.ctx) {
			ts.streamMeta.Usage = meta.Usage
			ts.captureUsageBeforeTerminal()
		} else if meta.Usage != nil {
			if _, err := ts.UsageLogService.CreateUsageLogFromRequest(ctx, ts.request, ts.requestExec, meta.Usage); err != nil {
				log.Warn(ctx, "Failed to create usage log from request", log.Cause(err))
			}
		}
	}
	// Build latency metrics from performance record
	var metrics *biz.LatencyMetrics

	if ts.perf != nil {
		firstTokenLatencyMs, requestLatencyMs, _ := ts.perf.Calculate()

		metrics = &biz.LatencyMetrics{
			LatencyMs: &requestLatencyMs,
		}
		if ts.perf.Stream && ts.perf.FirstTokenTime != nil {
			metrics.FirstTokenLatencyMs = &firstTokenLatencyMs
		}
	}

	channel := ts.channel

	err := ts.RequestService.UpdateRequestExecutionCompletedForChannel(
		ctx,
		ts.requestExec.ID,
		meta.ID,
		responseBody,
		metrics,
		channel,
	)
	if err != nil {
		log.Warn(
			ctx,
			"Failed to update request execution with chunks, trying basic completion",
			log.Cause(err),
		)
	}

	// Save all response chunks at once
	if err := ts.RequestService.SaveRequestExecutionChunksForChannel(ctx, ts.requestExec.ID, ts.responseChunks, channel); err != nil {
		log.Warn(ctx, "Failed to save request execution chunks", log.Cause(err))
	}
}

func isCompletedAggregated(responseBody []byte, meta llm.ResponseMeta) bool {
	return meta.Completed || ClassifyStreamSemanticTerminal(&httpclient.StreamEvent{Data: responseBody}) == StreamSemanticSucceeded
}

var errSkipCandidateByCircuitBreaker = errors.New("skip candidate by circuit breaker")

// PersistentOutboundTransformer wraps an outbound transformer with shared persistence state.
type PersistentOutboundTransformer struct {
	wrapped transformer.Outbound
	state   *PersistenceState

	attemptContext           context.Context
	credentialHTTPClient     *httpclient.HttpClient
	credentialEgressSelected bool
	credentialRetryPending   bool
}

func shouldForceStreamingForCandidate(candidate *ChannelModelsCandidate, req *llm.Request) bool {
	if candidate == nil || candidate.Channel == nil || req == nil {
		return false
	}

	if req.Stream != nil && *req.Stream {
		return false
	}

	if candidate.Channel.Policies.Stream != objects.CapabilityPolicyRequire {
		return false
	}

	return supportsAutoAggregateRequest(req)
}

func selectOutboundForCandidate(candidate *ChannelModelsCandidate) transformer.Outbound {
	if candidate == nil || candidate.Channel == nil {
		return nil
	}

	if candidate.APIFormat != "" && candidate.Channel.Outbounds != nil {
		if out, ok := candidate.Channel.Outbounds[candidate.APIFormat]; ok {
			return out
		}
	}

	return candidate.Channel.Outbound
}

// APIFormat returns the API format of the transformer.
func (p *PersistentOutboundTransformer) APIFormat() llm.APIFormat {
	return p.wrapped.APIFormat()
}

func (p *PersistentOutboundTransformer) TransformError(ctx context.Context, rawErr *httpclient.Error) *llm.ResponseError {
	return p.wrapped.TransformError(ctx, rawErr)
}

func (p *PersistentOutboundTransformer) TransformRequest(ctx context.Context, llmRequest *llm.Request) (*httpclient.Request, error) {
	// A context container is shared across the request's retries, but credential
	// selection and its transport belong to exactly one attempt.
	ctx = contexts.EnsureContainer(ctx)
	contexts.ResetChannelCredentialAttempt(ctx)
	p.attemptContext = ctx
	p.credentialHTTPClient = nil
	p.credentialEgressSelected = false
	p.credentialRetryPending = false

	// Candidates should already be selected by inbound transformer
	if len(p.state.ChannelModelsCandidates) == 0 {
		return nil, errors.New("no candidates available: candidates should be selected by inbound transformer")
	}

	// Select current candidate for this attempt
	if p.state.CurrentCandidateIndex >= len(p.state.ChannelModelsCandidates) {
		return nil, fmt.Errorf("%w: all candidates exhausted", biz.ErrInternal)
	}

	candidate := p.state.ChannelModelsCandidates[p.state.CurrentCandidateIndex]
	entry := candidate.Models[p.state.CurrentModelIndex]
	restoreBoundedReasoningRequest(p.state, llmRequest)
	if p.state.OriginalRequestStream != nil {
		origStream := *p.state.OriginalRequestStream
		llmRequest.Stream = &origStream
		if p.state.LlmRequest != nil {
			p.state.LlmRequest.Stream = llmRequest.Stream
		}
	}

	p.state.CurrentCandidate = candidate
	p.state.resetStreamTerminalState()

	p.wrapped = selectOutboundForCandidate(candidate)

	log.Debug(ctx, "using candidate",
		log.String("channel", candidate.Channel.Name),
		log.String("request_model", p.state.OriginalModel),
		log.String("actual_model", entry.ActualModel),
		log.String("api_format", candidate.APIFormat),
	)

	// Decide fast-path eligibility from canonical request + candidate config
	// BEFORE applying attempt-local TransformOptions or forced streaming flags.
	forceStream := shouldForceStreamingForCandidate(candidate, llmRequest)
	if forceStream {
		streamTrue := true
		llmRequest.Stream = &streamTrue
		if p.state != nil && p.state.LlmRequest != nil {
			p.state.LlmRequest.Stream = llmRequest.Stream
		}
	}
	llmRequest.Model = entry.ActualModel
	if p.state != nil && p.state.LlmRequest != nil {
		p.state.LlmRequest.Model = entry.ActualModel
	}

	var (
		httpRequest *httpclient.Request
		err         error
	)
	if !forceStream && p.canUsePassThroughRequestFastPath(ctx, candidate, llmRequest) {
		if builder, ok := p.wrapped.(passThroughRequestBuilder); ok {
			attemptReq := *llmRequest
			attemptReq.Model = entry.ActualModel
			httpRequest, err = builder.BuildPassThroughRequest(ctx, &attemptReq)
			if err != nil {
				restoreBoundedReasoningRequest(p.state, llmRequest)
				contexts.FinishChannelCredentialAttempt(ctx, 0, true, requestAttemptCanceled(ctx, err))
				return nil, err
			}
		}
	}
	if httpRequest == nil {
		fullReq, matErr := p.state.EnsureFullLlmRequest(ctx)
		if matErr != nil {
			restoreBoundedReasoningRequest(p.state, llmRequest)
			contexts.FinishChannelCredentialAttempt(ctx, 0, true, requestAttemptCanceled(ctx, matErr))
			return nil, matErr
		}
		if fullReq != nil {
			llmRequest = fullReq
		}
		// Clone an attempt-local request AFTER materialization so TransformOptions,
		// forced StreamOptions, and custom-tool filtering never mutate canonical
		// state or copy an unmaterialized shallow request.
		attemptReq := *llmRequest
		attemptReq.Model = entry.ActualModel
		if forceStream {
			streamTrue := true
			attemptReq.Stream = &streamTrue
			var opts llm.StreamOptions
			if attemptReq.StreamOptions != nil {
				opts = *attemptReq.StreamOptions
			}
			opts.IncludeUsage = true
			attemptReq.StreamOptions = &opts
		}
		attemptReqPtr := applyTransformOptions(&attemptReq, candidate.Channel.Settings)
		attemptReqPtr = filterResponseCustomToolMessagesForNonResponsesOutbound(attemptReqPtr, p.wrapped)

		httpRequest, err = p.wrapped.TransformRequest(ctx, attemptReqPtr)
		restoreBoundedReasoningRequest(p.state, llmRequest)
		if err != nil {
			contexts.FinishChannelCredentialAttempt(ctx, 0, true, requestAttemptCanceled(ctx, err))
			return nil, err
		}
	} else {
		restoreBoundedReasoningRequest(p.state, llmRequest)
	}

	// An all-excluded or otherwise empty API-key selection must fail before the
	// executor is created, rather than issuing an unauthenticated request.
	channel := candidate.Channel
	if !channel.Credentials.IsOAuth() {
		if apiKey, ok := contexts.GetChannelAPIKey(ctx); ok && apiKey == "" {
			err := fmt.Errorf("channel %d has no eligible API key credential", channel.ID)
			contexts.FinishChannelCredentialAttempt(ctx, 0, true, requestAttemptCanceled(ctx, err))
			return nil, err
		}
	}

	// OAuth egress is selected after the transformer has resolved/renewed the
	// OAuth credential, but still before the request reaches the executor.
	if err := channel.SelectOAuthCredentialEgress(ctx); err != nil {
		contexts.FinishChannelCredentialAttempt(ctx, 0, true, requestAttemptCanceled(ctx, err))
		return nil, err
	}

	p.credentialHTTPClient, p.credentialEgressSelected = contexts.GetChannelCredentialEgress(ctx)

	return httpRequest, nil
}

type passThroughRequestBuilder interface {
	BuildPassThroughRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error)
}

func (p *PersistentOutboundTransformer) canUsePassThroughRequestFastPath(
	ctx context.Context,
	candidate *ChannelModelsCandidate,
	llmRequest *llm.Request,
) bool {
	if p == nil || p.state == nil || p.wrapped == nil || candidate == nil || candidate.Channel == nil || llmRequest == nil {
		return false
	}
	if p.state.ReasoningBoundsActive || p.state.ReasoningBoundsEnforced || p.state.hasASTContentMutation() {
		return false
	}
	if llmRequest.RawRequest == nil || len(llmRequest.RawRequest.Body) == 0 {
		return false
	}
	if llmRequest.APIFormat != p.wrapped.APIFormat() {
		return false
	}
	if !passThroughBodySupported(llmRequest.APIFormat) {
		return false
	}
	if !passThroughStreamAligned(p.state.OriginalRequestStream, llmRequest.Stream) {
		return false
	}
	if isAxonHubFullPassThroughChannel(candidate.Channel) {
		return false
	}
	if shared.NativeResponsesWebSocket(ctx) && llmRequest.APIFormat == llm.APIFormatOpenAIResponse {
		return true
	}
	if candidate.Channel.Settings != nil && candidate.Channel.Settings.PassThroughBody != nil {
		return *candidate.Channel.Settings.PassThroughBody
	}
	if p.state.SystemService != nil {
		enabled, err := p.state.SystemService.PassThrough(ctx)
		if err == nil {
			return enabled
		}
	}
	return false
}

// ShouldDirectPassThroughStream reports whether the current streaming attempt
// can bypass LLM AST stream transformation and shadow drain goroutines.
func (p *PersistentOutboundTransformer) ShouldDirectPassThroughStream(ctx context.Context, _ *httpclient.Request) bool {
	if p == nil || p.state == nil || p.wrapped == nil {
		return false
	}
	if shared.NativeResponsesWebSocket(ctx) {
		return false
	}
	// Only bypass Inbound.TransformStream when the inbound transformer is one of
	// the standard unwrapped chat transformers (so custom decorators remain honored).
	switch p.state.inboundTransformer.(type) {
	case *anthropic.InboundTransformer, *openai.InboundTransformer, *responses.InboundTransformer:
	default:
		return false
	}
	if !p.isPassThroughEnabled(ctx, p.state.SystemService) {
		return false
	}
	p.state.DirectPassThroughStream = true
	return true
}

// WrapDirectPassThroughOutboundStream wraps the raw upstream stream with
// OutboundPersistentStream without running LLM AST stream conversion.
func (p *PersistentOutboundTransformer) WrapDirectPassThroughOutboundStream(
	ctx context.Context,
	_ *httpclient.Request,
	stream streams.Stream[*httpclient.StreamEvent],
) (streams.Stream[*httpclient.StreamEvent], error) {
	return NewOutboundPersistentStream(
		ctx,
		stream,
		p.state.Request,
		p.state.RequestExec,
		p.state.RequestService,
		p.state.UsageLogService,
		p,
		p.state.Perf,
		p.state,
	), nil
}

func requestAttemptCanceled(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		ctx.Err() != nil
}

func filterResponseCustomToolMessagesForNonResponsesOutbound(
	llmRequest *llm.Request,
	outbound transformer.Outbound,
) *llm.Request {
	if llmRequest == nil {
		return nil
	}

	if !isResponsesFormat(llmRequest.APIFormat) || supportsResponsesCustomTools(outbound) || !containsResponseCustomToolMessages(llmRequest.Messages) {
		return llmRequest
	}

	cloned := *llmRequest
	cloned.Messages = shared.FilterOutResponseCustomToolMessages(llmRequest.Messages)

	return &cloned
}

func supportsResponsesCustomTools(outbound transformer.Outbound) bool {
	if outbound == nil {
		return false
	}

	if isResponsesFormat(outbound.APIFormat()) {
		return true
	}

	capable, ok := outbound.(interface{ SupportsResponsesCustomTools() bool })
	return ok && capable.SupportsResponsesCustomTools()
}

func isResponsesFormat(format llm.APIFormat) bool {
	return format == llm.APIFormatOpenAIResponse || format == llm.APIFormatOpenAIResponseCompact
}

func containsResponseCustomToolMessages(messages []llm.Message) bool {
	for _, msg := range messages {
		for _, toolCall := range msg.ToolCalls {
			if toolCall.Type == llm.ToolTypeResponsesCustomTool || toolCall.ResponseCustomToolCall != nil {
				return true
			}
		}
	}

	return false
}

func (p *PersistentOutboundTransformer) TransformResponse(ctx context.Context, response *httpclient.Response) (*llm.Response, error) {
	return p.wrapped.TransformResponse(ctx, response)
}

func (p *PersistentOutboundTransformer) TransformStream(ctx context.Context, req *httpclient.Request, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	persistentStream := NewOutboundPersistentStream(
		ctx,
		stream,
		p.state.Request,
		p.state.RequestExec,
		p.state.RequestService,
		p.state.UsageLogService,
		p.wrapped, // Pass the wrapped outbound transformer for chunk aggregation
		p.state.Perf,
		p.state,
	)

	streamed, err := p.wrapped.TransformStream(ctx, req, persistentStream)
	if err != nil {
		// The pipeline closes the raw stream when outbound transformation fails,
		// but the persistent wrapper owns credential finalization and evidence.
		_ = persistentStream.Close()
		return nil, err
	}
	return streams.Map(streamed, func(response *llm.Response) *llm.Response {
		if response != nil {
			if response.ID != "" {
				persistentStream.streamMeta.ID = response.ID
			}
			if response.Usage != nil {
				persistentStream.streamMeta.Usage = response.Usage
			}
		}
		return response
	}), nil
}

func (p *PersistentOutboundTransformer) AggregateStreamChunks(
	ctx context.Context, req *httpclient.Request,
	chunks []*httpclient.StreamEvent,
) ([]byte, llm.ResponseMeta, error) {
	return p.wrapped.AggregateStreamChunks(ctx, req, chunks)
}

// GetRequestExecution returns the current request execution.
func (p *PersistentOutboundTransformer) GetRequestExecution() *ent.RequestExecution {
	return p.state.RequestExec
}

// GetRequest returns the current request.
func (p *PersistentOutboundTransformer) GetRequest() *ent.Request {
	return p.state.Request
}

// GetCurrentChannel returns the current channel.
func (p *PersistentOutboundTransformer) GetCurrentChannel() *biz.Channel {
	if p.state == nil || p.state.CurrentCandidate == nil {
		return nil
	}

	return p.state.CurrentCandidate.Channel
}

// GetCurrentModelID returns the current model ID for logging purposes.
func (p *PersistentOutboundTransformer) GetCurrentModelID() string {
	if p.state.CurrentCandidate == nil || len(p.state.CurrentCandidate.Models) == 0 {
		return ""
	}

	return p.state.CurrentCandidate.Models[p.state.CurrentModelIndex].ActualModel
}

// GetRequestedModel returns the originally requested model ID.
func (p *PersistentOutboundTransformer) GetRequestedModel() string {
	return p.state.OriginalModel
}

func retriesDisabledForCandidate(candidate *ChannelModelsCandidate) bool {
	return candidate != nil &&
		candidate.Channel != nil &&
		candidate.Channel.Settings != nil &&
		candidate.Channel.Settings.DisableRetries
}

func isCredentialFailoverStatus(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden,
		http.StatusTooManyRequests, 432:
		return true
	default:
		return false
	}
}

func (p *PersistentOutboundTransformer) requestContext() context.Context {
	if p.attemptContext != nil {
		return p.attemptContext
	}

	return context.Background()
}

// excludeFailedCredential records a status-specific failure and reports whether
// a strict alternate credential remains available for this request. It is
// intentionally narrower than the general retry policy: only an enabled
// multi-key channel can take this path, and policy refusals remain terminal.
func (p *PersistentOutboundTransformer) excludeFailedCredential(err error) bool {
	if p == nil || p.state == nil || p.state.CurrentCandidate == nil || p.state.CurrentCandidate.Channel == nil {
		return false
	}
	if p.state.cyberPolicyObserved() || retriesDisabledForCandidate(p.state.CurrentCandidate) {
		return false
	}

	status := ExtractStatusCodeFromError(err)
	if !isCredentialFailoverStatus(status) {
		return false
	}

	channel := p.state.CurrentCandidate.Channel
	if channel.RoutableCredentialCount() < 2 {
		return false
	}

	ctx := p.requestContext()
	key, ok := contexts.GetChannelAPIKey(ctx)
	if !ok || key == "" {
		return false
	}

	contexts.ExcludeChannelCredential(ctx, channel.ID, key)
	return channel.HasEligibleCredential(ctx)
}

// HasMoreChannels returns true if there are more candidates available for retry.
// It implements the pipeline.Retryable interface.
func (p *PersistentOutboundTransformer) HasMoreChannels() bool {
	if retriesDisabledForCandidate(p.state.CurrentCandidate) {
		return false
	}

	return p.state.CurrentCandidateIndex+1 < len(p.state.ChannelModelsCandidates)
}

// resetPassThroughStreamState cancels the current attempt's fan-out goroutine (if any)
// and clears pass-through stream state so the next attempt starts with a clean slate.
// Must be called before every retry to prevent goroutine leaks and data races on
// state.RawStreamErrRef.
func (p *PersistentOutboundTransformer) resetPassThroughStreamState() {
	if p.state.RawStreamAttempt != nil {
		p.state.RawStreamAttempt.stopAndWait()
		p.state.RawStreamAttempt = nil
	} else if p.state.RawStreamCancel != nil {
		p.state.RawStreamCancel()
	}
	p.state.RawStreamCancel = nil

	p.state.RawStreamCh = nil
	p.state.RawStreamErrRef = nil
}

// NextChannel moves to the next available candidate for retry.
// It implements the pipeline.Retryable interface.
func (p *PersistentOutboundTransformer) NextChannel(ctx context.Context) error {
	contexts.ResetChannelCredentialAttempt(ctx)

	// Cancel any in-flight pass-through stream goroutine from the previous attempt
	// so it exits promptly and releases its upstream HTTP connection.
	p.resetPassThroughStreamState()

	p.state.CurrentCandidateIndex++

	p.state.CurrentModelIndex = 0
	if p.state.CurrentCandidateIndex >= len(p.state.ChannelModelsCandidates) {
		return errors.New("no more candidates available for retry")
	}

	// Reset request execution for the new candidate
	p.state.RequestExec = nil
	p.state.PassThroughApplied = false

	candidate := p.state.ChannelModelsCandidates[p.state.CurrentCandidateIndex]
	p.state.CurrentCandidate = candidate
	p.wrapped = selectOutboundForCandidate(candidate)

	if log.DebugEnabled(ctx) {
		model := candidate.Models[0].ActualModel
		log.Debug(ctx, "switching to next channel for retry",
			log.String("channel", candidate.Channel.Name),
			log.String("model", model),
			log.Int("index", p.state.CurrentCandidateIndex),
			log.String("api_format", candidate.APIFormat),
		)
	}

	return nil
}

// CanRetry returns true if the current channel can be retried.
// It implements the pipeline.ChannelRetryable interface, it just check the error is retryable, the
// pipeline will ensure the maxSameChannelRetries is not exceeded.
func (p *PersistentOutboundTransformer) CanRetry(err error) bool {
	// This fence precedes failure-policy changes and alternate models: neither
	// is permission to repeat inference after accounting publication failed.
	if _, executed := errors.AsType[*biz.ExecutedAccountingError](err); executed {
		return false
	}
	if p.state.CurrentCandidate == nil {
		return false
	}

	if retriesDisabledForCandidate(p.state.CurrentCandidate) {
		return false
	}

	if errors.Is(err, errSkipCandidateByCircuitBreaker) || p.state.cyberPolicyObserved() {
		return false
	}

	statusCode := ExtractStatusCodeFromError(err)
	if statusCode == http.StatusTooManyRequests && p.state.CurrentCandidate.Channel.RoutableCredentialCount() < 2 {
		// Preserve the legacy single-key 429 fence even when a separate failure
		// policy happened to mutate routing for this attempt.
		return false
	}

	if p.state.FailurePolicyRoutingChanged {
		if isCredentialFailoverStatus(statusCode) && p.state.CurrentCandidate.Channel.RoutableCredentialCount() >= 2 {
			_ = p.excludeFailedCredential(err)
		}
		return true
	}

	// Local admission rejection: the same channel cannot make progress until the
	// local queue/RPM state changes, so bounce immediately to the next channel.
	if isChannelQueueError(err) || isLocalRPMExhaustedError(err) {
		return false
	}

	// Empty response detection: allow same-channel retry so the pipeline can
	// re-execute the request against the same (or next model in the) channel.
	if errors.Is(err, pipeline.ErrEmptyResponse) ||
		errors.Is(err, pipeline.ErrEmptyStreamChunks) ||
		errors.Is(err, pipeline.ErrEmptyAggregatedBody) {
		log.Debug(context.Background(), "empty response detected",
			log.Int("channel_id", p.state.CurrentCandidate.Channel.ID),
		)

		return true
	}

	// A configured multi-key channel may switch credentials on these upstream
	// auth/quota responses, but only when a strict healthy alternate is available.
	// This path runs before the legacy single-key 429 fence below.
	if isCredentialFailoverStatus(statusCode) && p.state.CurrentCandidate.Channel.RoutableCredentialCount() >= 2 {
		if p.excludeFailedCredential(err) {
			p.credentialRetryPending = true
			return true
		}

		return false
	}

	// 429 Too Many Requests: with a single routable key, skip same-channel retry
	// and let the pipeline switch to another channel.
	if statusCode == http.StatusTooManyRequests {
		log.Debug(context.Background(), "429 rate limit, skipping same-channel retry to switch to next channel",
			log.Int("channel_id", p.state.CurrentCandidate.Channel.ID),
		)

		return false
	}

	// if there are more models available in the current candidate, try the next model.
	if p.state.CurrentModelIndex+1 < len(p.state.CurrentCandidate.Models) {
		return true
	}

	// otherwise check if the error is retryable for the current channel.
	return isRetryableErrorForChannel(err, p.state.CurrentCandidate.Channel)
}

// PrepareForRetry implements the pipeline.ChannelRetryable interface.
// This will reset the request execution for the same channel, so that the same request can be retried.
// It will try the next model in the same channel if available.
func (p *PersistentOutboundTransformer) PrepareForRetry(ctx context.Context) error {
	contexts.ResetChannelCredentialAttempt(ctx)
	candidate := p.state.CurrentCandidate
	if p.state.FailurePolicyRoutingChanged {
		refreshed, err := p.refreshCurrentCandidateAfterRoutingChange(ctx)
		if err != nil {
			return err
		}
		candidate = refreshed
		p.state.FailurePolicyRoutingChanged = false
	}

	// Cancel any in-flight pass-through stream goroutine from the previous attempt
	// and join both fan-out branches before replacing attempt-correlated state.
	p.resetPassThroughStreamState()

	// Reset request execution for the same channel.
	p.state.RequestExec = nil
	p.state.PassThroughApplied = false

	// Credential failover repeats the same model with the newly selected key.
	if p.credentialRetryPending {
		p.credentialRetryPending = false
		return nil
	}

	// If there's another model in the list, advance to it.
	if p.state.CurrentModelIndex+1 < len(candidate.Models) {
		// Increase the model index to the next model.
		p.state.CurrentModelIndex++
		p.wrapped = selectOutboundForCandidate(candidate)

		if log.DebugEnabled(ctx) {
			model := candidate.Models[p.state.CurrentModelIndex].ActualModel
			log.Debug(ctx, "prepared same channel retry for next model",
				log.Any("channel", candidate.Channel.Name),
				log.Any("model", model),
				log.String("api_format", candidate.APIFormat),
				log.Int("current_candidate_index", p.state.CurrentCandidateIndex),
				log.Int("current_entry_index", p.state.CurrentModelIndex),
			)
		}

		return nil
	}

	// Otherwise, we're retrying the current (last) model.
	// It handle the models count less than retry policy.
	if log.DebugEnabled(ctx) {
		model := candidate.Models[p.state.CurrentModelIndex].ActualModel
		log.Debug(ctx, "prepared same channel retry for same model",
			log.Any("channel", candidate.Channel.Name),
			log.Any("model", model),
			log.Int("current_candidate_index", p.state.CurrentCandidateIndex),
			log.Int("current_entry_index", p.state.CurrentModelIndex),
		)
	}

	return nil
}

func (p *PersistentOutboundTransformer) refreshCurrentCandidateAfterRoutingChange(ctx context.Context) (*ChannelModelsCandidate, error) {
	if p.state == nil || p.state.CurrentCandidate == nil || p.state.CurrentCandidate.Channel == nil {
		return nil, errors.New("no current candidate available after failure policy routing change")
	}
	if p.state.ChannelService == nil {
		return p.state.CurrentCandidate, nil
	}

	current := p.state.CurrentCandidate
	if err := p.state.ChannelService.ReloadEnabledChannelsCache(ctx); err != nil {
		return nil, fmt.Errorf("failed to reload channels after failure policy routing change: %w", err)
	}

	refreshedChannel := p.state.ChannelService.GetEnabledChannel(current.Channel.ID)
	if refreshedChannel == nil {
		return nil, fmt.Errorf("current channel %d is no longer routable after failure policy routing change", current.Channel.ID)
	}

	refreshed := *current
	refreshed.Channel = refreshedChannel
	if p.state.CurrentCandidateIndex >= 0 && p.state.CurrentCandidateIndex < len(p.state.ChannelModelsCandidates) {
		p.state.ChannelModelsCandidates[p.state.CurrentCandidateIndex] = &refreshed
	}
	p.state.CurrentCandidate = &refreshed
	p.wrapped = selectOutboundForCandidate(&refreshed)

	return &refreshed, nil
}

// CustomizeExecutor customizes the executor for the current channel.
// If the current channel has an executor, it will be used.
// Otherwise, the default executor will be used.
//
// The customized executor will be used to execute the request.
// e.g. the aws bedrock process need a custom executor to handle the request.
// It implements the pipeline.ChannelCustomizedExecutor interface.
func (p *PersistentOutboundTransformer) CustomizeExecutor(executor pipeline.Executor) pipeline.Executor {
	// Start with the default executor, then layer customizations.
	customizedExecutor := executor

	channel := p.GetCurrentChannel()
	if channel == nil {
		return customizedExecutor
	}

	// A selected credential client is the base executor before protocol-specific
	// customization. This preserves wrappers such as Codex/Responses WebSocket
	// executors while preventing them from being built around the channel's
	// legacy transport.
	if p.credentialEgressSelected && p.credentialHTTPClient != nil {
		customizedExecutor = p.credentialHTTPClient
	} else if p.state.Proxy != nil {
		// Test proxy override takes precedence over channel settings.
		if channel.HTTPClient != nil {
			customizedExecutor = channel.HTTPClient.WithProxy(p.state.Proxy)
		} else {
			customizedExecutor = httpclient.NewHttpClientWithProxy(p.state.Proxy)
		}
	} else if channel.HTTPClient != nil {
		// Use the channel's own HTTP client, which is pre-configured with its proxy settings.
		customizedExecutor = channel.HTTPClient
	}
	// Allow the selected outbound transformer (e.g., for AWS signing or
	// Responses WebSocket) to wrap the already policy-selected executor.
	outbound := p.wrapped
	if outbound == nil {
		outbound = channel.Outbound
	}
	if custom, ok := outbound.(pipeline.ChannelCustomizedExecutor); ok {
		return custom.CustomizeExecutor(customizedExecutor)
	}

	return customizedExecutor
}

// ChannelFirstEventTimeout implements pipeline.ChannelStreamFirstEventTimeout.
// A positive StreamFirstEventTimeoutSeconds overrides the global policy for the
// active channel; zero or negative inherits the global stream first-event timeout.
func (p *PersistentOutboundTransformer) ChannelFirstEventTimeout() time.Duration {
	channel := p.GetCurrentChannel()
	if channel == nil || channel.Channel == nil || channel.Settings == nil {
		return 0
	}
	if channel.Settings.StreamFirstEventTimeoutSeconds <= 0 {
		return 0
	}

	return time.Duration(channel.Settings.StreamFirstEventTimeoutSeconds) * time.Second
}
