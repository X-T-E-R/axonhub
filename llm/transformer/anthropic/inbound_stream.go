package anthropic

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
)

func (t *InboundTransformer) TransformStream(
	ctx context.Context,
	stream streams.Stream[*llm.Response],
) (streams.Stream[*httpclient.StreamEvent], error) {
	// Create a custom stream that handles the stateful transformation
	return &anthropicInboundStream{
		source:               stream,
		ctx:                  ctx,
		toolCalls:            make(map[int]*llm.ToolCall),
		toolCallDeltas:       make(map[int][]string),
		toolCallSnapshots:    make(map[int]bool),
		pendingTextCitations: nil,
	}, nil
}

// anthropicInboundStream implements the stateful stream transformation.
//
//nolint:containedctx // Checked.
type anthropicInboundStream struct {
	source                    streams.Stream[*llm.Response]
	ctx                       context.Context
	hasStarted                bool
	hasTextContentStarted     bool
	hasThinkingContentStarted bool
	hasToolContentStarted     bool
	hasFinished               bool
	requiresCandidateFinish   bool
	geminiCandidateFinishes   map[int]bool
	messageStoped             bool
	messageID                 string
	model                     string
	contentIndex              int64
	eventQueue                []*httpclient.StreamEvent
	queueIndex                int
	err                       error
	stopReason                *string
	pendingUsage              *Usage
	// Tool call tracking
	toolCalls            map[int]*llm.ToolCall // Track tool calls by index
	currentToolCallIndex int
	hasCurrentToolCall   bool
	toolCallsFlushed     bool
	toolCallDeltas       map[int][]string
	toolCallSnapshots    map[int]bool

	lastEventType string

	// Buffered signature: when signature arrives before thinking starts,
	// we hold it until thinking finishes.
	pendingSignature *string

	// Buffered citations for the currently open text block. These are emitted as
	// citations_delta events immediately before the text block is closed.
	pendingTextCitations []TextCitation
}

// generateSignature generates a random signature using base64(uuid).
func generateSignature() string {
	return base64.StdEncoding.EncodeToString([]byte(uuid.New().String()))
}

func citationKey(citation TextCitation) string {
	return citation.Type + "\x00" + citation.URL + "\x00" + citation.Title
}

func (s *anthropicInboundStream) appendPendingTextCitations(annotations []llm.Annotation, metadata map[string]any) {
	for _, annotation := range annotations {
		citation, ok := citationFromLLMAnnotation(annotation, metadata)
		if !ok {
			continue
		}

		key := citationKey(citation)
		exists := lo.ContainsBy(s.pendingTextCitations, func(existing TextCitation) bool {
			return citationKey(existing) == key
		})
		if exists {
			continue
		}

		s.pendingTextCitations = append(s.pendingTextCitations, citation)
	}
}

func (s *anthropicInboundStream) flushPendingTextCitations() error {
	if !s.hasTextContentStarted || len(s.pendingTextCitations) == 0 {
		return nil
	}

	for i := range s.pendingTextCitations {
		citation := s.pendingTextCitations[i]
		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_delta",
			Index: &s.contentIndex,
			Delta: &StreamDelta{
				Type:     lo.ToPtr("citations_delta"),
				Citation: &citation,
			},
		}); err != nil {
			return fmt.Errorf("failed to enqueue citations_delta event: %w", err)
		}
	}

	s.pendingTextCitations = nil

	return nil
}

func (s *anthropicInboundStream) emitBufferedReadToolArguments(toolCallIndex int) error {
	toolCall := s.toolCalls[toolCallIndex]
	if toolCall == nil || !isReadToolName(toolCall.Function.Name) {
		return nil
	}

	arguments := toolCall.Function.Arguments
	if arguments == "" {
		return nil
	}

	sanitized, complete := normalizeReadToolArguments(arguments)
	if !complete {
		sanitized = arguments
	}

	streamEvent := StreamEvent{
		Type:  "content_block_delta",
		Index: &s.contentIndex,
		Delta: &StreamDelta{
			Type:        lo.ToPtr("input_json_delta"),
			PartialJSON: &sanitized,
		},
	}
	if err := s.enqueEvent(&streamEvent); err != nil {
		return fmt.Errorf("failed to enqueue buffered Read input_json_delta event: %w", err)
	}

	toolCall.Function.Arguments = ""

	return nil
}

func (s *anthropicInboundStream) emitCurrentReadToolArguments() error {
	if !s.hasCurrentToolCall {
		return nil
	}

	return s.emitBufferedReadToolArguments(s.currentToolCallIndex)
}

func (s *anthropicInboundStream) closeToolBlock() error {
	if !s.hasToolContentStarted {
		return nil
	}

	if err := s.emitCurrentReadToolArguments(); err != nil {
		return err
	}

	s.hasToolContentStarted = false
	s.hasCurrentToolCall = false

	streamEvent := StreamEvent{
		Type:  "content_block_stop",
		Index: &s.contentIndex,
	}
	if err := s.enqueEvent(&streamEvent); err != nil {
		return fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
	}

	s.contentIndex += 1

	return nil
}

func (s *anthropicInboundStream) accumulateToolCalls(toolCalls []llm.ToolCall, snapshot bool) error {
	if s.toolCallsFlushed && len(toolCalls) > 0 {
		return fmt.Errorf("%w: received tool data after tool blocks were finalized", transformer.ErrIncompleteToolCall)
	}

	for _, incoming := range toolCalls {
		existing, ok := s.toolCalls[incoming.Index]
		wasNew := !ok
		if !ok {
			existing = &llm.ToolCall{Index: incoming.Index}
			s.toolCalls[incoming.Index] = existing
		}

		if incoming.ID != "" && existing.ID != "" && existing.ID != incoming.ID {
			return fmt.Errorf(
				"%w: tool index %d changed id from %s to %s",
				transformer.ErrIncompleteToolCall,
				incoming.Index,
				existing.ID,
				incoming.ID,
			)
		}
		if incoming.ID != "" {
			existing.ID = incoming.ID
		}
		if incoming.Type != "" {
			existing.Type = incoming.Type
		}
		if incoming.Function.Name != "" {
			existing.Function.Name = incoming.Function.Name
		}
		if incoming.Function.Namespace != "" {
			existing.Function.Namespace = incoming.Function.Namespace
		}
		if snapshot {
			existing.Function.Arguments = incoming.Function.Arguments
			s.toolCallSnapshots[incoming.Index] = true
		} else {
			existing.Function.Arguments += incoming.Function.Arguments
			if !wasNew || incoming.Function.Arguments != "" {
				s.toolCallDeltas[incoming.Index] = append(
					s.toolCallDeltas[incoming.Index],
					incoming.Function.Arguments,
				)
			}
		}
		if incoming.TransformerMetadata != nil {
			existing.TransformerMetadata = incoming.TransformerMetadata
		}
	}

	return nil
}

func (s *anthropicInboundStream) flushBufferedToolCalls() error {
	if s.toolCallsFlushed || len(s.toolCalls) == 0 {
		return nil
	}

	indexes := make([]int, 0, len(s.toolCalls))
	for index := range s.toolCalls {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)

	for _, index := range indexes {
		toolCall := s.toolCalls[index]
		if toolCall.ID == "" {
			return fmt.Errorf("%w: missing call id for %s", transformer.ErrIncompleteToolCall, toolCall.Function.Name)
		}
		if err := transformer.ValidateFunctionCall(
			toolCall.Function.Name,
			toolCall.Function.Arguments,
		); err != nil {
			return err
		}

		blockType := "tool_use"
		if anthropicType := getAnthropicType(toolCall.TransformerMetadata); anthropicType != "" {
			blockType = anthropicType
		}
		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_start",
			Index: &s.contentIndex,
			ContentBlock: &MessageContentBlock{
				Type:   blockType,
				ID:     toolCall.ID,
				Name:   &toolCall.Function.Name,
				Input:  json.RawMessage("{}"),
				Caller: getAnthropicCaller(toolCall.TransformerMetadata),
			},
		}); err != nil {
			return fmt.Errorf("failed to enqueue content_block_start event: %w", err)
		}

		deltas := s.toolCallDeltas[index]
		if s.toolCallSnapshots[index] || len(deltas) == 0 {
			deltas = []string{toolCall.Function.Arguments}
		}
		for deltaIndex := range deltas {
			arguments := deltas[deltaIndex]
			if err := s.enqueEvent(&StreamEvent{
				Type:  "content_block_delta",
				Index: &s.contentIndex,
				Delta: &StreamDelta{
					Type:        lo.ToPtr("input_json_delta"),
					PartialJSON: &arguments,
				},
			}); err != nil {
				return fmt.Errorf("failed to enqueue content_block_delta event: %w", err)
			}
		}

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_stop",
			Index: &s.contentIndex,
		}); err != nil {
			return fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
		}
		s.contentIndex++
	}

	s.toolCallsFlushed = true

	return nil
}

// closeThinkingBlock ensures any open or implied thinking block is properly
// closed. It handles three scenarios:
//  1. pendingSignature exists but no thinking block was started — creates a
//     synthetic empty thinking block (start + signature_delta + stop).
//  2. A thinking block is open — flushes any pending signature as
//     signature_delta, then emits content_block_stop.
//  3. Neither — no-op.
//
// If no signature is available when closing a thinking block, a random
// base64-encoded UUID is generated as a placeholder signature.
func (s *anthropicInboundStream) closeThinkingBlock() error {
	if s.pendingSignature != nil && !s.hasThinkingContentStarted {
		if len(s.toolCalls) > 0 && !s.toolCallsFlushed {
			if err := s.flushBufferedToolCalls(); err != nil {
				return fmt.Errorf("failed to flush tool calls before pending signature: %w", err)
			}
		}

		sig := s.pendingSignature
		s.pendingSignature = nil

		// Close any previously open content block before creating the synthetic thinking block.
		if s.hasTextContentStarted {
			if err := s.flushPendingTextCitations(); err != nil {
				return fmt.Errorf("failed to flush text citations before pending signature: %w", err)
			}

			s.hasTextContentStarted = false

			if err := s.enqueEvent(&StreamEvent{
				Type:  "content_block_stop",
				Index: &s.contentIndex,
			}); err != nil {
				return fmt.Errorf("failed to enqueue content_block_stop for text before pending signature: %w", err)
			}

			s.contentIndex += 1
		}

		if s.hasToolContentStarted {
			if err := s.closeToolBlock(); err != nil {
				return fmt.Errorf("failed to close tool before pending signature: %w", err)
			}
		}

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_start",
			Index: &s.contentIndex,
			ContentBlock: &MessageContentBlock{
				Type:     "thinking",
				Thinking: lo.ToPtr(""),
			},
		}); err != nil {
			return fmt.Errorf("failed to enqueue thinking content_block_start for pending signature: %w", err)
		}

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_delta",
			Index: &s.contentIndex,
			Delta: &StreamDelta{
				Type:      lo.ToPtr("signature_delta"),
				Signature: sig,
			},
		}); err != nil {
			return fmt.Errorf("failed to enqueue signature_delta for pending signature: %w", err)
		}

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_stop",
			Index: &s.contentIndex,
		}); err != nil {
			return fmt.Errorf("failed to enqueue content_block_stop for pending signature: %w", err)
		}

		s.contentIndex += 1

		return nil
	}

	if s.hasThinkingContentStarted {
		s.hasThinkingContentStarted = false

		// Use pending signature if available, otherwise generate a random one.
		sig := s.pendingSignature
		s.pendingSignature = nil

		if sig == nil {
			rs := generateSignature()
			sig = &rs
		}

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_delta",
			Index: &s.contentIndex,
			Delta: &StreamDelta{
				Type:      lo.ToPtr("signature_delta"),
				Signature: sig,
			},
		}); err != nil {
			return fmt.Errorf("failed to enqueue signature_delta event: %w", err)
		}

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_stop",
			Index: &s.contentIndex,
		}); err != nil {
			return fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
		}

		s.contentIndex += 1
	}

	return nil
}

func (s *anthropicInboundStream) closeOpenContentBlocks() error {
	if err := s.closeThinkingBlock(); err != nil {
		return fmt.Errorf("failed to close thinking block: %w", err)
	}

	if s.hasTextContentStarted {
		if err := s.flushPendingTextCitations(); err != nil {
			return fmt.Errorf("failed to flush text citations: %w", err)
		}

		s.hasTextContentStarted = false

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_stop",
			Index: &s.contentIndex,
		}); err != nil {
			return fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
		}

		s.contentIndex += 1
	}

	if s.hasToolContentStarted {
		if err := s.closeToolBlock(); err != nil {
			return fmt.Errorf("failed to close tool block: %w", err)
		}
	}

	return nil
}

func (s *anthropicInboundStream) enqueueTerminalEvents() error {
	streamEvent := StreamEvent{
		Type:  "message_delta",
		Usage: s.pendingUsage,
	}

	if s.stopReason != nil {
		streamEvent.Delta = &StreamDelta{
			StopReason: s.stopReason,
		}
	}

	if err := s.enqueEvent(&streamEvent); err != nil {
		return fmt.Errorf("failed to enqueue message_delta event: %w", err)
	}

	if err := s.enqueEvent(&StreamEvent{Type: "message_stop"}); err != nil {
		return fmt.Errorf("failed to enqueue message_stop event: %w", err)
	}

	s.messageStoped = true

	return nil
}

func (s *anthropicInboundStream) enqueEvent(ev *StreamEvent) error {
	// Some providers have a bug that generates duplicate "content_block_stop" events. This check ignores the duplicate to ensure compatibility.
	if s.lastEventType == "content_block_stop" && ev.Type == "content_block_stop" {
		return nil
	}

	s.lastEventType = ev.Type

	eventData, err := json.Marshal(ev)
	if err != nil {
		return err
	}

	s.eventQueue = append(s.eventQueue, &httpclient.StreamEvent{
		Type: ev.Type,
		Data: eventData,
	})

	return nil
}

func (s *anthropicInboundStream) geminiCandidatesFinished() bool {
	if len(s.geminiCandidateFinishes) == 0 {
		return false
	}
	for _, finished := range s.geminiCandidateFinishes {
		if !finished {
			return false
		}
	}
	return true
}

//nolint:maintidx // It is complex, and hard to split.
func (s *anthropicInboundStream) Next() bool {
	// If we have events in the queue, return them first
	if s.queueIndex < len(s.eventQueue) {
		return true
	}

	// Clear the queue and reset index for new events
	s.eventQueue = nil
	s.queueIndex = 0

	// Try to get the next chunk from source
	if !s.source.Next() {
		if s.source.Err() != nil || !s.hasStarted || s.messageStoped {
			return false
		}
		if len(s.toolCalls) > 0 && !s.hasFinished {
			s.err = fmt.Errorf("%w: stream ended before tool-call finish", transformer.ErrIncompleteToolCall)
			return false
		}

		if s.requiresCandidateFinish && !s.geminiCandidatesFinished() {
			s.err = fmt.Errorf("%w: Gemini stream ended before every candidate finish", transformer.ErrInvalidResponse)
			return false
		}

		if err := s.closeOpenContentBlocks(); err != nil {
			s.err = fmt.Errorf("failed to close content blocks at stream end: %w", err)
			return false
		}

		// A later Gemini candidate can introduce tools after the first finish.
		// Validate and emit those buffered calls before the whole-stream terminal.
		if s.requiresCandidateFinish && len(s.toolCalls) > 0 && !s.toolCallsFlushed {
			if err := s.flushBufferedToolCalls(); err != nil {
				s.err = err
				return false
			}
			s.stopReason = nil // Recompute for the newly emitted tool-use blocks.
		}

		if s.stopReason == nil {
			stopReason := "end_turn"
			if s.hasClientToolUse() {
				stopReason = "tool_use"
			}
			s.stopReason = &stopReason
		}

		if err := s.enqueueTerminalEvents(); err != nil {
			s.err = fmt.Errorf("failed to finalize message at stream end: %w", err)
			return false
		}

		return s.Next()
	}

	chunk := s.source.Current()
	if chunk != nil && chunk.Usage != nil && (s.pendingUsage == nil || chunk.Usage.HasTokens()) {
		s.pendingUsage = convertToAnthropicUsage(chunk.Usage)
	}

	if chunk == nil {
		return s.Next() // Try next chunk
	}

	// Handle [DONE] marker
	if chunk.Object == "[DONE]" {
		return s.Next() // Try next chunk
	}

	// Gemini requires a real terminal per observed candidate. Remember the
	// source format across later usage/[DONE] chunks that omit APIFormat.
	if chunk.APIFormat == llm.APIFormatGeminiContents {
		s.requiresCandidateFinish = true
	}
	if s.requiresCandidateFinish {
		if s.geminiCandidateFinishes == nil {
			s.geminiCandidateFinishes = make(map[int]bool)
		}
		for _, choice := range chunk.Choices {
			finished := choice.FinishReason != nil && *choice.FinishReason != ""
			s.geminiCandidateFinishes[choice.Index] = s.geminiCandidateFinishes[choice.Index] || finished
		}
	}

	// Initialize message ID and model from first chunk
	if s.messageID == "" && chunk.ID != "" {
		s.messageID = chunk.ID
	}

	if s.model == "" && chunk.Model != "" {
		s.model = chunk.Model
	}

	// Generate message_start event if this is the first chunk
	if !s.hasStarted {
		s.hasStarted = true

		usage := &Usage{
			InputTokens:  1,
			OutputTokens: 1,
		}
		if chunk.Usage != nil {
			usage = convertToAnthropicUsage(chunk.Usage)
		}

		streamEvent := StreamEvent{
			Type: "message_start",
			Message: &StreamMessage{
				ID:      s.messageID,
				Type:    "message",
				Role:    "assistant",
				Model:   s.model,
				Content: []MessageContentBlock{},
				Usage:   usage,
			},
		}

		err := s.enqueEvent(&streamEvent)
		if err != nil {
			s.err = fmt.Errorf("failed to enqueue message_start event: %w", err)
			return false
		}
	}

	// Process the current chunk
	if len(chunk.Choices) > 0 {
		choice := chunk.Choices[0]

		if choice.Message != nil && len(choice.Message.Annotations) > 0 {
			s.appendPendingTextCitations(choice.Message.Annotations, chunk.TransformerMetadata)
		}
		if choice.Delta != nil && len(choice.Delta.Annotations) > 0 {
			s.appendPendingTextCitations(choice.Delta.Annotations, chunk.TransformerMetadata)
		}

		// Handle reasoning content (thinking) delta
		if choice.Delta != nil && choice.Delta.ReasoningContent != nil && *choice.Delta.ReasoningContent != "" {
			// If the text content has started before the thinking content, we need to stop it
			if s.hasTextContentStarted {
				if err := s.flushPendingTextCitations(); err != nil {
					s.err = fmt.Errorf("failed to flush text citations before thinking: %w", err)
					return false
				}

				s.hasTextContentStarted = false

				if err := s.enqueEvent(&StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}); err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
					return false
				}

				s.contentIndex += 1
			}

			// If the tool content has started before the thinking content, we need to stop it
			if s.hasToolContentStarted {
				if err := s.closeToolBlock(); err != nil {
					s.err = fmt.Errorf("failed to close tool block before thinking: %w", err)
					return false
				}
			}

			// Generate content_block_start if this is the first thinking content
			if !s.hasThinkingContentStarted {
				s.hasThinkingContentStarted = true

				streamEvent := StreamEvent{
					Type:  "content_block_start",
					Index: &s.contentIndex,
					ContentBlock: &MessageContentBlock{
						Type:     "thinking",
						Thinking: lo.ToPtr(""),
					},
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_start event: %w", err)
					return false
				}
			}

			// Generate content_block_delta for thinking
			streamEvent := StreamEvent{
				Type:  "content_block_delta",
				Index: &s.contentIndex,
				Delta: &StreamDelta{
					Type:     lo.ToPtr("thinking_delta"),
					Thinking: choice.Delta.ReasoningContent,
				},
			}

			err := s.enqueEvent(&streamEvent)
			if err != nil {
				s.err = fmt.Errorf("failed to enqueue content_block_delta event: %w", err)
				return false
			}
		}

		// Buffer signature: always defer emission to closeThinkingBlock so that
		// we emit exactly one signature_delta per thinking block (avoiding
		// duplicates when a random placeholder would otherwise be generated).
		// If multiple signature chunks arrive, concatenate them to match the
		// aggregator's behavior.
		if choice.Delta != nil && choice.Delta.ReasoningSignature != nil && *choice.Delta.ReasoningSignature != "" {
			if s.pendingSignature == nil {
				s.pendingSignature = choice.Delta.ReasoningSignature
			} else {
				combined := *s.pendingSignature + *choice.Delta.ReasoningSignature
				s.pendingSignature = &combined
			}
		}

		// Handle redacted reasoning content (redacted_thinking)
		if choice.Delta != nil && choice.Delta.RedactedReasoningContent != nil && *choice.Delta.RedactedReasoningContent != "" {
			if err := s.closeThinkingBlock(); err != nil {
				s.err = fmt.Errorf("failed to close thinking block: %w", err)
				return false
			}

			// If the tool content has started before the redacted thinking content, we need to stop it
			if s.hasToolContentStarted {
				if err := s.closeToolBlock(); err != nil {
					s.err = fmt.Errorf("failed to close tool block before redacted thinking: %w", err)
					return false
				}
			}

			// If the text content has started before the redacted thinking content, we need to stop it
			if s.hasTextContentStarted {
				if err := s.flushPendingTextCitations(); err != nil {
					s.err = fmt.Errorf("failed to flush text citations: %w", err)
					return false
				}

				s.hasTextContentStarted = false

				streamEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
					return false
				}

				s.contentIndex += 1
			}

			// Generate content_block_start for redacted_thinking
			// Redacted thinking blocks come complete in content_block_start with their Data field already populated
			err := s.enqueEvent(&StreamEvent{
				Type:  "content_block_start",
				Index: &s.contentIndex,
				ContentBlock: &MessageContentBlock{
					Type: "redacted_thinking",
					Data: *choice.Delta.RedactedReasoningContent,
				},
			})
			if err != nil {
				s.err = fmt.Errorf("failed to enqueue redacted_thinking content_block_start event: %w", err)
				return false
			}

			// Generate content_block_stop for redacted_thinking immediately
			err = s.enqueEvent(&StreamEvent{
				Type:  "content_block_stop",
				Index: &s.contentIndex,
			})
			if err != nil {
				s.err = fmt.Errorf("failed to enqueue redacted_thinking content_block_stop event: %w", err)
				return false
			}

			s.contentIndex += 1
		}

		// Handle content delta
		if choice.Delta != nil && choice.Delta.Content.Content != nil && *choice.Delta.Content.Content != "" {
			if err := s.closeThinkingBlock(); err != nil {
				s.err = fmt.Errorf("failed to close thinking block: %w", err)
				return false
			}

			// If the tool content has started before the content block, we need to stop it
			if s.hasToolContentStarted {
				if err := s.closeToolBlock(); err != nil {
					s.err = fmt.Errorf("failed to close tool block before text: %w", err)
					return false
				}
			}

			// Generate content_block_start if this is the first content
			if !s.hasTextContentStarted {
				s.hasTextContentStarted = true

				streamEvent := StreamEvent{
					Type:  "content_block_start",
					Index: &s.contentIndex,
					ContentBlock: &MessageContentBlock{
						Type: "text",
						Text: lo.ToPtr(""),
					},
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_start event: %w", err)
					return false
				}
			}

			// Generate content_block_delta
			streamEvent := StreamEvent{
				Type:  "content_block_delta",
				Index: &s.contentIndex,
				Delta: &StreamDelta{
					Type: lo.ToPtr("text_delta"),
					Text: choice.Delta.Content.Content,
				},
			}

			err := s.enqueEvent(&streamEvent)
			if err != nil {
				s.err = fmt.Errorf("failed to enqueue content_block_delta event: %w", err)
				return false
			}
		}

		// Buffer tool calls until the terminal choice. Anthropic content blocks
		// cannot be interleaved, while unified/OpenAI streams can interleave
		// argument fragments by tool index. Delaying emission also lets an
		// authoritative Choice.Message snapshot replace provisional fragments.
		if (choice.Delta != nil && len(choice.Delta.ToolCalls) > 0) ||
			(choice.Message != nil && len(choice.Message.ToolCalls) > 0) {
			if err := s.closeThinkingBlock(); err != nil {
				s.err = fmt.Errorf("failed to close thinking block: %w", err)
				return false
			}

			// If the text content has started before the tool content, we need to stop it
			if s.hasTextContentStarted {
				if err := s.flushPendingTextCitations(); err != nil {
					s.err = fmt.Errorf("failed to flush text citations: %w", err)
					return false
				}

				s.hasTextContentStarted = false

				streamEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
					return false
				}

				s.contentIndex += 1
			}

			if choice.Delta != nil {
				if err := s.accumulateToolCalls(choice.Delta.ToolCalls, false); err != nil {
					s.err = err
					return false
				}
			}
			if choice.Message != nil {
				if err := s.accumulateToolCalls(choice.Message.ToolCalls, true); err != nil {
					s.err = err
					return false
				}
			}
		}

		// Handle assistant-inlined tool results (Anthropic *_tool_result
		// blocks carried via llm.Message.InlineToolResults). Each one is
		// emitted as a complete content_block_start + content_block_stop
		// pair, since Anthropic delivers tool result blocks whole.
		if choice.Delta != nil && len(choice.Delta.InlineToolResults) > 0 {
			if err := s.closeThinkingBlock(); err != nil {
				s.err = fmt.Errorf("failed to close thinking block: %w", err)
				return false
			}

			// Complete buffered tool-use blocks before starting their results.
			if len(s.toolCalls) > 0 && !s.toolCallsFlushed {
				if err := s.flushBufferedToolCalls(); err != nil {
					s.err = fmt.Errorf("failed to flush tool calls before tool_result: %w", err)
					return false
				}
			}

			// Close any open text block before starting a tool_result.
			if s.hasTextContentStarted {
				s.hasTextContentStarted = false

				stopEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}
				if err := s.enqueEvent(&stopEvent); err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
					return false
				}

				s.contentIndex += 1
			}

			for _, ir := range choice.Delta.InlineToolResults {
				block, ok := toolResultBlockFromInline(ir)
				if !ok {
					continue
				}

				startEvent := StreamEvent{
					Type:         "content_block_start",
					Index:        &s.contentIndex,
					ContentBlock: &block,
				}
				if err := s.enqueEvent(&startEvent); err != nil {
					s.err = fmt.Errorf("failed to enqueue *_tool_result content_block_start: %w", err)
					return false
				}

				stopEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}
				if err := s.enqueEvent(&stopEvent); err != nil {
					s.err = fmt.Errorf("failed to enqueue *_tool_result content_block_stop: %w", err)
					return false
				}

				s.contentIndex += 1
			}
		}

		// Handle finish reason
		if choice.FinishReason != nil && !s.hasFinished {
			s.hasFinished = true

			contentClosed := false

			if err := s.closeThinkingBlock(); err != nil {
				s.err = fmt.Errorf("failed to close thinking block: %w", err)
				return false
			}
			if s.lastEventType == "content_block_stop" {
				contentClosed = true
			}

			if s.hasTextContentStarted {
				if err := s.flushPendingTextCitations(); err != nil {
					s.err = fmt.Errorf("failed to flush text citations: %w", err)
					return false
				}

				s.hasTextContentStarted = false

				streamEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
					return false
				}

				s.contentIndex += 1
				contentClosed = true
			}

			if len(s.toolCalls) > 0 {
				if err := s.flushBufferedToolCalls(); err != nil {
					s.err = err
					return false
				}
				contentClosed = true
			}

			if !contentClosed && !s.hasTextContentStarted && !s.hasToolContentStarted && !s.hasThinkingContentStarted {
				streamEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
					return false
				}
			}

			// Convert finish reason to Anthropic format
			var stopReason string

			switch *choice.FinishReason {
			case "stop":
				stopReason = "end_turn"
				if s.hasClientToolUse() {
					stopReason = "tool_use"
				}
			case "length":
				stopReason = "max_tokens"
			case "tool_calls":
				stopReason = "tool_use"
			default:
				stopReason = "end_turn"
				if s.hasClientToolUse() {
					stopReason = "tool_use"
				}
			}

			// Store the stop reason for the terminal message_delta and latest usage.
			s.stopReason = &stopReason
		}
	}

	// Gemini usage cannot seal the stream: later frames may introduce another
	// candidate or a source error. Only clean source EOF can finalize Gemini.
	if chunk.Usage.HasTokens() && s.hasFinished && !s.messageStoped && !s.requiresCandidateFinish {
		// Preserve the legacy usage-triggered terminal for other providers.
		if err := s.enqueueTerminalEvents(); err != nil {
			s.err = err
			return false
		}
	}

	// Continue to the next event.
	return s.Next()
}

func (s *anthropicInboundStream) hasClientToolUse() bool {
	for _, toolCall := range s.toolCalls {
		anthropicType := getAnthropicType(toolCall.TransformerMetadata)
		if anthropicType == "" || anthropicType == "tool_use" {
			return true
		}
	}
	return false
}

func (s *anthropicInboundStream) Current() *httpclient.StreamEvent {
	if s.queueIndex < len(s.eventQueue) {
		event := s.eventQueue[s.queueIndex]
		s.queueIndex++

		return event
	}

	return nil
}

func (s *anthropicInboundStream) Err() error {
	if s.err != nil {
		return s.err
	}

	return s.source.Err()
}

func (s *anthropicInboundStream) Close() error {
	return s.source.Close()
}
