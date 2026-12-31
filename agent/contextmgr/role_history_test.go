package contextmgr

import (
	"fmt"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/provider/types"
)

func TestRoleHistoryBoundsToolReceiptsAndPreservesDialogue(t *testing.T) {
	actor := types.MessageActor{
		RoleIdentity: types.RoleIdentity{ID: "builtin/default", Revision: "rev-old"},
		RunID:        "run_1",
	}
	h := NewRoleHistory(1_048_576)
	if h.limit > maxRoleHistoryBytes {
		t.Fatalf("role history limit = %d, want <= %d", h.limit, maxRoleHistoryBytes)
	}
	if err := h.AddForRole(types.Message{Role: "user", Source: "user", Content: "initial request"}, types.RoleIdentity{}); err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		callID := fmt.Sprintf("call_%d", i)
		if err := h.AddForRole(types.Message{
			Role:      "assistant",
			Actor:     actor,
			ToolCalls: []types.ToolCall{{ID: callID, Function: types.FunctionCall{Name: "shell"}}},
		}, types.RoleIdentity{}); err != nil {
			t.Fatal(err)
		}
		if err := h.AddForRole(types.Message{
			Role:       "tool",
			Actor:      actor,
			ToolCallID: callID,
			ToolEvidence: protocol.ToolEvidence{
				Schema: 1,
				Executions: []protocol.ExecutionReceipt{{
					ID:        fmt.Sprintf("rcpt_%d", i),
					CallID:    callID,
					Tool:      "shell",
					Status:    "succeeded",
					Execution: protocol.ExecutionIdentity{RunID: actor.RunID},
				}},
			},
		}, types.RoleIdentity{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.AddForRole(types.Message{Role: "assistant", Actor: actor, Content: "final summary of work"}, types.RoleIdentity{}); err != nil {
		t.Fatal(err)
	}
	h.finishBatch()

	var toolFacts int
	var hasInitialUser, hasFinalSummary, hasLatestTool, hasOldestTool bool
	for _, msg := range h.messages {
		if isHistoricalToolStub(msg) {
			toolFacts++
			if strings.Contains(msg.Content, `"call_299"`) {
				hasLatestTool = true
			}
			if strings.Contains(msg.Content, `"call_0"`) {
				hasOldestTool = true
			}
		}
		if msg.Role == "user" && msg.Source == "user" && msg.Content == "initial request" {
			hasInitialUser = true
		}
		if strings.Contains(msg.Content, "final summary of work") {
			hasFinalSummary = true
		}
	}
	if toolFacts != maxRoleHistoryToolFacts {
		t.Fatalf("retained historical_tool count = %d, want %d", toolFacts, maxRoleHistoryToolFacts)
	}
	if !hasLatestTool || hasOldestTool {
		t.Fatalf("expected newest tool kept and oldest evicted: latest=%v oldest=%v", hasLatestTool, hasOldestTool)
	}
	if !hasInitialUser || !hasFinalSummary {
		t.Fatalf("dialogue lost during tool receipt eviction: initial=%v final=%v", hasInitialUser, hasFinalSummary)
	}
}

func TestWorkingSetPrunesExcessHistoricalToolStubs(t *testing.T) {
	m := New(Config{ContextWindow: 100_000})
	m.state.ctx.Messages = append(m.state.ctx.Messages,
		types.Message{Role: "user", Source: "user", Content: "keep my request"},
		types.Message{Role: "user", Source: types.MessageSourceRoleHistory, Content: `{"context_data":{"kind":"historical_assistant_statement","content":"keep my statement"}}`},
	)
	for i := range 60 {
		m.state.ctx.Messages = append(m.state.ctx.Messages, types.Message{
			Role:    "user",
			Source:  types.MessageSourceRoleHistory,
			Content: fmt.Sprintf(`{"context_data":{"kind":"historical_tool","sequence":%d,"call_id":"call_%d","tool":"shell","status":"succeeded","receipt_id":"rcpt_%d"}}`, i, i, i),
		})
	}
	before := m.totalTokenEstimate()
	if !m.checkpointWorkingSet(100) {
		t.Fatal("expected working set to prune excess historical_tool stubs")
	}
	after := m.totalTokenEstimate()
	if after >= before {
		t.Fatalf("working set did not reduce token estimate: before=%d after=%d", before, after)
	}
	var remainingTools int
	var keptUser, keptStatement, keptNewest bool
	for _, msg := range m.state.ctx.Messages {
		if isHistoricalToolStub(msg) {
			remainingTools++
			if strings.Contains(msg.Content, `"call_59"`) {
				keptNewest = true
			}
		}
		if msg.Source == "user" && msg.Content == "keep my request" {
			keptUser = true
		}
		if strings.Contains(msg.Content, "keep my statement") {
			keptStatement = true
		}
	}
	if remainingTools != workingSetRecentHistoricalTools {
		t.Fatalf("remaining historical_tool stubs = %d, want %d", remainingTools, workingSetRecentHistoricalTools)
	}
	if !keptUser || !keptStatement || !keptNewest {
		t.Fatalf("working set dropped protected entries: user=%v stmt=%v newest=%v", keptUser, keptStatement, keptNewest)
	}
}
