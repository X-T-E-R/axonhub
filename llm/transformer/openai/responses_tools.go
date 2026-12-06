package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
)

const responsesToolsMetadataKey = "openai_chat_responses_tools"

// This map belongs to one outgoing request, not the shared channel transformer.
type responsesToolBinding struct {
	Name      string
	Namespace string
	Custom    bool
}

type responsesToolBindings map[string]responsesToolBinding

type responsesToolDefinition struct {
	Type        string                        `json:"type"`
	Name        string                        `json:"name"`
	Description string                        `json:"description"`
	Parameters  json.RawMessage               `json:"parameters"`
	Strict      *bool                         `json:"strict"`
	Tools       []responsesToolDefinition     `json:"tools"`
	Format      *llm.ResponseCustomToolFormat `json:"format"`
}

func chatToolName(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "__" + name
}

func (bindings responsesToolBindings) addDefinitions(dst *Request, tools []responsesToolDefinition, namespace, namespaceDescription string, functionsRepresented bool) {
	for _, tool := range tools {
		if tool.Type == "namespace" {
			bindings.addDefinitions(dst, tool.Tools, tool.Name, strings.TrimSpace(namespaceDescription+"\n"+tool.Description), functionsRepresented)
			continue
		}
		if tool.Type != "function" && tool.Type != "custom" {
			continue
		}
		wireName := chatToolName(namespace, tool.Name)
		if namespace != "" || tool.Type == "custom" {
			bindings[wireName] = responsesToolBinding{Name: tool.Name, Namespace: namespace, Custom: tool.Type == "custom"}
		}
		if tool.Type == "function" && functionsRepresented {
			if namespaceDescription != "" {
				for i := range dst.Tools {
					if dst.Tools[i].Function.Name == wireName {
						dst.Tools[i].Function.Description = strings.TrimSpace(namespaceDescription + "\n" + dst.Tools[i].Function.Description)
					}
				}
			}
			continue
		}
		description := strings.TrimSpace(namespaceDescription + "\n" + tool.Description)
		function := Function{Name: wireName, Description: description, Parameters: tool.Parameters, Strict: tool.Strict}
		if tool.Type == "custom" {
			function.Description = strings.TrimSpace(description + "\nPass the exact freeform tool input in the input string.")
			if tool.Format != nil && tool.Format.Definition != "" {
				function.Description += "\nInput grammar (" + tool.Format.Syntax + "):\n" + tool.Format.Definition
			}
			function.Parameters = json.RawMessage(`{"type":"object","properties":{"input":{"type":"string"}},"required":["input"],"additionalProperties":false}`)
		}
		dst.Tools = append(dst.Tools, Tool{Type: "function", Function: function})
	}
}

type responsesToolStream struct {
	source      streams.Stream[*llm.Response]
	bindings    responsesToolBindings
	pending     map[int]map[int]*openAIStreamToolCall
	queue       []*llm.Response
	current     *llm.Response
	err         error
	exhausted   bool
	lastID      string
	lastModel   string
	lastCreated int64
}

func (s *responsesToolStream) Next() bool {
	if s.err != nil {
		return false
	}
	if len(s.queue) > 0 {
		s.current = s.queue[0]
		s.queue = s.queue[1:]
		return true
	}
	if s.exhausted {
		return false
	}
	for s.source.Next() {
		resp := s.source.Current()
		if resp == nil {
			continue
		}
		out, err := s.process(resp)
		if err != nil {
			s.err = err
			s.current = nil
			return false
		}
		if len(out) == 0 {
			continue
		}
		s.current = out[0]
		if len(out) > 1 {
			s.queue = append(s.queue, out[1:]...)
		}
		return true
	}
	s.exhausted = true
	s.current = nil
	if len(s.pending) > 0 {
		sourceErr := s.source.Err()
		switch {
		case sourceErr == nil:
			s.err = fmt.Errorf("%w: unfinished Chat tool calls", transformer.ErrIncompleteToolCall)
		case errors.Is(sourceErr, io.ErrUnexpectedEOF):
			s.err = fmt.Errorf("%w: unfinished Chat tool calls: %w", transformer.ErrIncompleteToolCall, sourceErr)
		}
	}
	return false
}

func (s *responsesToolStream) Current() *llm.Response {
	return s.current
}

func (s *responsesToolStream) Err() error {
	if s.err != nil {
		return s.err
	}
	return s.source.Err()
}

func (s *responsesToolStream) Close() error {
	return s.source.Close()
}

// Chat has no freeform tools. Encode their input in a function argument and
// retain the inverse mapping outside the provider JSON.
func lowerResponsesTools(src *llm.Request, dst *Request) (responsesToolBindings, error) {
	bindings := responsesToolBindings{}
	if src.ProviderExtensions != nil && src.ProviderExtensions.OpenAIResponses != nil {
		if ext := src.ProviderExtensions.OpenAIResponses.Request; ext != nil {
			for _, raw := range ext.RawTools {
				if raw.Type != "namespace" {
					continue
				}
				var ns responsesToolDefinition
				if err := json.Unmarshal(raw.Raw, &ns); err != nil {
					return nil, err
				}
				bindings.addDefinitions(dst, ns.Tools, ns.Name, ns.Description, true)
			}
			// Codex Responses Lite carries its tool catalog inside input,
			// not in the top-level tools field. Keep these raw input fragments
			// intact for native Responses upstreams; lower only at the Chat edge.
			for _, raw := range ext.RawInputItems {
				if raw.Type != "additional_tools" {
					continue
				}
				var item struct {
					Tools []responsesToolDefinition `json:"tools"`
				}
				if err := json.Unmarshal(raw.Raw, &item); err != nil {
					return nil, fmt.Errorf("%w: invalid additional_tools", transformer.ErrInvalidRequest)
				}
				bindings.addDefinitions(dst, item.Tools, "", "", false)
			}
		}
	}

	names := make(map[string]bool)
	hasCustom := slices.ContainsFunc(src.Tools, func(tool llm.Tool) bool {
		return tool.Type == llm.ToolTypeResponsesCustomTool && tool.ResponseCustomTool != nil
	})
	for _, tool := range dst.Tools {
		if names[tool.Function.Name] && (hasCustom || len(bindings) > 0) {
			return nil, fmt.Errorf("%w: duplicate Chat tool name %q", transformer.ErrInvalidRequest, tool.Function.Name)
		}
		names[tool.Function.Name] = true
	}
	for _, tool := range src.Tools {
		if tool.Type != llm.ToolTypeResponsesCustomTool || tool.ResponseCustomTool == nil {
			continue
		}
		custom := tool.ResponseCustomTool
		if names[custom.Name] {
			return nil, fmt.Errorf("%w: duplicate Chat tool name %q", transformer.ErrInvalidRequest, custom.Name)
		}
		names[custom.Name] = true
		bindings.addDefinitions(dst, []responsesToolDefinition{{
			Type: "custom", Name: custom.Name, Description: custom.Description, Format: custom.Format,
		}}, "", "", false)
	}
	// Exact top-level names must win over namespace shorthand, even when
	// another tool has the same short name.
	if len(bindings) > 0 {
		for _, tool := range dst.Tools {
			if _, ok := bindings[tool.Function.Name]; !ok {
				bindings[tool.Function.Name] = responsesToolBinding{Name: tool.Function.Name}
			}
		}
	}
	for i, message := range src.Messages {
		for j, call := range message.ToolCalls {
			if call.ResponseCustomToolCall != nil {
				custom := call.ResponseCustomToolCall
				args, err := json.Marshal(struct {
					Input string `json:"input"`
				}{custom.Input})
				if err != nil {
					return nil, err
				}
				name := chatToolName(custom.Namespace, custom.Name)
				_, resolved, _, err := bindings.resolve(name)
				if err != nil {
					return nil, err
				}
				dst.Messages[i].ToolCalls[j] = ToolCall{ID: custom.CallID, Type: "function", Index: call.Index,
					Function: FunctionCall{Name: resolved, Arguments: string(args)}}
			} else {
				name := chatToolName(call.Function.Namespace, call.Function.Name)
				_, resolved, _, err := bindings.resolve(name)
				if err != nil {
					return nil, err
				}
				dst.Messages[i].ToolCalls[j].Function.Name = resolved
			}
		}
	}
	if len(dst.Tools) > 0 {
		dst.ParallelToolCalls = src.ParallelToolCalls
	}
	if dst.ToolChoice != nil && dst.ToolChoice.NamedToolChoice != nil {
		choice := dst.ToolChoice.NamedToolChoice
		binding, name, ok, err := bindings.resolve(choice.Function.Name)
		if err != nil {
			return nil, err
		}
		choice.Function.Name = name
		if ok && binding.Custom {
			choice.Type = "function"
		}
	}
	if len(bindings) == 0 {
		return nil, nil
	}
	return bindings, nil
}

func responseBindings(req *httpclient.Request) responsesToolBindings {
	if req == nil {
		return nil
	}
	bindings, _ := req.TransformerMetadata[responsesToolsMetadataKey].(responsesToolBindings)
	return bindings
}

func (bindings responsesToolBindings) resolve(name string) (responsesToolBinding, string, bool, error) {
	if binding, ok := bindings[name]; ok {
		return binding, name, true, nil
	}
	var found responsesToolBinding
	var wireName string
	for wire, binding := range bindings {
		if binding.Name != name {
			continue
		}
		if wireName != "" {
			return responsesToolBinding{}, name, false, fmt.Errorf("%w: ambiguous tool name %q", transformer.ErrToolCallIntegrity, name)
		}
		found, wireName = binding, wire
	}
	if wireName == "" {
		return responsesToolBinding{}, name, false, nil
	}
	return found, wireName, true, nil
}

func (bindings responsesToolBindings) restore(call llm.ToolCall) (llm.ToolCall, error) {
	binding, _, ok, err := bindings.resolve(call.Function.Name)
	if err != nil {
		return call, err
	}
	if !ok {
		return call, nil
	}
	if !binding.Custom {
		call.Function.Name = binding.Name
		call.Function.Namespace = binding.Namespace
		if binding.Namespace == "collaboration" {
			switch binding.Name {
			case "spawn_agent", "send_message", "followup_task":
				// Chat arguments are plaintext. Codex requires an explicit
				// empty list to avoid wrapping the message as encrypted.
				call.Function.EncryptedFunctionArgs = []string{}
			}
		}
		return call, nil
	}
	var args map[string]json.RawMessage
	var input string
	if json.Unmarshal([]byte(call.Function.Arguments), &args) != nil ||
		len(args) != 1 || len(args["input"]) == 0 || string(args["input"]) == "null" ||
		json.Unmarshal(args["input"], &input) != nil {
		return call, fmt.Errorf("%w: custom tool %q requires a string input argument", transformer.ErrIncompleteToolCall, binding.Name)
	}
	if call.ID == "" {
		return call, fmt.Errorf("%w: custom tool %q is missing call id", transformer.ErrIncompleteToolCall, binding.Name)
	}
	call.Type = llm.ToolTypeResponsesCustomTool
	call.ResponseCustomToolCall = &llm.ResponseCustomToolCall{CallID: call.ID, Name: binding.Name, Namespace: binding.Namespace, Input: input}
	call.Function = llm.FunctionCall{}
	return call, nil
}

func (bindings responsesToolBindings) restoreResponse(resp *llm.Response) error {
	if len(bindings) == 0 || resp == nil {
		return nil
	}
	for i := range resp.Choices {
		for _, msg := range []*llm.Message{resp.Choices[i].Message, resp.Choices[i].Delta} {
			if msg == nil {
				continue
			}
			for j, call := range msg.ToolCalls {
				restored, err := bindings.restore(call)
				if err != nil {
					return err
				}
				msg.ToolCalls[j] = restored
			}
		}
	}
	return nil
}

// Only tool arguments wait for completion: text, reasoning and usage continue
// streaming. JSON string escapes must be decoded before emitting freeform input.
func restoreResponsesToolStream(source streams.Stream[*llm.Response], bindings responsesToolBindings) streams.Stream[*llm.Response] {
	if len(bindings) == 0 {
		return source
	}
	return &responsesToolStream{
		source:   source,
		bindings: bindings,
		pending:  map[int]map[int]*openAIStreamToolCall{},
	}
}

func (s *responsesToolStream) flushPendingOnDone(done *llm.Response) ([]*llm.Response, error) {
	choiceIndexes := make([]int, 0, len(s.pending))
	for choiceIndex := range s.pending {
		choiceIndexes = append(choiceIndexes, choiceIndex)
	}
	slices.Sort(choiceIndexes)

	finishReason := "tool_calls"
	choices := make([]llm.Choice, 0, len(choiceIndexes))
	for _, choiceIndex := range choiceIndexes {
		toolMap := s.pending[choiceIndex]
		if len(toolMap) == 0 {
			continue
		}
		toolIndexes := make([]int, 0, len(toolMap))
		for toolIndex := range toolMap {
			toolIndexes = append(toolIndexes, toolIndex)
		}
		slices.Sort(toolIndexes)

		restoredCalls := make([]llm.ToolCall, 0, len(toolIndexes))
		for _, toolIndex := range toolIndexes {
			call := *toolMap[toolIndex].accumulated
			if call.ID == "" {
				return nil, fmt.Errorf("%w: unfinished Chat tool call missing id", transformer.ErrIncompleteToolCall)
			}
			if err := transformer.ValidateFunctionCall(call.Function.Name, call.Function.Arguments); err != nil {
				return nil, err
			}
			restored, err := s.bindings.restore(call)
			if err != nil {
				return nil, err
			}
			restoredCalls = append(restoredCalls, restored)
		}
		choices = append(choices, llm.Choice{
			Index:        choiceIndex,
			Delta:        &llm.Message{Role: "assistant", ToolCalls: restoredCalls},
			FinishReason: &finishReason,
		})
	}
	clear(s.pending)
	if len(choices) == 0 {
		return []*llm.Response{done}, nil
	}

	synthetic := &llm.Response{
		ID:      s.lastID,
		Object:  "chat.completion.chunk",
		Created: s.lastCreated,
		Model:   s.lastModel,
		Choices: choices,
	}
	return []*llm.Response{synthetic, done}, nil
}

func (s *responsesToolStream) process(resp *llm.Response) ([]*llm.Response, error) {
	if resp == llm.DoneResponse || resp.Object == "[DONE]" {
		if len(s.pending) > 0 {
			return s.flushPendingOnDone(resp)
		}
		return []*llm.Response{resp}, nil
	}
	if resp.ID != "" {
		s.lastID = resp.ID
	}
	if resp.Model != "" {
		s.lastModel = resp.Model
	}
	if resp.Created != 0 {
		s.lastCreated = resp.Created
	}
	for i := range resp.Choices {
		choice := &resp.Choices[i]
		for _, msg := range []*llm.Message{choice.Delta, choice.Message} {
			if msg == nil {
				continue
			}
			for position, call := range msg.ToolCalls {
				if s.pending[choice.Index] == nil {
					s.pending[choice.Index] = map[int]*openAIStreamToolCall{}
				}
				if msg == choice.Message {
					// Full Chat snapshots omit index. Match a prior delta by
					// id, otherwise use the position within this snapshot.
					call.Index = position
					for index, state := range s.pending[choice.Index] {
						if call.ID != "" && state.accumulated.ID == call.ID {
							call.Index = index
							break
						}
					}
				}
				state := s.pending[choice.Index][call.Index]
				if state == nil {
					state = &openAIStreamToolCall{accumulated: &llm.ToolCall{Index: call.Index}}
					s.pending[choice.Index][call.Index] = state
				}
				if call.ID != "" {
					if state.accumulated.ID != "" && state.accumulated.ID != call.ID {
						return nil, fmt.Errorf("%w: Chat tool call changed id", transformer.ErrToolCallIntegrity)
					}
					state.accumulated.ID = call.ID
				}
				if msg == choice.Message {
					copy := call
					state.accumulated = &copy
				} else if _, err := mergeOpenAIToolCallDelta(state, call); err != nil {
					return nil, err
				}
			}
			msg.ToolCalls = nil
		}
		if choice.FinishReason == nil || len(s.pending[choice.Index]) == 0 {
			continue
		}
		msg := choice.Delta
		if msg == nil {
			msg = choice.Message
		}
		if msg == nil {
			msg = &llm.Message{Role: "assistant"}
			choice.Delta = msg
		}
		indexes := make([]int, 0, len(s.pending[choice.Index]))
		for index := range s.pending[choice.Index] {
			indexes = append(indexes, index)
		}
		slices.Sort(indexes)
		for _, index := range indexes {
			call := *s.pending[choice.Index][index].accumulated
			restored, err := s.bindings.restore(call)
			if err != nil {
				return nil, err
			}
			msg.ToolCalls = append(msg.ToolCalls, restored)
		}
		delete(s.pending, choice.Index)
	}
	return []*llm.Response{resp}, nil
}
