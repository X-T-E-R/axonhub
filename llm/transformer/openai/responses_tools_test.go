package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
)

func TestResponsesToolBindingRejectsInvalidWrapper(t *testing.T) {
	bindings := responsesToolBindings{"emit": {Name: "emit", Custom: true}}
	for _, args := range []string{`{`, `null`, `[]`, `{}`, `{"input":null}`, `{"input":1}`, `{"input":"ok","other":true}`} {
		t.Run(args, func(t *testing.T) {
			_, err := bindings.restore(llm.ToolCall{ID: "call", Function: llm.FunctionCall{Name: "emit", Arguments: args}})
			require.Error(t, err)
		})
	}
	for _, input := range []string{"", "line1\nline2", "\"quote\"\\path", "中文 😀"} {
		args, err := json.Marshal(map[string]string{"input": input})
		require.NoError(t, err)
		call, err := bindings.restore(llm.ToolCall{ID: "call", Function: llm.FunctionCall{Name: "emit", Arguments: string(args)}})
		require.NoError(t, err)
		require.Equal(t, input, call.ResponseCustomToolCall.Input)
	}
	_, err := bindings.restore(llm.ToolCall{Function: llm.FunctionCall{Name: "emit", Arguments: `{"input":"ok"}`}})
	require.Error(t, err)
}

func TestResponsesToolStreamParallelSnapshotsAndFragments(t *testing.T) {
	bindings := responsesToolBindings{
		"emit":     {Name: "emit", Custom: true},
		"ns__echo": {Name: "echo", Namespace: "ns"},
	}
	for _, snapshots := range []bool{false, true} {
		t.Run(map[bool]string{false: "deltas", true: "snapshots"}[snapshots], func(t *testing.T) {
			calls := []llm.ToolCall{
				{ID: "a", Type: "function", Function: llm.FunctionCall{Name: "emit", Arguments: `{"input":"exact"}`}},
				{ID: "b", Type: "function", Function: llm.FunctionCall{Name: "ns__echo", Arguments: `{"value":"ok"}`}},
			}
			var chunks []*llm.Response
			if snapshots {
				chunks = append(chunks, &llm.Response{Choices: []llm.Choice{{Index: 0, Message: &llm.Message{ToolCalls: calls}, FinishReason: lo.ToPtr("tool_calls")}}})
			} else {
				calls[1].Index = 1
				first := calls[0]
				first.Function.Name = "em"
				first.Function.Arguments = `{"input":`
				chunks = append(chunks, &llm.Response{Choices: []llm.Choice{{Delta: &llm.Message{ToolCalls: []llm.ToolCall{calls[1], first}}}}})
				chunks = append(chunks, &llm.Response{Choices: []llm.Choice{{Delta: &llm.Message{ToolCalls: []llm.ToolCall{{Index: 0, Function: llm.FunctionCall{Name: "it", Arguments: `"exact"}`}}}}, FinishReason: lo.ToPtr("tool_calls")}}})
			}
			chunks = append(chunks, llm.DoneResponse)
			s := restoreResponsesToolStream(streams.SliceStream(chunks), bindings)
			var got []llm.ToolCall
			for s.Next() {
				r := s.Current()
				for _, choice := range r.Choices {
					for _, msg := range []*llm.Message{choice.Message, choice.Delta} {
						if msg != nil {
							got = append(got, msg.ToolCalls...)
						}
					}
				}
			}
			require.NoError(t, s.Err())
			require.Len(t, got, 2)
			require.Equal(t, "a", got[0].ID)
			require.Equal(t, "exact", got[0].ResponseCustomToolCall.Input)
			require.Equal(t, "b", got[1].ID)
			require.Equal(t, "ns", got[1].Function.Namespace)
			require.Equal(t, "echo", got[1].Function.Name)
		})
	}
}

func TestResponsesToolStreamUnfinishedAndIDMismatch(t *testing.T) {
	for _, done := range []bool{false, true} {
		chunks := []*llm.Response{{Choices: []llm.Choice{{Delta: &llm.Message{ToolCalls: []llm.ToolCall{{ID: "call", Type: "function", Function: llm.FunctionCall{Name: "emit", Arguments: `{"input":`}}}}}}}}
		if done {
			chunks = append(chunks, llm.DoneResponse)
		}
		s := restoreResponsesToolStream(streams.SliceStream(chunks), responsesToolBindings{"emit": {Name: "emit", Custom: true}})
		for s.Next() {
			_ = s.Current()
		}
		require.Error(t, s.Err(), "EOF and DONE must not silently discard a buffered tool call")
	}
}

func TestResponsesToolBindingDoesNotInferToolsFromText(t *testing.T) {
	resp := &llm.Response{Choices: []llm.Choice{{Message: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("<｜｜DSML｜｜ calls>example</｜｜DSML｜｜ calls>")}}}}}
	err := (responsesToolBindings{"emit": {Name: "emit", Custom: true}}).restoreResponse(resp)
	require.NoError(t, err)
	require.Empty(t, resp.Choices[0].Message.ToolCalls)
	require.Contains(t, *resp.Choices[0].Message.Content.Content, "DSML")
}

func TestResponsesToolBindingUniqueAliasesAndExactNames(t *testing.T) {
	bindings := responsesToolBindings{"functions__exec": {Name: "exec", Namespace: "functions", Custom: true}}
	call := llm.ToolCall{ID: "call", Function: llm.FunctionCall{Name: "exec", Arguments: `{"input":"text(1)"}`}}
	restored, err := bindings.restore(call)
	require.NoError(t, err)
	require.Equal(t, "functions", restored.ResponseCustomToolCall.Namespace)
	require.Equal(t, "text(1)", restored.ResponseCustomToolCall.Input)

	bindings["editor__exec"] = responsesToolBinding{Name: "exec", Namespace: "editor", Custom: true}
	_, err = bindings.restore(call)
	require.ErrorContains(t, err, "ambiguous")

	bindings["exec"] = responsesToolBinding{Name: "exec"}
	restored, err = bindings.restore(call)
	require.NoError(t, err)
	require.Nil(t, restored.ResponseCustomToolCall, "an exact ordinary function must not be captured by a custom alias")
	require.Equal(t, "exec", restored.Function.Name)
}

func TestResponsesToolStream_MidStreamErrIsNilUntilEOF(t *testing.T) {
	bindings := responsesToolBindings{"apply_patch": {Name: "apply_patch", Custom: true}}
	chunks := make([]*llm.Response, 0, 27)
	chunks = append(chunks, &llm.Response{
		ID:    "chat_1",
		Model: "deepseek-v4.1-flash",
		Choices: []llm.Choice{{
			Index: 0,
			Delta: &llm.Message{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					Index:    0,
					ID:       "call_patch",
					Type:     "function",
					Function: llm.FunctionCall{Name: "apply_patch", Arguments: `{"input":"`},
				}},
			},
		}},
	})
	for i := 0; i < 23; i++ {
		chunks = append(chunks, &llm.Response{
			ID:    "chat_1",
			Model: "deepseek-v4.1-flash",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{
					ToolCalls: []llm.ToolCall{{
						Index:    0,
						Function: llm.FunctionCall{Arguments: "a"},
					}},
				},
			}},
		})
	}
	chunks = append(chunks,
		&llm.Response{
			ID:    "chat_1",
			Model: "deepseek-v4.1-flash",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{
					ToolCalls: []llm.ToolCall{{
						Index:    0,
						Function: llm.FunctionCall{Arguments: `"}`},
					}},
				},
			}},
		},
		&llm.Response{
			ID:      "chat_1",
			Model:   "deepseek-v4.1-flash",
			Choices: []llm.Choice{{Index: 0, Delta: &llm.Message{}, FinishReason: lo.ToPtr("tool_calls")}},
		},
		llm.DoneResponse,
	)

	s := restoreResponsesToolStream(streams.SliceStream(chunks), bindings)
	var restored []llm.ToolCall
	for i := 0; s.Next(); i++ {
		// Mid-stream Err() must remain nil even after >16 pending tool chunks.
		require.NoError(t, s.Err(), "mid-stream Err() failed at chunk %d", i)
		cur := s.Current()
		for _, c := range cur.Choices {
			if c.Delta != nil {
				restored = append(restored, c.Delta.ToolCalls...)
			}
		}
	}
	require.NoError(t, s.Err())
	require.Len(t, restored, 1)
	require.NotNil(t, restored[0].ResponseCustomToolCall)
	require.Equal(t, "aaaaaaaaaaaaaaaaaaaaaaa", restored[0].ResponseCustomToolCall.Input)
}

func TestResponsesToolStream_ExplicitDoneFlushesValidPendingAndRejectsInvalidOrPureEOF(t *testing.T) {
	bindings := responsesToolBindings{"apply_patch": {Name: "apply_patch", Custom: true}}

	t.Run("explicit DONE with valid complete custom tool synthesizes terminal chunk", func(t *testing.T) {
		chunks := []*llm.Response{
			{
				ID:      "chat_done",
				Model:   "deepseek-v4.1-flash",
				Created: 1700000001,
				Choices: []llm.Choice{{
					Index: 0,
					Delta: &llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							Index:    0,
							ID:       "call_1",
							Type:     "function",
							Function: llm.FunctionCall{Name: "apply_patch", Arguments: `{"input":"patch ok"}`},
						}},
					},
				}},
			},
			llm.DoneResponse,
		}
		s := restoreResponsesToolStream(streams.SliceStream(chunks), bindings)
		got, err := streams.All(s)
		require.NoError(t, err)
		require.Len(t, got, 3)
		require.NotNil(t, got[1].Choices[0].FinishReason)
		require.Equal(t, "tool_calls", *got[1].Choices[0].FinishReason)
		require.Len(t, got[1].Choices[0].Delta.ToolCalls, 1)
		require.Equal(t, "patch ok", got[1].Choices[0].Delta.ToolCalls[0].ResponseCustomToolCall.Input)
		require.Equal(t, "[DONE]", got[2].Object)
	})

	t.Run("pure EOF with complete JSON still fails closed", func(t *testing.T) {
		chunks := []*llm.Response{{
			ID: "chat_eof",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{
					ToolCalls: []llm.ToolCall{{
						Index:    0,
						ID:       "call_1",
						Type:     "function",
						Function: llm.FunctionCall{Name: "apply_patch", Arguments: `{"input":"patch ok"}`},
					}},
				},
			}},
		}}
		s := restoreResponsesToolStream(streams.SliceStream(chunks), bindings)
		require.True(t, s.Next())
		require.NoError(t, s.Err(), "mid-stream Err() must still be nil before EOF")
		require.False(t, s.Next())
		require.ErrorIs(t, s.Err(), transformer.ErrIncompleteToolCall)
	})

	t.Run("explicit DONE with empty arguments fails closed", func(t *testing.T) {
		chunks := []*llm.Response{
			{
				ID: "chat_empty_args",
				Choices: []llm.Choice{{
					Index: 0,
					Delta: &llm.Message{
						ToolCalls: []llm.ToolCall{{
							Index:    0,
							ID:       "call_1",
							Type:     "function",
							Function: llm.FunctionCall{Name: "apply_patch", Arguments: ""},
						}},
					},
				}},
			},
			llm.DoneResponse,
		}
		s := restoreResponsesToolStream(streams.SliceStream(chunks), bindings)
		_, err := streams.All(s)
		require.ErrorIs(t, err, transformer.ErrIncompleteToolCall)
	})
}

func TestMergeOpenAIToolCallDelta_RepeatedFullNameAndPrefixAndFragments(t *testing.T) {
	tests := []struct {
		name      string
		fragments []llm.ToolCall
		wantName  string
		wantArgs  string
	}{
		{
			name: "repeated full name on every frame",
			fragments: []llm.ToolCall{
				{Index: 0, ID: "call_1", Type: "function", Function: llm.FunctionCall{Name: "apply_patch", Arguments: `{"input":"a`}},
				{Index: 0, ID: "call_1", Type: "function", Function: llm.FunctionCall{Name: "apply_patch", Arguments: `b"}`}},
				{Index: 0, Type: "function", Function: llm.FunctionCall{Name: "apply_patch", Arguments: ``}},
			},
			wantName: "apply_patch",
			wantArgs: `{"input":"ab"}`,
		},
		{
			name: "incremental fragments",
			fragments: []llm.ToolCall{
				{Index: 0, ID: "call_1", Type: "function", Function: llm.FunctionCall{Name: "ap"}},
				{Index: 0, Function: llm.FunctionCall{Name: "ply_patch", Arguments: `{"input":"ok"}`}},
			},
			wantName: "apply_patch",
			wantArgs: `{"input":"ok"}`,
		},
		{
			name: "cumulative prefix snapshot",
			fragments: []llm.ToolCall{
				{Index: 0, ID: "call_1", Type: "function", Function: llm.FunctionCall{Name: "ap"}},
				{Index: 0, Function: llm.FunctionCall{Name: "apply_patch", Arguments: `{"input":"ok"}`}},
			},
			wantName: "apply_patch",
			wantArgs: `{"input":"ok"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state := &openAIStreamToolCall{}
			var streamedName string
			for _, frag := range tc.fragments {
				delta, err := mergeOpenAIToolCallDelta(state, frag)
				require.NoError(t, err)
				streamedName += delta
			}
			require.Equal(t, tc.wantName, state.accumulated.Function.Name)
			require.Equal(t, tc.wantName, streamedName)
			require.Equal(t, tc.wantArgs, state.accumulated.Function.Arguments)
		})
	}
}

type stubErrLLMStream struct {
	chunks []*llm.Response
	idx    int
	err    error
}

func (s *stubErrLLMStream) Next() bool {
	if s.idx >= len(s.chunks) {
		return false
	}
	s.idx++
	return true
}

func (s *stubErrLLMStream) Current() *llm.Response {
	if s.idx == 0 || s.idx > len(s.chunks) {
		return nil
	}
	return s.chunks[s.idx-1]
}

func (s *stubErrLLMStream) Err() error {
	if s.idx >= len(s.chunks) {
		return s.err
	}
	return nil
}

func (s *stubErrLLMStream) Close() error { return nil }

func TestResponsesToolStream_UnexpectedEOFWrapsToolCallIntegrityAndPreservesOtherErrors(t *testing.T) {
	bindings := responsesToolBindings{"apply_patch": {Name: "apply_patch", Custom: true}}
	pendingChunk := func() *llm.Response {
		return &llm.Response{
			ID: "chat_ueof",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{
					ToolCalls: []llm.ToolCall{{
						Index:    0,
						ID:       "call_1",
						Type:     "function",
						Function: llm.FunctionCall{Name: "apply_patch", Arguments: `{"input":"partial`},
					}},
				},
			}},
		}
	}

	t.Run("wrapped io.ErrUnexpectedEOF satisfies both ErrIncompleteToolCall and io.ErrUnexpectedEOF", func(t *testing.T) {
		src := &stubErrLLMStream{
			chunks: []*llm.Response{pendingChunk()},
			err:    fmt.Errorf("read sse: %w", io.ErrUnexpectedEOF),
		}
		s := restoreResponsesToolStream(src, bindings)
		_, err := streams.All(s)
		require.ErrorIs(t, err, transformer.ErrIncompleteToolCall)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})

	preservedCases := []struct {
		name string
		err  error
	}{
		{name: "context.Canceled", err: context.Canceled},
		{name: "context.DeadlineExceeded", err: context.DeadlineExceeded},
		{
			name: "structured llm.ResponseError",
			err: &llm.ResponseError{
				StatusCode: 500,
				Detail:     llm.ErrorDetail{Code: "server_error", Message: "upstream failed"},
			},
		},
	}

	for _, tc := range preservedCases {
		t.Run("preserves "+tc.name, func(t *testing.T) {
			src := &stubErrLLMStream{
				chunks: []*llm.Response{pendingChunk()},
				err:    tc.err,
			}
			s := restoreResponsesToolStream(src, bindings)
			_, err := streams.All(s)
			require.ErrorIs(t, err, tc.err)
			require.NotErrorIs(t, err, transformer.ErrIncompleteToolCall)
		})
	}
}
