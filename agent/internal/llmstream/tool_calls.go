package llmstream

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"nekocode/internal/jsonutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

type toolArgumentsError struct{}

func (toolArgumentsError) Error() string {
	return protocol.ErrIncompleteResponse.Error() + ": invalid tool arguments"
}
func (toolArgumentsError) Unwrap() error         { return protocol.ErrIncompleteResponse }
func (toolArgumentsError) ErrorCategory() string { return "invalid tool call arguments" }

// ErrToolArguments identifies a rejected batch before any dispatch.
var ErrToolArguments error = toolArgumentsError{}

// SingleCallArgumentsError identifies the intended tool without exposing
// malformed arguments or treating an unexecuted mixed batch as a handoff.
type SingleCallArgumentsError struct {
	Name  string
	cause error
}

func (e *SingleCallArgumentsError) Error() string         { return e.cause.Error() }
func (e *SingleCallArgumentsError) Unwrap() error         { return e.cause }
func (e *SingleCallArgumentsError) ErrorCategory() string { return "invalid tool call arguments" }

// addToolDelta returns the name only on its first appearance so repeated
// headers never inflate the live token estimate.
func (s *StreamResult) addToolDelta(delta *types.ToolCallDelta) (string, error) {
	idx := delta.Index
	if idx < 0 {
		return "", fmt.Errorf("%w: invalid tool call index", protocol.ErrIncompleteResponse)
	}
	if s.TcAccum == nil {
		s.TcAccum = make(map[int]*ToolAccum)
	}
	acc := s.TcAccum[idx]
	if acc == nil {
		acc = &ToolAccum{}
		s.TcAccum[idx] = acc
	}
	if acc.ID != "" && delta.ID != "" && acc.ID != delta.ID {
		return "", fmt.Errorf("%w: tool call %d changed ID", protocol.ErrIncompleteResponse, idx)
	}
	if acc.Name != "" && delta.Name != "" && acc.Name != delta.Name {
		return "", fmt.Errorf("%w: tool call %d changed name", protocol.ErrIncompleteResponse, idx)
	}
	if acc.ID == "" {
		acc.ID = delta.ID
	}
	acc.Args.WriteString(delta.Arguments)
	if acc.Name != "" {
		return "", nil
	}
	acc.Name = delta.Name
	return acc.Name, nil
}

// CollectToolCalls converts accumulated tool call deltas into ToolCallItems.
func (s *StreamResult) CollectToolCalls() ([]core.ToolCallItem, error) {
	if len(s.TcAccum) == 0 {
		return nil, nil
	}
	indices := slices.Sorted(maps.Keys(s.TcAccum))
	seenIDs := make(map[string]bool, len(indices))
	items := make([]core.ToolCallItem, 0, len(indices))
	for _, idx := range indices {
		acc := s.TcAccum[idx]
		if acc == nil {
			return nil, fmt.Errorf("%w: missing tool call at index %d", protocol.ErrIncompleteResponse, idx)
		}
		if strings.TrimSpace(acc.ID) == "" || strings.TrimSpace(acc.Name) == "" {
			return nil, fmt.Errorf("%w: tool call %d requires an ID and name", protocol.ErrIncompleteResponse, idx)
		}
		if seenIDs[acc.ID] {
			return nil, fmt.Errorf("%w: duplicate tool call ID at index %d", protocol.ErrIncompleteResponse, idx)
		}
		seenIDs[acc.ID] = true
		args, ok := toolArguments(acc.Args.String())
		if !ok {
			// Never echo model-supplied keys or values in diagnostics.
			err := fmt.Errorf("%w: tool call %d arguments must be a JSON object with unique keys", ErrToolArguments, idx)
			if len(indices) == 1 {
				return nil, &SingleCallArgumentsError{Name: acc.Name, cause: err}
			}
			return nil, err
		}
		items = append(items, core.ToolCallItem{ID: acc.ID, Name: acc.Name, Args: args})
	}
	return items, nil
}

// ToLLMToolCalls converts ToolCallItems to the LLM types.ToolCall format.
func ToLLMToolCalls(calls []core.ToolCallItem) []types.ToolCall {
	out := make([]types.ToolCall, len(calls))
	for i, c := range calls {
		args, _ := json.Marshal(c.Args)
		out[i] = types.ToolCall{
			ID:       c.ID,
			Type:     "function",
			Function: types.FunctionCall{Name: c.Name, Arguments: string(args)},
		}
	}
	return out
}

// Reject ambiguous fields before decoding into a map. Preserve the exact
// numeric literals used by providers for identifiers and other tool inputs.
func toolArguments(raw string) (map[string]any, bool) {
	if jsonutil.Validate([]byte(raw), nil) != nil {
		return nil, false
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var args map[string]any
	if err := decoder.Decode(&args); err != nil || args == nil {
		return nil, false
	}
	return args, true
}
