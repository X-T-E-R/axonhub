package pipeline

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestClassifyRawStreamEvent_AnthropicAndSiblingPreambles(t *testing.T) {
	tests := []struct {
		name      string
		apiFormat llm.APIFormat
		event     *httpclient.StreamEvent
		want      rawStreamEventClass
	}{
		{
			name:      "anthropic empty thinking content_block_start is preamble",
			apiFormat: llm.APIFormatAnthropicMessage,
			event: &httpclient.StreamEvent{
				Type: "content_block_start",
				Data: []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`),
			},
			want: rawEventPreamble,
		},
		{
			name:      "anthropic non-empty thinking content_block_start is content",
			apiFormat: llm.APIFormatAnthropicMessage,
			event: &httpclient.StreamEvent{
				Type: "content_block_start",
				Data: []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"step 1"}}`),
			},
			want: rawEventContent,
		},
		{
			name:      "anthropic thinking content_block_start with signature is content",
			apiFormat: llm.APIFormatAnthropicMessage,
			event: &httpclient.StreamEvent{
				Type: "content_block_start",
				Data: []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":"sig_123"}}`),
			},
			want: rawEventContent,
		},
		{
			name:      "anthropic empty redacted_thinking content_block_start is preamble",
			apiFormat: llm.APIFormatAnthropicMessage,
			event: &httpclient.StreamEvent{
				Type: "content_block_start",
				Data: []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":""}}`),
			},
			want: rawEventPreamble,
		},
		{
			name:      "anthropic non-empty redacted_thinking content_block_start is content",
			apiFormat: llm.APIFormatAnthropicMessage,
			event: &httpclient.StreamEvent{
				Type: "content_block_start",
				Data: []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"opaque"}}`),
			},
			want: rawEventContent,
		},
		{
			name:      "anthropic empty text content_block_start is preamble",
			apiFormat: llm.APIFormatAnthropicMessage,
			event: &httpclient.StreamEvent{
				Type: "content_block_start",
				Data: []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
			},
			want: rawEventPreamble,
		},
		{
			name:      "anthropic tool_use content_block_start is content",
			apiFormat: llm.APIFormatAnthropicMessage,
			event: &httpclient.StreamEvent{
				Type: "content_block_start",
				Data: []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"read","input":{}}}`),
			},
			want: rawEventContent,
		},
		{
			name:      "anthropic server_tool_use content_block_start is content",
			apiFormat: llm.APIFormatAnthropicMessage,
			event: &httpclient.StreamEvent{
				Type: "content_block_start",
				Data: []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"stu_1","name":"web_search","input":{}}}`),
			},
			want: rawEventContent,
		},
		{
			name:      "anthropic inline tool result content_block_start is content",
			apiFormat: llm.APIFormatAnthropicMessage,
			event: &httpclient.StreamEvent{
				Type: "content_block_start",
				Data: []byte(`{"type":"content_block_start","index":1,"content_block":{"type":"web_search_tool_result","tool_use_id":"stu_1","content":[]}}`),
			},
			want: rawEventContent,
		},
		{
			name:      "openai responses empty output_text delta is preamble",
			apiFormat: llm.APIFormatOpenAIResponse,
			event: &httpclient.StreamEvent{
				Type: "response.output_text.delta",
				Data: []byte(`{"type":"response.output_text.delta","delta":""}`),
			},
			want: rawEventPreamble,
		},
		{
			name:      "openai responses non-empty output_text delta is content",
			apiFormat: llm.APIFormatOpenAIResponse,
			event: &httpclient.StreamEvent{
				Type: "response.output_text.delta",
				Data: []byte(`{"type":"response.output_text.delta","delta":"hello"}`),
			},
			want: rawEventContent,
		},
		{
			name:      "openai responses empty reasoning_text delta is preamble",
			apiFormat: llm.APIFormatOpenAIResponse,
			event: &httpclient.StreamEvent{
				Type: "response.reasoning_text.delta",
				Data: []byte(`{"type":"response.reasoning_text.delta","delta":""}`),
			},
			want: rawEventPreamble,
		},
		{
			name:      "openai responses empty message output_item.done is preamble",
			apiFormat: llm.APIFormatOpenAIResponse,
			event: &httpclient.StreamEvent{
				Type: "response.output_item.done",
				Data: []byte(`{"type":"response.output_item.done","item":{"type":"message","content":[{"type":"output_text","text":""}]}}`),
			},
			want: rawEventPreamble,
		},
		{
			name:      "openai responses empty reasoning output_item.done is preamble",
			apiFormat: llm.APIFormatOpenAIResponse,
			event: &httpclient.StreamEvent{
				Type: "response.output_item.done",
				Data: []byte(`{"type":"response.output_item.done","item":{"type":"reasoning","summary":[{"type":"summary_text","text":""}]}}`),
			},
			want: rawEventPreamble,
		},
		{
			name:      "openai responses non-empty message output_item.done is content",
			apiFormat: llm.APIFormatOpenAIResponse,
			event: &httpclient.StreamEvent{
				Type: "response.output_item.done",
				Data: []byte(`{"type":"response.output_item.done","item":{"type":"message","content":[{"type":"output_text","text":"hello"}]}}`),
			},
			want: rawEventContent,
		},
		{
			name:      "openai responses function_call output_item.done is content",
			apiFormat: llm.APIFormatOpenAIResponse,
			event: &httpclient.StreamEvent{
				Type: "response.output_item.done",
				Data: []byte(`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"call_1","name":"read","arguments":"{}"}}`),
			},
			want: rawEventContent,
		},
		{
			name:      "openai chat empty reasoning delta is preamble",
			apiFormat: llm.APIFormatOpenAIChatCompletion,
			event: &httpclient.StreamEvent{
				Data: []byte(`{"choices":[{"index":0,"delta":{"role":"assistant","content":"","reasoning_content":""}}]}`),
			},
			want: rawEventPreamble,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, classifyRawStreamEvent(tt.apiFormat, tt.event))
		})
	}
}

func TestMessageTextContent_EmptyReasoningPointerRemainsPreamble(t *testing.T) {
	empty := ""
	responses := []*llm.Response{
		{
			Choices: []llm.Choice{{
				Delta: &llm.Message{
					Role:               "assistant",
					ReasoningContent:   &empty,
					Reasoning:          &empty,
					ReasoningSignature: &empty,
				},
			}},
		},
	}

	text, textOnly := bufferedResponsesTextContent(responses)
	require.True(t, textOnly)
	require.Empty(t, text)
}
