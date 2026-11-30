package contextmgr

import (
	"encoding/json"
	"strings"
	"testing"

	"nekocode/bot/provider/types"
	"nekocode/protocol"
)

func TestCrossRoleJournalProjection(t *testing.T) {
	a := types.MessageActor{RoleIdentity: types.RoleIdentity{ID: "project/a", Revision: "one"}, RunID: "turn-1"}
	b := types.MessageActor{RoleIdentity: types.RoleIdentity{ID: "project/b", Revision: "two"}, RunID: "turn-2"}
	statement := types.Message{Role: "assistant", Content: "Original second option", ReasoningContent: "private-chain"}
	if got := ConversationExcerpt(statement, 1); got != "" {
		t.Fatalf("unattributed assistant excerpt = %q", got)
	}
	statement.Actor = a
	call := types.Message{Role: "assistant", Actor: a, ToolCalls: []types.ToolCall{{ID: "duplicate", Function: types.FunctionCall{Name: "lookup", Arguments: "private-query"}}}}
	result := types.Message{Role: "tool", Actor: a, ToolCallID: "duplicate", Content: "private-output", ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: "old-receipt", CallID: "duplicate", Execution: protocol.ExecutionIdentity{RunID: a.RunID}, Tool: "lookup", Status: "success"}}}}
	history := NewRoleHistory(6000)
	foreignResult := result
	foreignResult.Actor = b
	for _, msg := range []types.Message{
		statement, call, foreignResult,
		{Role: "user", Content: "Please continue.", Source: "user"},
		call, result,
		{Role: "user", Source: types.MessageSourceSkillWorkflow, Content: "private-skill"},
		{Role: "user", Content: "<skill>private-legacy</skill>"},
	} {
		if err := history.AddForRole(msg, types.RoleIdentity{}); err != nil {
			t.Fatal(err)
		}
	}
	mgr := New(Config{})
	mgr.Restore(ManagerSnapshot{Memory: "private-old-memory", Archive: "private-archive", Messages: []types.Message{call}, Transcript: []types.Message{statement, call, result}})
	if !mgr.NeedsHistoryRepair(a.RoleIdentity) {
		t.Fatal("unfinished batch accepted")
	}
	mgr.SetRole(b, history)
	data, _ := json.Marshal(mgr.BuildRequest(ModelRequest{}))
	projected := string(data)
	for _, want := range []string{"Original second option", "outcome_unknown", "old-receipt", "Please continue."} {
		if !strings.Contains(projected, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, secret := range []string{"private-chain", "private-query", "private-output", "private-skill", "private-legacy", "private-archive", "private-old-memory"} {
		if strings.Contains(projected, secret) {
			t.Errorf("leaked %s", secret)
		}
	}
	if strings.Count(projected, "old-receipt") != 1 || ConversationExcerpt(result, 3) != "" {
		t.Fatal("receipt pairing or conversation visibility incorrect")
	}
	if raw := mgr.Snapshot().Transcript; len(raw) != 3 || raw[2].Content != "private-output" {
		t.Fatal("raw journal changed")
	}
}

func TestRoleHistoryRetainsPublicToolPreamble(t *testing.T) {
	actor := types.MessageActor{RoleIdentity: types.RoleIdentity{ID: "project/a", Revision: "one"}, RunID: "turn"}
	msg := types.Message{Role: "assistant", Actor: actor, Content: "Choose A or B.", ReasoningContent: "private-thought",
		ToolCalls: []types.ToolCall{{ID: "call", Function: types.FunctionCall{Name: "lookup", Arguments: "private-args"}}}}
	h := NewRoleHistory(4096)
	if err := h.AddForRole(msg, types.RoleIdentity{ID: "project/b", Revision: "two"}); err != nil {
		t.Fatal(err)
	}
	h.finishBatch()
	if len(h.messages) != 2 || !strings.Contains(h.messages[1].Content, "outcome_unknown") {
		t.Fatalf("missing statement or tool status: %+v", h.messages)
	}
	for _, text := range []string{h.messages[0].Content, ConversationExcerpt(msg, 1)} {
		if !strings.Contains(text, msg.Content) || strings.Contains(text, "private-") {
			t.Fatalf("unexpected public excerpt: %s", text)
		}
	}
}

func TestRoleProjectionPreservesUserAttachmentExamples(t *testing.T) {
	example := "Preserve this example.\n\n<image_attachments>\n{\"kind\":\"nekocode.image_attachments\",\"version\":1}\n</image_attachments>"
	visible := example + "\n[Image #1]\n"
	for _, input := range []struct{ saved, want string }{
		{example, example},
		{protocol.InputWithImageAttachments(visible, []protocol.ImageAttachment{{Label: "[Image #1]", Path: "/local/session/private.png"}}, false), visible},
	} {
		if got := ConversationExcerpt(types.Message{Role: "user", Source: "user", Content: input.saved}, 1); got != input.want {
			t.Fatalf("unexpected visible text %q", got)
		}
	}
}

func TestRoleHandoffKeepsInterleavedToolReceipts(t *testing.T) {
	m := New(Config{})
	actor := types.MessageActor{RoleIdentity: types.RoleIdentity{ID: "project/a", Revision: "one"}, RunID: "turn"}
	m.SetRole(actor, nil)
	m.AddAssistant(types.Message{ToolCalls: []types.ToolCall{
		{ID: "first", Function: types.FunctionCall{Name: "capability"}},
		{ID: "second", Function: types.FunctionCall{Name: "read"}},
		{ID: "third", Function: types.FunctionCall{Name: "read"}},
	}})
	execution := protocol.ExecutionIdentity{RunID: actor.RunID}
	m.AddToolResultsBatch([]ToolResultMsg{{Message: types.Message{
		ToolCallID: "first", Content: "private reason", IsError: true,
		NonExecution: protocol.ToolNonExecution{Schema: 1, Execution: execution, ID: "blocked", CallID: "first", Tool: "mcp__user/docs__lookup"},
	}}})
	m.Add("user", "private notice", types.MessageSourceRuntimeEvent)
	m.AddToolResultsBatch([]ToolResultMsg{{Message: types.Message{
		ToolCallID: "second", Content: "private output",
		ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{
			{ID: "completed", CallID: "second", Execution: execution, Tool: "read", Status: "success"},
		}},
	}}, {Message: types.Message{
		ToolCallID: "third", NonExecution: protocol.ToolNonExecution{Schema: 1, Execution: execution, CallID: "third", Tool: "read"},
	}}})
	h := NewRoleHistory(6000)
	for _, msg := range m.Snapshot().Transcript {
		if err := h.AddForRole(msg, types.RoleIdentity{}); err != nil {
			t.Fatal(err)
		}
	}
	m.SetRole(types.MessageActor{RoleIdentity: types.RoleIdentity{ID: "project/b"}}, h)
	var facts []historyFact
	for _, msg := range m.Snapshot().Messages {
		var entry struct {
			Fact historyFact `json:"context_data"`
		}
		if err := json.Unmarshal([]byte(msg.Content), &entry); err != nil || strings.Contains(msg.Content, "private") {
			t.Fatalf("unexpected handoff message: %s (%v)", msg.Content, err)
		}
		facts = append(facts, entry.Fact)
	}
	if len(facts) != 3 {
		t.Fatalf("got %d facts: %+v", len(facts), facts)
	}
	if f := facts[0]; f.Tool != "mcp__user/docs__lookup" || f.Receipt != "blocked" || f.Status != "not_executed" {
		t.Errorf("blocked MCP target: %+v", f)
	}
	if f := facts[1]; f.CallID != "second" || f.Receipt != "completed" || f.Status != "success" || f.Sequence != 4 {
		t.Errorf("completed call after notice: %+v", f)
	}
	if f := facts[2]; f.CallID != "third" || f.Status != "outcome_unknown" || f.Receipt != "" {
		t.Errorf("missing receipt: %+v", f)
	}
}

func TestSameRoleToolHistoryRepairKeepsTodos(t *testing.T) {
	m := New(Config{})
	actor := types.MessageActor{RoleIdentity: types.RoleIdentity{ID: "planner", Revision: "one"}}
	m.SetRole(actor, nil)
	m.SelectTodoGroup("one")
	m.SetTodos([]protocol.TodoItem{{Content: "Finish the outline", Status: "pending"}})
	m.SetRole(actor, NewRoleHistory(4096))
	if snap := m.Snapshot(); len(snap.Todos) != 1 || snap.TodoGroup != "one" || len(snap.TodoPlans["one"]) != 1 {
		t.Fatal("same-role repair discarded the plan")
	}
	m.Reset()
	if snap := m.Snapshot(); len(snap.RoleTodos) != 0 || len(snap.TodoPlans) != 0 {
		t.Fatal("new conversation retained plan state")
	}
}
