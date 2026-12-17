package standard

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	controlruntime "nekocode/runtime"
	"nekocode/session"
	"nekocode/tools/task"
	"nekocode/tools/taskbridge"
)

func TestConvertSubagentAttemptPreservesSummary(t *testing.T) {
	want := protocol.RunSummary{StepCount: 3, StopReason: "step_limit"}
	got := convertSubagentAttempt(session.SubagentAttempt{ID: "attempt", Seq: 2, SubagentAttemptUsage: session.SubagentAttemptUsage{Summary: want}})
	if got.ID != "attempt" || got.Seq != 2 || got.Summary != want {
		t.Fatalf("attempt=%+v", got)
	}
}

func TestSubagentHistoryUsesOriginalAssignmentForEachAttempt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := session.OpenSubagent("parent", "child", "/workspace", false)
	testutil.Check(t, err)
	defer testutil.Cleanup(t, child.Close)

	first := "[Current delegated task]\nkeep my literal heading"
	second := strings.Repeat("正文", 600) + "\n[Read-only inspection] For docs. Reconcile counts when reporting totals."
	var messages []types.Message
	save := func(prompt string, batch ...types.Message) {
		t.Helper()
		testutil.Check(t, child.Begin("explore", prompt, nil))
		messages = append(messages, batch...)
		testutil.Check(t, child.Checkpoint(ctxmgr.ManagerSnapshot{Messages: messages, Transcript: messages}, "completed", "done"))
	}
	save(first, types.Message{Role: "user", Source: "user", Content: "private context\n" + first})
	save(second,
		types.Message{Role: "tool", Content: "interrupted"},
		types.Message{Role: "user", Source: "user", Content: "different model instructions\n" + second + "\nprivate appendix"},
		types.Message{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: "runtime notice"},
		types.Message{Role: "user", TaskUpdateSequence: 1, Content: "follow up"},
	)
	for _, tc := range []struct {
		before, limit int
		want          []string
	}{
		{0, 10, []string{first, "interrupted", second, "runtime notice", "follow up"}},
		{4, 1, []string{second}},
		{2, 1, []string{first}},
	} {
		page, err := subagentHistory("parent", "child", tc.before, tc.limit)
		testutil.Check(t, err)
		if len(page.Records) != len(tc.want) {
			t.Fatalf("history page contains %d records, want %d", len(page.Records), len(tc.want))
		}
		for i, want := range tc.want {
			if got := page.Records[i].Content; got != want {
				t.Errorf("before=%d index=%d: got %d bytes, want original %d bytes", tc.before, i, len(got), len(want))
			}
		}
	}
}

func TestSubagentHistoryKeepsReadToolAndMarksContextHeader(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := session.OpenSubagent("parent", "child", "/workspace", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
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
	page, err := subagentHistory("parent", "child", 0, 1)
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
	summaries, err := subagents("parent")
	if err != nil || len(summaries) != 1 || summaries[0].LatestAttempt == nil || summaries[0].LatestAttempt.Seq != 1 || summaries[0].LatestAttempt.Result != "done" || summaries[0].Title != "检查认证" || summaries[0].LatestAttempt.ContextTokens != 1500 || summaries[0].LatestAttempt.ContextWindow != 200000 || summaries[0].LatestAttempt.ToolUseCount != 7 {
		t.Fatalf("latest attempt not projected: %+v err=%v", summaries, err)
	}
	attempts, err := subagentAttempts("parent", "child", 0, 10)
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

// Exercise the adapter and the actual model-facing projection together.
func listedTask(t *testing.T, item controlruntime.SubagentSummary) taskbridge.TaskSummary {
	t.Helper()
	tool := task.NewTaskListTool()
	tool.Wire(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		return taskbridge.TaskPage{Items: []taskbridge.TaskSummary{taskListSummary(item)}, Total: 1}, nil
	})
	out, err := tool.Execute(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var page taskbridge.TaskPage
	if err := json.Unmarshal([]byte(out.Text), &page); err != nil || len(page.Items) != 1 {
		t.Fatal(out.Text, err)
	}
	return page.Items[0]
}

func TestTaskListResultBelongsToCurrentSubmission(t *testing.T) {
	item := controlruntime.SubagentSummary{ID: "worker", BeforeAttempt: true, Status: "interrupted", Result: "last result", LatestAttempt: &controlruntime.SubagentAttemptSummary{ID: "prior", Seq: 1, Result: "last result"}}
	summary := listedTask(t, item)
	if !summary.BeforeAttempt || summary.Result != "" || summary.LatestAttempt == nil || summary.LatestAttempt.Result != item.Result {
		t.Fatalf("result assigned to the wrong submission: %+v", summary)
	}
	item.BeforeAttempt = false
	if got := listedTask(t, item); got.Result != item.Result || got.LatestAttempt.Result != "" {
		t.Errorf("completed execution lost result: %+v", got)
	}
}

func TestQueuedTaskMarksArchivedAttemptAsHistorical(t *testing.T) {
	for _, status := range []string{"queued", "waiting_dependencies"} {
		item := controlruntime.SubagentSummary{Status: status, Result: "old", AttemptReport: protocol.AttemptReport{ResultRef: "old-ref", HandoffOutcome: "complete"}, LatestAttempt: &controlruntime.SubagentAttemptSummary{ID: "prior", Result: "old"}}
		got := listedTask(t, item)
		if !got.BeforeAttempt || got.LatestAttempt == nil || got.LatestAttempt.ID != "prior" || got.Result != "" || got.ResultRef != "" || got.HandoffOutcome != "" {
			t.Fatalf("stale result for %s: %+v", status, got)
		}
	}
}
