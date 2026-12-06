package standard

import (
	"testing"

	controlruntime "nekocode/runtime"

	ctxmgr "nekocode/bot/contextmgr"
	"nekocode/bot/provider/types"
	"nekocode/bot/session"
	"nekocode/protocol"
)

func TestConvertSubagentAttemptPreservesSummary(t *testing.T) {
	want := protocol.RunSummary{StepCount: 3, StopReason: "step_limit"}
	got := convertSubagentAttempt(session.SubagentAttempt{ID: "attempt", Seq: 2, SubagentAttemptUsage: session.SubagentAttemptUsage{Summary: want}})
	if got.ID != "attempt" || got.Seq != 2 || got.Summary != want {
		t.Fatalf("attempt=%+v", got)
	}
}

func TestSubagentHistoryKeepsReadToolAndMarksContextHeader(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := session.OpenSubagent("parent", "child", "/workspace", false)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	if err := child.Begin("explore", "inspect", nil, "检查认证"); err != nil {
		t.Fatal(err)
	}
	messages := []types.Message{
		{Role: "user", Content: "inspect"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "read-1", Function: types.FunctionCall{Name: "read", Arguments: `{"path":"a.go"}`}}}},
		{Role: "tool", ToolCallID: "read-1", Content: "permission denied", IsError: true},
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{Messages: messages, Transcript: messages}, "completed", "done", session.SubagentAttemptUsage{CacheHitTokens: 80, CacheMissTokens: 20, ContextTokens: 1500, ContextWindow: 200000, ToolUseCount: 7}); err != nil {
		t.Fatal(err)
	}
	adapter := &adapter{}
	page, err := adapter.SubagentHistory("parent", "child", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 2 || !page.Records[0].ContextOnly || page.Records[0].ToolCalls[0].Name != "read" {
		t.Fatalf("lost tool header: %+v", page)
	}
	result := page.Records[1]
	if result.Sequence != 3 || result.ContextOnly || !result.IsError || result.Content != "permission denied" || result.ToolCallID != "read-1" {
		t.Fatalf("lost chronological tool result: %+v", result)
	}
	summaries, err := adapter.Subagents("parent")
	if err != nil || len(summaries) != 1 || summaries[0].LatestAttempt == nil || summaries[0].LatestAttempt.Seq != 1 || summaries[0].LatestAttempt.Result != "done" || summaries[0].Title != "检查认证" || summaries[0].LatestAttempt.ContextTokens != 1500 || summaries[0].LatestAttempt.ContextWindow != 200000 || summaries[0].LatestAttempt.ToolUseCount != 7 {
		t.Fatalf("latest attempt not projected: %+v err=%v", summaries, err)
	}
	attempts, err := adapter.SubagentAttempts("parent", "child", 0, 10)
	if err != nil || len(attempts.Attempts) != 1 || attempts.Attempts[0].ID != summaries[0].LatestAttempt.ID {
		t.Fatalf("attempt page mismatch: %+v err=%v", attempts, err)
	}
}

func TestSubagentSummariesPreserveMissingTimestamps(t *testing.T) {
	rows, err := subagentSummaries([]session.SubagentInfo{{ID: "legacy", LatestAttempt: &session.SubagentAttempt{Status: "running"}}}, nil)
	if err != nil || len(rows) != 1 || rows[0].LatestAttempt == nil {
		t.Fatalf("summaries %v, error %v", rows, err)
	}
	task := rows[0]
	if !task.CreatedAt.IsZero() || !task.UpdatedAt.IsZero() || !task.LatestAttempt.StartedAt.IsZero() || !task.LatestAttempt.EndedAt.IsZero() {
		t.Fatalf("unexpected timestamps: task %v / %v, attempt %v / %v", task.CreatedAt, task.UpdatedAt, task.LatestAttempt.StartedAt, task.LatestAttempt.EndedAt)
	}
}

func TestTaskListResultBelongsToCurrentSubmission(t *testing.T) {
	item := controlruntime.SubagentSummary{ID: "worker", BeforeAttempt: true, Status: "interrupted", Result: "last result", LatestAttempt: &controlruntime.SubagentAttemptSummary{ID: "prior", Seq: 1, Result: "last result"}}
	summary := taskListSummary(item)
	if !summary.BeforeAttempt || summary.Result != "" || summary.LatestAttempt == nil || summary.LatestAttempt.Result != item.Result {
		t.Fatalf("result assigned to the wrong submission: %+v", summary)
	}
	item.BeforeAttempt = false
	if got := taskListSummary(item); got.Result != item.Result {
		t.Errorf("completed execution lost result: %+v", got)
	}
}
