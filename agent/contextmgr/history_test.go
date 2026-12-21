package contextmgr

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"nekocode/agent/contextmgr/token"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func newHistoryManager() *Manager {
	return New(Config{SystemPrompt: "test prompt"})
}

// The 4 MiB cut must land on a rune boundary: a split multi-byte rune would be
// re-serialized as U+FFFD and corrupt the transcript record.
func TestCapTranscriptContentCutsOnRuneBoundary(t *testing.T) {
	// Repeat a 3-byte rune so the limit cannot fall on a boundary by luck.
	head := strings.Repeat("世", transcriptContentLimit/3)
	// Pad to make the byte length straddle the limit inside a rune.
	content := head + "世世"
	if len(content) <= transcriptContentLimit {
		t.Fatalf("test content must exceed the limit: %d", len(content))
	}
	capped := capTranscriptContent(content)
	body := strings.TrimSuffix(capped, "\n... [transcript record capped at 4 MiB]")
	if !utf8.ValidString(body) {
		t.Fatalf("capped content is not valid UTF-8")
	}
	if len(body) >= len(content) {
		t.Fatalf("capped content was not truncated: %d", len(body))
	}
}

func TestAdd(t *testing.T) {
	m := newHistoryManager()
	m.Add("user", "hello")
	m.Add("assistant", "world")
	got := m.Snapshot().Messages
	if len(got) != 2 || got[0].Role != "user" || got[0].Content != "hello" || got[1].Role != "assistant" || got[1].Content != "world" {
		t.Fatalf("history = %+v", got)
	}
}

func TestAddAssistant(t *testing.T) {
	call := types.ToolCall{ID: "tc1", Type: "function", Function: types.FunctionCall{Name: "read", Arguments: `{"path":"main.go"}`}}
	for _, tc := range []struct {
		name string
		msg  types.Message
	}{
		{"response", types.Message{Content: "response text", ReasoningContent: "thinking...", ReasoningSignature: "sig"}},
		{"tool call", types.Message{Content: "let me check", ToolCalls: []types.ToolCall{call}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newHistoryManager()
			m.AddAssistant(tc.msg)
			got := m.Snapshot().Messages
			if len(got) != 1 {
				t.Fatalf("got %d messages, want 1", len(got))
			}
			msg := got[0]
			if msg.Role != "assistant" || msg.Content != tc.msg.Content || msg.ReasoningContent != tc.msg.ReasoningContent ||
				msg.ReasoningSignature != tc.msg.ReasoningSignature || !slices.Equal(msg.ToolCalls, tc.msg.ToolCalls) {
				t.Fatalf("stored assistant = %+v", msg)
			}
		})
	}
}

func TestAddToolResultsBatch(t *testing.T) {
	m := newHistoryManager()
	results := []ToolResultMsg{
		{Message: types.Message{Content: "result1", ToolCallID: "tc1"}, ToolName: "read"},
		{Message: types.Message{Content: "result2", ToolCallID: "tc2"}, ToolName: "grep"},
	}
	m.AddToolResultsBatch(results)
	got := m.Snapshot().Messages
	if len(got) != len(results) {
		t.Fatalf("got %d results, want %d", len(got), len(results))
	}
	for i, msg := range got {
		want := results[i].Message
		if msg.Role != "tool" || msg.ToolCallID != want.ToolCallID || msg.Content != want.Content {
			t.Errorf("result %d = %+v", i, msg)
		}
	}
}

func TestAddToolResult_NoToolCallID(t *testing.T) {
	m := newHistoryManager()
	m.AddToolResultsBatch([]ToolResultMsg{
		{Message: types.Message{Content: "orphan result", ToolCallID: ""}, ToolName: "unknown"},
	})
	if n := len(m.Snapshot().Messages); n != 1 {
		t.Errorf("len = %d, want 1", n)
	}
	if role := m.Snapshot().Messages[0].Role; role != "user" {
		t.Errorf("role = %q, want user", role)
	}
}

func TestTruncateTo(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int
		want  string
	}{
		{"prefix", 5, "abcde"}, {"negative", -1, ""}, {"beyond length", 100, "abcdefghij"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newHistoryManager()
			for _, ch := range "abcdefghij" {
				m.Add("user", string(ch))
			}
			m.TruncateTo(tc.limit)
			checkHistory(t, m, tc.want)
		})
	}
}

func TestRemoveMessages(t *testing.T) {
	for _, tc := range []struct {
		name       string
		start, end int
		want       string
	}{
		{"middle", 1, 2, "ade"}, {"beyond length", 0, 10, "abcde"}, {"reversed", 3, 1, "abcde"}, {"negative", -1, 0, "abcde"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newHistoryManager()
			for _, ch := range "abcde" {
				m.Add("user", string(ch))
			}
			m.RemoveMessages(tc.start, tc.end)
			checkHistory(t, m, tc.want)
		})
	}
}

func checkHistory(t *testing.T, m *Manager, want string) {
	t.Helper()
	got := m.Snapshot().Messages
	if len(got) != len(want) {
		t.Fatalf("got %d messages, want %d", len(got), len(want))
	}
	for i, ch := range want {
		if got[i].Content != string(ch) {
			t.Fatalf("message %d = %q, want %q", i, got[i].Content, ch)
		}
	}
}

func TestClear(t *testing.T) {
	m := newHistoryManager()
	m.Add("user", "hello")
	m.Add("assistant", "world")
	m.state.ctx.Archive = "old summary"
	m.state.ctx.Hints = "old hints"
	m.Reset()
	snapshot := m.Snapshot()
	if n := len(snapshot.Messages); n != 0 {
		t.Errorf("after Clear: len = %d, want 0", n)
	}
	if snapshot.Archive != "" || snapshot.Hints != "" || snapshot.Tracker != (token.State{}) {
		t.Fatalf("Clear retained conversation state: %#v", snapshot)
	}
}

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

func TestRoleHistoryPreservesStructuredExecutionFactsWithoutLeakingText(t *testing.T) {
	m := New(Config{})
	actor := types.MessageActor{RoleIdentity: types.RoleIdentity{ID: "project/a", Revision: "one"}, RunID: "run-a"}
	m.SetRole(actor, nil)
	m.AddAssistant(types.Message{ToolCalls: []types.ToolCall{
		{ID: "bg", Function: types.FunctionCall{Name: "shell", Arguments: `{"command":"private secret"}`}},
		{ID: "proc", Function: types.FunctionCall{Name: "process"}},
		{ID: "sub", Function: types.FunctionCall{Name: "task"}},
	}})
	exec := protocol.ExecutionIdentity{RunID: actor.RunID}
	m.AddToolResultsBatch([]ToolResultMsg{
		{Message: types.Message{
			ToolCallID: "bg", Content: "private stdout",
			ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{
				{ID: "r1", CallID: "bg", Execution: exec, Tool: "shell", Status: "unknown", Process: protocol.ProcessObservation{State: "running", Task: "process_4"}},
			}},
		}},
		{Message: types.Message{
			ToolCallID: "proc", Content: "private stderr", IsError: true,
			ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{
				{ID: "r2", CallID: "proc", Execution: exec, Tool: "process", Status: "error", ErrorKind: "nonzero_exit", Process: protocol.ProcessObservation{State: "exited", Task: "process_4", ExitCode: 1, ExitCodeKnown: true}},
			}},
		}},
		{Message: types.Message{
			ToolCallID: "sub", Content: "private handoff", IsError: true,
			ToolEvidence: protocol.ToolEvidence{
				Schema: 1,
				Task:   protocol.TaskObservation{ID: "child-1", AttemptSeq: 2, Status: "partial", Isolation: "snapshot"},
				Executions: []protocol.ExecutionReceipt{
					{ID: "r3", CallID: "sub", Execution: exec, Tool: "task", Status: "success"},
				},
			},
		}},
	})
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
	if f := facts[0]; f.Status != "running" || f.ProcessState != "running" || f.TaskHandle != "process_4" || f.ExitCode != nil {
		t.Errorf("running shell launch: %+v", f)
	}
	if f := facts[1]; f.Status != "error" || f.ErrorKind != "nonzero_exit" || f.ProcessState != "exited" || f.TaskHandle != "process_4" || f.ExitCode == nil || *f.ExitCode != 1 {
		t.Errorf("exited process: %+v", f)
	}
	if f := facts[2]; f.SubtaskID != "child-1" || f.SubtaskAttempt != 2 || f.SubtaskStatus != "partial" || f.SubtaskIsolation != "snapshot" {
		t.Errorf("subtask observation: %+v", f)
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
