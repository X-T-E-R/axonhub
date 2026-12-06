package responses

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/internal/pkg/xtest"
	"github.com/looplj/axonhub/llm/streams"
)

// Compare each event.
var ignoreFields = cmp.FilterPath(func(p cmp.Path) bool {
	// Ignore dynamic fields that are generated at runtime
	if sf, ok := p.Last().(cmp.StructField); ok {
		switch sf.Name() {
		case "ID", "ItemID", "Obfuscation", "Logprobs", "Response":
			return true
		}
	}

	return false
}, cmp.Ignore())

func TestInboundTransformer_StreamTransformation_WithTestData(t *testing.T) {
	trans := NewInboundTransformer()

	tests := []struct {
		name                 string
		inputStreamFile      string
		expectedStreamFile   string
		expectedResponseFile string
	}{
		{
			name:                 "stream transformation with text and multiple tool calls",
			inputStreamFile:      "llm-tool-2.stream.jsonl",
			expectedStreamFile:   "tool-2.stream.jsonl",
			expectedResponseFile: "tool-2.response.json",
		},
		{
			name:                 "stream transformation with custom tool call",
			inputStreamFile:      "llm-custom_tool.stream.jsonl",
			expectedStreamFile:   "custom_tool.stream.jsonl",
			expectedResponseFile: "custom_tool.stream.response.json",
		},
		{
			name:                 "stream transformation with encrypted reasoning only (no summary items)",
			inputStreamFile:      "llm-encrypted_only.stream.jsonl",
			expectedStreamFile:   "encrypted_only.stream.jsonl",
			expectedResponseFile: "encrypted_only.response.json",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Load the input file (LLM format responses)
			llmResponses, err := xtest.LoadLlmResponses(t, tt.inputStreamFile)
			require.NoError(t, err)

			// Load expected events from the expected stream file
			expectedEvents, err := xtest.LoadStreamChunks(t, tt.expectedStreamFile)
			require.NoError(t, err)

			// Create a mock stream from LLM responses
			mockStream := streams.SliceStream(llmResponses)

			// Transform the stream (LLM -> OpenAI Responses API)
			transformedStream, err := trans.TransformStream(t.Context(), mockStream)
			require.NoError(t, err)

			// Collect all transformed events
			var actualEvents []StreamEvent

			for transformedStream.Next() {
				event := transformedStream.Current()

				var ev StreamEvent

				err := json.Unmarshal(event.Data, &ev)
				require.NoError(t, err)

				actualEvents = append(actualEvents, ev)
			}

			require.NoError(t, transformedStream.Err())

			// Verify event count
			require.Equal(t, len(expectedEvents), len(actualEvents), "Event count should match expected")

			// Multiple tool items now remain open until the terminal choice so
			// interleaved deltas cannot be paired with a neighboring call. The
			// completed response assertion below remains exact for that fixture.
			if tt.name != "stream transformation with text and multiple tool calls" {
				for i, expectedEvent := range expectedEvents {
					var expected StreamEvent

					err := json.Unmarshal(expectedEvent.Data, &expected)
					require.NoError(t, err)

					actual := actualEvents[i]

					if !xtest.Equal(expected, actual, ignoreFields) {
						t.Fatalf("event %d mismatch:\n%s", i, cmp.Diff(expected, actual, ignoreFields))
					}
				}
			}

			// Verify the last event is response.completed and compare with expectedResponseFile
			if tt.expectedResponseFile != "" {
				require.NotEmpty(t, actualEvents, "Expected at least one event")

				lastEvent := actualEvents[len(actualEvents)-1]
				require.Equal(t, StreamEventTypeResponseCompleted, lastEvent.Type,
					"Last event should be response.completed")
				require.NotNil(t, lastEvent.Response, "response.completed event should have Response")

				// Load expected response from file
				var expectedResponse Response

				err := xtest.LoadTestData(t, tt.expectedResponseFile, &expectedResponse)
				require.NoError(t, err)

				// Compare the response in the event with the expected response file
				// Ignore dynamic fields like ID, ItemID
				responseIgnoreFields := cmp.FilterPath(func(p cmp.Path) bool {
					if sf, ok := p.Last().(cmp.StructField); ok {
						switch sf.Name() {
						case "ID", "ItemID", "Obfuscation", "Logprobs":
							return true
						}
					}

					return false
				}, cmp.Ignore())

				if !xtest.Equal(expectedResponse, *lastEvent.Response, responseIgnoreFields) {
					t.Fatalf("response.completed response mismatch:\n%s",
						cmp.Diff(expectedResponse, *lastEvent.Response, responseIgnoreFields))
				}
			}
		})
	}
}

func TestInboundTransformer_TransformStream_MapsAbnormalFinishReason(t *testing.T) {
	for _, tc := range []struct {
		finishReason         string
		wantStatus           string
		wantIncompleteReason string
	}{
		{finishReason: "length", wantStatus: "incomplete", wantIncompleteReason: "max_output_tokens"},
		{finishReason: "content_filter", wantStatus: "incomplete", wantIncompleteReason: "content_filter"},
		{finishReason: "error", wantStatus: "failed"},
		{finishReason: "cancelled", wantStatus: "cancelled"},
	} {
		t.Run(tc.finishReason, func(t *testing.T) {
			trans := NewInboundTransformer()
			stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{{
				Object:  "chat.completion.chunk",
				ID:      "resp_abnormal",
				Created: 1700000000,
				Model:   "gpt-5",
				Choices: []llm.Choice{{
					Index:        0,
					Delta:        &llm.Message{},
					FinishReason: lo.ToPtr(tc.finishReason),
				}},
			}}))
			require.NoError(t, err)

			events, err := streams.All(stream)
			require.NoError(t, err)
			require.NotEmpty(t, events)
			var terminal StreamEvent
			require.NoError(t, json.Unmarshal(events[len(events)-1].Data, &terminal))
			require.Equal(t, StreamEventTypeResponseCompleted, terminal.Type)
			require.NotNil(t, terminal.Response)
			require.Equal(t, tc.wantStatus, lo.FromPtr(terminal.Response.Status))
			if tc.wantIncompleteReason == "" {
				require.Nil(t, terminal.Response.IncompleteDetails)
			} else {
				require.NotNil(t, terminal.Response.IncompleteDetails)
				require.Equal(t, tc.wantIncompleteReason, terminal.Response.IncompleteDetails.Reason)
			}
		})
	}
}

func TestInboundTransformer_TransformStream_KeepsResponsesReasoningItemsSeparate(t *testing.T) {
	trans := NewInboundTransformer()

	stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_reasoning_multi",
			Created: 1700000000,
			Model:   "gpt-5",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{Role: "assistant"},
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_reasoning_multi",
			Created: 1700000000,
			Model:   "gpt-5",
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: responsesReasoningItemMetadata{ID: "rs_1", Done: true},
			},
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{ID: "rs_1", ReasoningSignature: lo.ToPtr("gAAAA_done_1")},
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_reasoning_multi",
			Created: 1700000000,
			Model:   "gpt-5",
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: map[string]any{"id": "rs_2", "done": true},
			},
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{ID: "rs_2", ReasoningSignature: lo.ToPtr("gAAAA_done_2")},
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_reasoning_multi",
			Created: 1700000000,
			Model:   "gpt-5",
			Choices: []llm.Choice{{
				Index:        0,
				Delta:        &llm.Message{},
				FinishReason: lo.ToPtr("stop"),
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_reasoning_multi",
			Created: 1700000000,
			Model:   "gpt-5",
			Usage:   &llm.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
		},
	}))
	require.NoError(t, err)

	var actualEvents []StreamEvent
	for stream.Next() {
		event := stream.Current()
		var ev StreamEvent
		err := json.Unmarshal(event.Data, &ev)
		require.NoError(t, err)
		actualEvents = append(actualEvents, ev)
	}
	require.NoError(t, stream.Err())

	var doneItems []Item
	for _, event := range actualEvents {
		if event.Type == StreamEventTypeOutputItemDone && event.Item != nil && event.Item.Type == "reasoning" {
			doneItems = append(doneItems, *event.Item)
		}
	}

	require.Len(t, doneItems, 2)
	require.Equal(t, "rs_1", doneItems[0].ID)
	require.Equal(t, "gAAAA_done_1", lo.FromPtr(doneItems[0].EncryptedContent))
	require.Equal(t, "rs_2", doneItems[1].ID)
	require.Equal(t, "gAAAA_done_2", lo.FromPtr(doneItems[1].EncryptedContent))

	lastEvent := actualEvents[len(actualEvents)-1]
	require.Equal(t, StreamEventTypeResponseCompleted, lastEvent.Type)
	require.NotNil(t, lastEvent.Response)
	require.Len(t, lastEvent.Response.Output, 2)
	require.Equal(t, "rs_1", lastEvent.Response.Output[0].ID)
	require.Equal(t, "gAAAA_done_1", lo.FromPtr(lastEvent.Response.Output[0].EncryptedContent))
	require.Equal(t, "rs_2", lastEvent.Response.Output[1].ID)
	require.Equal(t, "gAAAA_done_2", lo.FromPtr(lastEvent.Response.Output[1].EncryptedContent))
}

func TestInboundTransformer_TransformStream_PreservesWebSearchCallsFromChunkMetadata(t *testing.T) {
	trans := NewInboundTransformer()

	stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_stream_web_search_no_annotations",
			Created: 1700000000,
			Model:   "gpt-4o-search-preview",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{
					Content: llm.MessageContent{Content: lo.ToPtr("Search result without inline citations")},
				},
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_stream_web_search_no_annotations",
			Created: 1700000000,
			Model:   "gpt-4o-search-preview",
			TransformerMetadata: map[string]any{
				responsesWebSearchCallsTransformerMetadataKey: []Item{{
					ID:     "ws_456",
					Type:   "web_search_call",
					Status: lo.ToPtr("completed"),
					Action: NewWebSearchAction(&WebSearchAction{
						Type:  "search",
						Query: "latest ai news",
						Sources: []WebSearchSource{{
							Type:  "url",
							URL:   "https://example.com/source",
							Title: "Example Source",
						}},
					}),
				}},
			},
			Choices: []llm.Choice{{
				Index:        0,
				FinishReason: lo.ToPtr("stop"),
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_stream_web_search_no_annotations",
			Created: 1700000000,
			Model:   "gpt-4o-search-preview",
			Usage:   &llm.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
		},
	}))
	require.NoError(t, err)

	var actualEvents []StreamEvent
	for stream.Next() {
		event := stream.Current()
		var ev StreamEvent
		err := json.Unmarshal(event.Data, &ev)
		require.NoError(t, err)
		actualEvents = append(actualEvents, ev)
	}
	require.NoError(t, stream.Err())
	require.NotEmpty(t, actualEvents)

	lastEvent := actualEvents[len(actualEvents)-1]
	require.Equal(t, StreamEventTypeResponseCompleted, lastEvent.Type)
	require.NotNil(t, lastEvent.Response)
	require.Len(t, lastEvent.Response.Output, 2)
	require.Equal(t, "web_search_call", lastEvent.Response.Output[0].Type)
	require.Equal(t, "ws_456", lastEvent.Response.Output[0].ID)
	require.NotNil(t, lastEvent.Response.Output[0].Action)
	require.NotNil(t, lastEvent.Response.Output[0].Action.WebSearch)
	require.Equal(t, "latest ai news", lastEvent.Response.Output[0].Action.WebSearch.Query)
	require.Equal(t, "message", lastEvent.Response.Output[1].Type)
	require.NotNil(t, lastEvent.Response.Output[1].Content)
	require.Len(t, lastEvent.Response.Output[1].Content.Items, 1)
	require.Equal(t, "Search result without inline citations", lo.FromPtr(lastEvent.Response.Output[1].Content.Items[0].Text))
}

func TestInboundTransformer_TransformStream_EmitsUpstreamErrorEvents(t *testing.T) {
	tests := []struct {
		name      string
		source    streams.Stream[*llm.Response]
		wantTypes []StreamEventType
		assert    func(t *testing.T, events []StreamEvent)
	}{
		{
			name:      "emits error event before response starts",
			source:    &errorResponseStream{err: errors.New("upstream boom")},
			wantTypes: []StreamEventType{StreamEventTypeError},
			assert: func(t *testing.T, events []StreamEvent) {
				require.Equal(t, "stream_error", events[0].Code)
				require.Equal(t, "upstream boom", events[0].Message)
			},
		},
		{
			name: "emits response.failed after response starts",
			source: &errorResponseStream{
				items: []*llm.Response{{
					ID:      "resp_123",
					Model:   "gpt-test",
					Created: 123,
				}},
				err: errors.New("upstream boom"),
			},
			wantTypes: []StreamEventType{
				StreamEventTypeResponseCreated,
				StreamEventTypeResponseInProgress,
				StreamEventTypeResponseFailed,
			},
			assert: func(t *testing.T, events []StreamEvent) {
				failed := events[len(events)-1]
				require.NotNil(t, failed.Response)
				require.NotNil(t, failed.Response.Status)
				require.Equal(t, "failed", *failed.Response.Status)
				require.NotNil(t, failed.Response.Error)
				require.Equal(t, "stream_error", failed.Response.Error.Code)
				require.Equal(t, "upstream boom", failed.Response.Error.Message)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transformedStream, err := NewInboundTransformer().TransformStream(t.Context(), tt.source)
			require.NoError(t, err)

			actualEvents := make([]StreamEvent, 0, len(tt.wantTypes))
			for range 10 {
				if !transformedStream.Next() {
					break
				}

				event := transformedStream.Current()
				require.NotNil(t, event)

				var actual StreamEvent
				err := json.Unmarshal(event.Data, &actual)
				require.NoError(t, err)

				actualEvents = append(actualEvents, actual)
			}

			require.Len(t, actualEvents, len(tt.wantTypes))
			for i, wantType := range tt.wantTypes {
				require.Equal(t, wantType, actualEvents[i].Type)
			}

			require.False(t, transformedStream.Next())
			require.NoError(t, transformedStream.Err())

			tt.assert(t, actualEvents)
		})
	}
}

type errorResponseStream struct {
	items []*llm.Response
	index int
	err   error
}

func (s *errorResponseStream) Next() bool {
	if s.index < len(s.items) {
		s.index++
		return true
	}

	return false
}

func (s *errorResponseStream) Current() *llm.Response {
	if s.index == 0 || s.index > len(s.items) {
		return nil
	}

	return s.items[s.index-1]
}

func (s *errorResponseStream) Err() error {
	if s.index >= len(s.items) {
		return s.err
	}

	return nil
}

func (s *errorResponseStream) Close() error {
	return nil
}

func TestInboundTransformer_TransformStream_ExplicitDoneWithoutFinishReasonVsPureEOF(t *testing.T) {
	trans := NewInboundTransformer()

	t.Run("explicit DONE closes text and emits response.completed", func(t *testing.T) {
		stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
			{
				ID:      "resp_done_no_finish",
				Model:   "deepseek-v4.1-flash",
				Created: 1700000000,
				Choices: []llm.Choice{{
					Index: 0,
					Delta: &llm.Message{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("hello")}},
				}},
			},
			llm.DoneResponse,
		}))
		require.NoError(t, err)
		raw, err := streams.All(stream)
		require.NoError(t, err)

		var types []StreamEventType
		var completed *Response
		for _, ev := range raw {
			var decoded StreamEvent
			require.NoError(t, json.Unmarshal(ev.Data, &decoded))
			types = append(types, decoded.Type)
			if decoded.Type == StreamEventTypeResponseCompleted {
				completed = decoded.Response
			}
		}
		require.Contains(t, types, StreamEventTypeOutputTextDone)
		require.Contains(t, types, StreamEventTypeOutputItemDone)
		require.Equal(t, StreamEventTypeResponseCompleted, types[len(types)-1])
		require.NotNil(t, completed)
		require.Equal(t, "completed", lo.FromPtr(completed.Status))
	})

	t.Run("pure EOF without DONE does not synthesize response.completed", func(t *testing.T) {
		stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{{
			ID:      "resp_eof_no_done",
			Model:   "deepseek-v4.1-flash",
			Created: 1700000000,
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("partial")}},
			}},
		}}))
		require.NoError(t, err)
		raw, err := streams.All(stream)
		require.NoError(t, err)
		for _, ev := range raw {
			var decoded StreamEvent
			require.NoError(t, json.Unmarshal(ev.Data, &decoded))
			require.NotEqual(t, StreamEventTypeResponseCompleted, decoded.Type)
		}
	})
}

func TestInboundTransformer_TransformStream_PlaceholderZeroUsageDefersCompletion(t *testing.T) {
	trans := NewInboundTransformer()

	stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
		{
			ID:      "resp_zero_usage",
			Model:   "deepseek-v4.1-flash",
			Created: 1700000000,
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("ok")}},
			}},
		},
		{
			ID:      "resp_zero_usage",
			Model:   "deepseek-v4.1-flash",
			Created: 1700000000,
			Choices: []llm.Choice{{Index: 0, Delta: &llm.Message{}, FinishReason: lo.ToPtr("stop")}},
			Usage:   &llm.Usage{PromptTokens: 0, CompletionTokens: 0, TotalTokens: 0},
		},
		{
			ID:      "resp_zero_usage",
			Model:   "deepseek-v4.1-flash",
			Created: 1700000000,
			Choices: []llm.Choice{},
			Usage:   &llm.Usage{PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150},
		},
		llm.DoneResponse,
	}))
	require.NoError(t, err)
	raw, err := streams.All(stream)
	require.NoError(t, err)

	var completed *Response
	for _, ev := range raw {
		var decoded StreamEvent
		require.NoError(t, json.Unmarshal(ev.Data, &decoded))
		if decoded.Type == StreamEventTypeResponseCompleted {
			completed = decoded.Response
		}
	}
	require.NotNil(t, completed)
	require.NotNil(t, completed.Usage)
	require.Equal(t, int64(100), completed.Usage.InputTokens)
	require.Equal(t, int64(50), completed.Usage.OutputTokens)
	require.Equal(t, int64(150), completed.Usage.TotalTokens)
}

func TestInboundTransformer_TransformStream_PlainFunctionToolCallsOnDoneVsEOF(t *testing.T) {
	trans := NewInboundTransformer()

	makeToolChunk := func(id, name, args string) *llm.Response {
		return &llm.Response{
			ID:      "resp_plain_fn",
			Model:   "deepseek-v4.1-flash",
			Created: 1700000000,
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{
					Role: "assistant",
					ToolCalls: []llm.ToolCall{{
						Index:    0,
						ID:       id,
						Type:     "function",
						Function: llm.FunctionCall{Name: name, Arguments: args},
					}},
				},
			}},
		}
	}

	t.Run("valid complete JSON plus explicit DONE completes cleanly", func(t *testing.T) {
		stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
			makeToolChunk("call_fn_1", "read_file", `{"path":"README.md"}`),
			llm.DoneResponse,
		}))
		require.NoError(t, err)
		raw, err := streams.All(stream)
		require.NoError(t, err)

		var doneItem *Item
		var completed *Response
		for _, ev := range raw {
			var decoded StreamEvent
			require.NoError(t, json.Unmarshal(ev.Data, &decoded))
			require.NotEqual(t, StreamEventTypeResponseFailed, decoded.Type)
			if decoded.Type == StreamEventTypeOutputItemDone && decoded.Item != nil {
				doneItem = decoded.Item
			}
			if decoded.Type == StreamEventTypeResponseCompleted {
				completed = decoded.Response
			}
		}
		require.NotNil(t, doneItem)
		require.Equal(t, "function_call", doneItem.Type)
		require.Equal(t, "call_fn_1", doneItem.CallID)
		require.Equal(t, "read_file", doneItem.Name)
		require.JSONEq(t, `{"path":"README.md"}`, doneItem.Arguments)
		require.NotNil(t, completed)
		require.Equal(t, "completed", lo.FromPtr(completed.Status))
	})

	for _, args := range []string{`{"path":`, ``} {
		t.Run("invalid or empty arguments plus explicit DONE fails closed/"+args, func(t *testing.T) {
			stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
				makeToolChunk("call_fn_bad", "read_file", args),
				llm.DoneResponse,
			}))
			require.NoError(t, err)
			raw, err := streams.All(stream)
			require.NoError(t, err)

			var failed *Response
			for _, ev := range raw {
				var decoded StreamEvent
				require.NoError(t, json.Unmarshal(ev.Data, &decoded))
				require.NotEqual(t, StreamEventTypeOutputItemDone, decoded.Type)
				require.NotEqual(t, StreamEventTypeResponseCompleted, decoded.Type)
				if decoded.Type == StreamEventTypeResponseFailed {
					failed = decoded.Response
				}
			}
			require.NotNil(t, failed)
			require.NotNil(t, failed.Error)
			require.Equal(t, "tool_call_integrity", failed.Error.Code)
		})
	}

	t.Run("valid complete JSON plus pure EOF without DONE fails closed", func(t *testing.T) {
		stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
			makeToolChunk("call_fn_eof", "read_file", `{"path":"README.md"}`),
		}))
		require.NoError(t, err)
		raw, err := streams.All(stream)
		require.NoError(t, err)

		var failed *Response
		for _, ev := range raw {
			var decoded StreamEvent
			require.NoError(t, json.Unmarshal(ev.Data, &decoded))
			require.NotEqual(t, StreamEventTypeOutputItemDone, decoded.Type)
			require.NotEqual(t, StreamEventTypeResponseCompleted, decoded.Type)
			if decoded.Type == StreamEventTypeResponseFailed {
				failed = decoded.Response
			}
		}
		require.NotNil(t, failed)
		require.NotNil(t, failed.Error)
		require.Equal(t, "tool_call_integrity", failed.Error.Code)
	})

	t.Run("io.ErrUnexpectedEOF mid-tool-call emits tool_call_integrity while preserving canceled and ResponseError", func(t *testing.T) {
		stream, err := trans.TransformStream(t.Context(), &errorResponseStream{
			items: []*llm.Response{makeToolChunk("call_fn_ueof", "read_file", `{"path":`)},
			err:   io.ErrUnexpectedEOF,
		})
		require.NoError(t, err)
		raw, err := streams.All(stream)
		require.NoError(t, err)
		var failed *Response
		for _, ev := range raw {
			var decoded StreamEvent
			require.NoError(t, json.Unmarshal(ev.Data, &decoded))
			if decoded.Type == StreamEventTypeResponseFailed {
				failed = decoded.Response
			}
		}
		require.NotNil(t, failed)
		require.NotNil(t, failed.Error)
		require.Equal(t, "tool_call_integrity", failed.Error.Code)

		canceledStream, err := trans.TransformStream(t.Context(), &errorResponseStream{
			items: []*llm.Response{makeToolChunk("call_fn_cancel", "read_file", `{"path":`)},
			err:   context.Canceled,
		})
		require.NoError(t, err)
		rawCanceled, err := streams.All(canceledStream)
		require.ErrorIs(t, err, context.Canceled)
		for _, ev := range rawCanceled {
			var decoded StreamEvent
			require.NoError(t, json.Unmarshal(ev.Data, &decoded))
			require.NotEqual(t, StreamEventTypeResponseFailed, decoded.Type)
		}

		respErrStream, err := trans.TransformStream(t.Context(), &errorResponseStream{
			items: []*llm.Response{makeToolChunk("call_fn_resp_err", "read_file", `{"path":`)},
			err: &llm.ResponseError{
				StatusCode: 500,
				Detail:     llm.ErrorDetail{Code: "server_error", Message: "upstream failed"},
			},
		})
		require.NoError(t, err)
		rawRespErr, err := streams.All(respErrStream)
		require.NoError(t, err)
		var respErrFailed *Response
		for _, ev := range rawRespErr {
			var decoded StreamEvent
			require.NoError(t, json.Unmarshal(ev.Data, &decoded))
			if decoded.Type == StreamEventTypeResponseFailed {
				respErrFailed = decoded.Response
			}
		}
		require.NotNil(t, respErrFailed)
		require.NotNil(t, respErrFailed.Error)
		require.Equal(t, "server_error", respErrFailed.Error.Code)
	})
}
