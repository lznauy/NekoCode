package anthropic

import (
	"encoding/json"
	"fmt"
	"strings"

	logger "nekocode/internal/logging"
	textutil "nekocode/internal/text"
	"nekocode/protocol"
	"nekocode/provider/types"
)

type activeBlock struct {
	data         string
	textBytes    int
	kind         string
	id           string
	name         string
	initial      json.RawMessage
	hasArguments bool
	thinking     strings.Builder
	signature    string
}

// A nil entry reserves the index of a closed block. Replay follows arrival
// order, which can differ from the numeric order of block indices.
type streamState struct {
	blocks     map[int]*activeBlock
	ordered    []*activeBlock
	decoder    textutil.AssistantTextDecoder
	lastText   *activeBlock
	stopReason string
	send       func(types.StreamToken) error
}

func (s *streamState) event(data string) error {
	var event sseEvent
	raw := []byte(data)
	if err := json.Unmarshal(raw, &event); err != nil {
		if providerErr := types.StreamError(data); providerErr != nil {
			return providerErr
		}
		if strings.HasPrefix(strings.TrimSpace(data), "{") {
			return fmt.Errorf("%w: malformed Anthropic stream event", protocol.ErrIncompleteResponse)
		}
		// Keep-alives and non-event payloads are ignored, but leave a
		// diagnosis trail: a stream of only such payloads yields an
		// empty response with no other error.
		logger.Log("anthropic stream: ignored unparseable SSE payload (%d bytes)", len(data))
		return nil
	}
	if err := event.ResponseError(raw); err != nil {
		return err
	}

	// Legacy text-only streams can omit block events and their index.
	index := 0
	if event.Index != nil {
		index = *event.Index
		if index < 0 {
			return fmt.Errorf("%w: negative content block index", protocol.ErrIncompleteResponse)
		}
	} else if event.Type == "content_block_start" || event.Type == "content_block_stop" || (len(s.blocks) != 0 && event.Type == "content_block_delta") {
		return fmt.Errorf("%w: %s requires a content block index", protocol.ErrIncompleteResponse, event.Type)
	}
	if s.stopReason != "" {
		switch event.Type {
		case "message_start", "content_block_start", "content_block_delta", "content_block_stop":
			return fmt.Errorf("%w: provider sent %s after stop_reason", protocol.ErrIncompleteResponse, event.Type)
		}
	}
	switch event.Type {
	case "message_stop":
		return types.ErrStreamDone
	case "message_start":
		usage := event.Message.Usage
		if usage.InputTokens > 0 || usage.CacheCreationInputTokens != nil || usage.CacheReadInputTokens != nil {
			u := normalizeUsage(usage)
			return s.send(types.StreamToken{Usage: &u})
		}
	case "content_block_start":
		return s.start(index, event.ContentBlock)
	case "content_block_delta":
		return s.delta(index, event.Delta)
	case "content_block_stop":
		return s.closeBlock(index)
	case "message_delta":
		return s.messageDelta(event)
	}
	return nil
}

func (s *streamState) start(index int, raw json.RawMessage) error {
	var cb contentBlock
	if err := json.Unmarshal(raw, &cb); err != nil || cb.Type == "" {
		return fmt.Errorf("%w: malformed content block at index %d", protocol.ErrIncompleteResponse, index)
	}
	if _, seen := s.blocks[index]; seen {
		return fmt.Errorf("%w: content block %d started twice", protocol.ErrIncompleteResponse, index)
	}
	block := &activeBlock{kind: cb.Type, id: cb.ID, name: cb.Name, initial: cb.Input, data: cb.Data}
	s.blocks[index] = block
	s.ordered = append(s.ordered, block)
	switch cb.Type {
	case "text":
		if cb.Text != "" {
			return s.content(block, types.StreamToken{Content: cb.Text})
		}
	case "thinking":
		if cb.Thinking != nil && *cb.Thinking != "" {
			if err := s.content(block, types.StreamToken{ReasoningContent: *cb.Thinking}); err != nil {
				return err
			}
		}
		if cb.Signature != "" {
			return s.content(block, types.StreamToken{ReasoningSignature: cb.Signature})
		}
	}
	return nil
}

// Initial content and subsequent deltas contribute to the same replay block.
func (s *streamState) content(block *activeBlock, token types.StreamToken) error {
	if block != nil {
		switch block.kind {
		case "text":
			if token.Content != "" {
				s.lastText = block
				block.textBytes += len(s.decoder.Decode(token.Content))
			}
		case "thinking":
			block.thinking.WriteString(token.ReasoningContent)
			if token.ReasoningSignature != "" {
				block.signature = token.ReasoningSignature
			}
		}
	}
	return s.send(token)
}

func (s *streamState) delta(index int, raw json.RawMessage) error {
	var delta contentDelta
	if err := json.Unmarshal(raw, &delta); err != nil || delta.Type == "" {
		return fmt.Errorf("%w: malformed content delta at index %d", protocol.ErrIncompleteResponse, index)
	}
	block := s.blocks[index]
	var token types.StreamToken
	var expectedKind string
	switch delta.Type {
	case "text_delta":
		expectedKind = "text"
		if delta.Text == nil {
			return fmt.Errorf("%w: text_delta requires a string", protocol.ErrIncompleteResponse)
		}
		token.Content = *delta.Text
	case "thinking_delta":
		expectedKind = "thinking"
		token.ReasoningContent = delta.Thinking
	case "signature_delta":
		expectedKind = "thinking"
		token.ReasoningSignature = delta.Signature
	case "input_json_delta":
		return s.arguments(index, block, delta.PartialJSON)
	default:
		return nil
	}
	// Some compatible providers send bare text deltas without block events.
	if len(s.blocks) != 0 && (block == nil || block.kind != expectedKind) {
		return fmt.Errorf("%w: %s has no open %s block at index %d", protocol.ErrIncompleteResponse, delta.Type, expectedKind, index)
	}

	return s.content(block, token)
}

func (s *streamState) arguments(index int, block *activeBlock, fragment *string) error {
	if fragment == nil {
		return fmt.Errorf("%w: tool argument fragment must be a string at index %d", protocol.ErrIncompleteResponse, index)
	}
	if block != nil && block.kind == "server_tool_use" {
		return nil
	}
	if block == nil || block.kind != "tool_use" {
		return fmt.Errorf("%w: tool arguments have no open tool block at index %d", protocol.ErrIncompleteResponse, index)
	}
	if *fragment == "" {
		return nil
	}
	if !block.hasArguments && len(block.initial) != 0 {
		var initial map[string]json.RawMessage
		if err := json.Unmarshal(block.initial, &initial); err != nil || initial == nil || len(initial) != 0 {
			return fmt.Errorf("%w: tool block %d has both initial input and streamed arguments", protocol.ErrIncompleteResponse, index)
		}
	}

	block.hasArguments = true
	return s.tool(index, block, *fragment)
}

func (s *streamState) tool(index int, block *activeBlock, input string) error {
	return s.send(types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: index, ID: block.id, Name: block.name, Arguments: input}})
}

func (s *streamState) closeBlock(index int) error {
	acc := s.blocks[index]
	if acc == nil {
		return fmt.Errorf("%w: content block %d closed without an open block", protocol.ErrIncompleteResponse, index)
	}
	// Keep closed indices reserved for the rest of this message.
	s.blocks[index] = nil
	if acc.kind == "tool_use" && !acc.hasArguments {
		input := string(acc.initial)
		if input == "" {
			input = "{}"
		}

		return s.tool(index, acc, input)
	}
	return nil
}

func (s *streamState) messageDelta(event sseEvent) error {
	var delta struct {
		StopReason string `json:"stop_reason"`
	}
	if len(event.Delta) != 0 {
		if err := json.Unmarshal(event.Delta, &delta); err != nil {
			return fmt.Errorf("%w: malformed message delta", protocol.ErrIncompleteResponse)
		}
	}
	if delta.StopReason != "" {
		if s.stopReason != "" && s.stopReason != delta.StopReason {
			return fmt.Errorf("%w: provider changed stop_reason", protocol.ErrIncompleteResponse)
		}
		s.stopReason = delta.StopReason
	}
	token := types.StreamToken{FinishReason: delta.StopReason}
	if event.Usage != nil && event.Usage.OutputTokens > 0 {
		token.Usage = &types.StreamUsage{CompletionTokens: event.Usage.OutputTokens}
	}
	if token.FinishReason != "" || token.Usage != nil {
		return s.send(token)
	}

	return nil
}

func (s *streamState) finish() error {
	for _, block := range s.blocks {
		if block != nil {
			return fmt.Errorf("%w: response ended with an open content block", protocol.ErrIncompleteResponse)
		}
	}
	if s.lastText != nil {
		s.lastText.textBytes += len(s.decoder.Finish())
	}
	var signed []types.SignedThinkingBlock
	var layout []types.ReplayBlock
	for _, block := range s.ordered {
		slot := types.ReplayBlock{Type: block.kind}
		switch block.kind {
		case "text":
			slot.TextBytes = block.textBytes
		case "tool_use":
			slot.ToolCallID = block.id
		case "redacted_thinking":
			slot.Data = block.data
		case "thinking":
			if block.signature == "" {
				continue
			}
			signed = append(signed, types.SignedThinkingBlock{Text: block.thinking.String(), Signature: block.signature})
		default:
			continue
		}
		layout = append(layout, slot)
	}
	if len(layout) > 0 {
		return s.send(types.StreamToken{SignedThinking: signed, ReplayBlocks: layout})
	}

	return nil
}
