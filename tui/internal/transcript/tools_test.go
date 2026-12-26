package transcript

import (
	"slices"
	"testing"

	"nekocode/protocol"
	"nekocode/runtime/api"
)

func TestToolIndexPreservesOrderAndLatestArguments(t *testing.T) {
	records := []api.SubagentRecord{
		{ContextOnly: true, ToolCalls: []api.SubagentToolCall{
			{ID: "a", Name: "read", Arguments: "preview"},
			{ID: "b", Name: "shell"},
			{ID: "submit", Name: protocol.SubmitResultTool},
			{Name: "read"},
		}},
		{Sequence: 9, ToolCalls: []api.SubagentToolCall{{ID: "a", Name: "read", Arguments: "saved"}}},
	}
	index := IndexTools(records, 8, nil)
	if !slices.Equal(index.Order, []string{"a", "b"}) {
		t.Fatalf("display order: %v", index.Order)
	}
	if a := index.ByID["a"]; a.Sequence != 9 || a.Call.Arguments != "saved" {
		t.Fatalf("saved arguments: %+v", a)
	}
	if b := index.ByID["b"]; b.Sequence != 7 {
		t.Fatalf("context-only upper bound: %d", b.Sequence)
	}
}

func TestToolIndexEmptyPageResultWins(t *testing.T) {
	cached := map[string]api.SubagentRecord{
		"a": {ToolCallID: "a", OutputPath: "old"},
		"b": {ToolCallID: "b", OutputPath: "saved"},
	}
	records := []api.SubagentRecord{{Sequence: 5, ToolCallID: "a"}}
	index := IndexTools(records, 0, cached)
	if result := index.ByID["a"].Result; result == nil || result.Sequence != 5 || result.OutputPath != "" {
		t.Fatalf("empty page result lost: %+v", result)
	}
	if result := index.ByID["b"].Result; result == nil || result.OutputPath != "saved" {
		t.Fatalf("cross-page result lost: %+v", result)
	}
}
