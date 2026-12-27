package responses

import (
	"encoding/json"
	"fmt"
	"strings"

	logger "nekocode/internal/logging"
	"nekocode/protocol"
	"nekocode/provider/types"
)

type streamEvent struct {
	types.ErrorEnvelope
	Type        string          `json:"type"`
	Delta       string          `json:"delta"`
	Text        string          `json:"text"`
	Arguments   string          `json:"arguments"`
	ItemID      string          `json:"item_id"`
	OutputIndex *int            `json:"output_index"`
	Item        json.RawMessage `json:"item"`
	Response    *wireResponse   `json:"response"`
}

type streamState struct {
	byItemID     map[string]int
	byOutIndex   map[int]int
	argStreamed  map[int]bool
	nextCallIdx  int
	textStreamed bool
	refused      bool
	completed    bool
	send         func(types.StreamToken) error
}

func newStreamState(send func(types.StreamToken) error) *streamState {
	return &streamState{
		byItemID:    make(map[string]int),
		byOutIndex:  make(map[int]int),
		argStreamed: make(map[int]bool),
		send:        send,
	}
}

func (s *streamState) lookupCallIndex(itemID string, outputIndex *int) (int, bool) {
	if itemID != "" {
		if idx, ok := s.byItemID[itemID]; ok {
			return idx, true
		}
	}
	if outputIndex != nil {
		if idx, ok := s.byOutIndex[*outputIndex]; ok {
			return idx, true
		}
	}
	return 0, false
}

func (s *streamState) registerCall(item wireOutputItem, outputIndex *int) (int, bool) {
	if idx, ok := s.lookupCallIndex(item.ID, outputIndex); ok {
		return idx, false
	}
	idx := s.nextCallIdx
	s.nextCallIdx++
	if item.ID != "" {
		s.byItemID[item.ID] = idx
	}
	if outputIndex != nil {
		s.byOutIndex[*outputIndex] = idx
	}
	return idx, true
}

func (s *streamState) consume(data string) error {
	var ev streamEvent
	raw := []byte(data)
	if err := json.Unmarshal(raw, &ev); err != nil {
		if providerErr := types.StreamError(data); providerErr != nil {
			return providerErr
		}
		if strings.HasPrefix(strings.TrimSpace(data), "{") {
			return fmt.Errorf("%w: malformed Responses API stream event", protocol.ErrIncompleteResponse)
		}
		logger.Log("openai-responses stream: ignored unparseable SSE payload (%d bytes)", len(data))
		return nil
	}
	if err := ev.ResponseError(raw); err != nil {
		return err
	}

	switch ev.Type {
	case "response.output_text.delta":
		if ev.Delta != "" {
			s.textStreamed = true
			return s.send(types.StreamToken{Content: ev.Delta})
		}
	case "response.output_text.done":
		if !s.textStreamed && ev.Text != "" {
			s.textStreamed = true
			return s.send(types.StreamToken{Content: ev.Text})
		}
	case "response.refusal.delta":
		s.refused = true
		return s.send(types.StreamToken{Refused: true})
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if ev.Delta != "" {
			return s.send(types.StreamToken{ReasoningContent: ev.Delta})
		}
	case "response.output_item.added":
		if len(ev.Item) == 0 {
			return nil
		}
		var item wireOutputItem
		if err := json.Unmarshal(ev.Item, &item); err != nil {
			return fmt.Errorf("%w: malformed output_item.added", protocol.ErrIncompleteResponse)
		}
		if item.Type == "function_call" {
			return s.emitFunctionCallAdded(item, ev.OutputIndex)
		}
	case "response.function_call_arguments.delta":
		idx, ok := s.lookupCallIndex(ev.ItemID, ev.OutputIndex)
		if !ok {
			return fmt.Errorf("%w: function_call_arguments.delta for unknown item", protocol.ErrIncompleteResponse)
		}
		if ev.Delta != "" {
			s.argStreamed[idx] = true
			return s.send(types.StreamToken{
				ToolCallDelta: &types.ToolCallDelta{Index: idx, Arguments: ev.Delta},
			})
		}
	case "response.function_call_arguments.done":
		idx, ok := s.lookupCallIndex(ev.ItemID, ev.OutputIndex)
		if !ok {
			return nil
		}
		if !s.argStreamed[idx] && ev.Arguments != "" {
			s.argStreamed[idx] = true
			return s.send(types.StreamToken{
				ToolCallDelta: &types.ToolCallDelta{Index: idx, Arguments: ev.Arguments},
			})
		}
	case "response.output_item.done":
		if len(ev.Item) == 0 {
			return nil
		}
		var item wireOutputItem
		if err := json.Unmarshal(ev.Item, &item); err != nil {
			return nil
		}
		switch item.Type {
		case "function_call":
			if idx, created := s.registerCall(item, ev.OutputIndex); created {
				callID := item.CallID
				if callID == "" {
					callID = item.ID
				}
				if item.Arguments != "" {
					s.argStreamed[idx] = true
				}
				return s.send(types.StreamToken{
					ToolCallDelta: &types.ToolCallDelta{
						Index:     idx,
						ID:        callID,
						Name:      item.Name,
						Arguments: item.Arguments,
					},
				})
			} else if !s.argStreamed[idx] && item.Arguments != "" {
				s.argStreamed[idx] = true
				return s.send(types.StreamToken{
					ToolCallDelta: &types.ToolCallDelta{Index: idx, Arguments: item.Arguments},
				})
			}
		case "message":
			for _, part := range item.Content {
				if part.Type == "refusal" && !s.refused {
					s.refused = true
					if err := s.send(types.StreamToken{Refused: true}); err != nil {
						return err
					}
				}
			}
		}
	case "response.completed":
		s.completed = true
		tok := types.StreamToken{
			FinishReason: "stop",
			Refused:      s.refused,
		}
		if s.nextCallIdx > 0 {
			tok.FinishReason = "tool_calls"
		}
		if ev.Response != nil && ev.Response.Usage != nil {
			u := normalizeUsage(ev.Response.Usage)
			tok.Usage = &u
		}
		if err := s.send(tok); err != nil {
			return err
		}
		return types.ErrStreamDone
	case "response.incomplete":
		s.completed = true
		var details *wireIncompleteDetails
		var usage *types.StreamUsage
		if ev.Response != nil {
			details = ev.Response.IncompleteDetails
			if ev.Response.Usage != nil {
				u := normalizeUsage(ev.Response.Usage)
				usage = &u
			}
		}
		tok := types.StreamToken{
			FinishReason: mapIncompleteReason(details),
			Refused:      s.refused,
			Usage:        usage,
		}
		if err := s.send(tok); err != nil {
			return err
		}
		return types.ErrStreamDone
	case "response.failed":
		if ev.Response != nil {
			return failedResponseError(ev.Response.Error, raw)
		}
		return fmt.Errorf("%w: response failed", protocol.ErrIncompleteResponse)
	case "error":
		if err := (types.ErrorEnvelope{Error: raw}).ResponseError(raw); err != nil {
			return err
		}
		return fmt.Errorf("%w: responses stream error: %s", protocol.ErrIncompleteResponse, data)
	}
	return nil
}

func (s *streamState) emitFunctionCallAdded(item wireOutputItem, outputIndex *int) error {
	idx, _ := s.registerCall(item, outputIndex)
	callID := item.CallID
	if callID == "" {
		callID = item.ID
	}
	if item.Arguments != "" {
		s.argStreamed[idx] = true
	}
	return s.send(types.StreamToken{
		ToolCallDelta: &types.ToolCallDelta{
			Index:     idx,
			ID:        callID,
			Name:      item.Name,
			Arguments: item.Arguments,
		},
	})
}
