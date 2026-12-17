package task

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/taskbridge"
)

func TestTaskListReturnsBoundedCurrentSessionPage(t *testing.T) {
	tool := NewTaskListTool()
	var got taskbridge.TaskListFilter
	tool.Wire(func(_ context.Context, filter taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		got = filter
		return taskbridge.TaskPage{SessionID: "parent", Total: 1, NextOffset: 1, Items: []taskbridge.TaskSummary{{
			ID: "12345678-1234-1234-1234-123456789abc", GroupID: filter.GroupID, Delivery: "delivered", Profile: "explore", Status: "completed", Prompt: "inspect", RunCount: 1,
			LatestAttempt: &taskbridge.TaskAttemptSummary{ID: "attempt-1", Seq: 1, Status: "completed", Result: "done"},
		}}}, nil
	})
	out, err := tool.Execute(context.Background(), map[string]any{"group_id": "plan-A", "query": "inspect", "status": "completed", "offset": float64(0), "limit": float64(10)})
	if err != nil {
		t.Fatal(err)
	}
	if got.GroupID != "plan-A" || got.Query != "inspect" || got.Status != "completed" || got.Limit != 10 {
		t.Fatalf("filter = %+v", got)
	}
	if strings.Contains(out.Text, `"notified"`) || !strings.Contains(out.Text, `"delivery":"delivered"`) {
		t.Fatalf("expected a single delivery state: %s", out.Text)
	}
	if !strings.Contains(out.Text, `"plan_id":"plan-A"`) || !strings.Contains(out.Text, "12345678-1234-1234-1234-123456789abc") || !strings.Contains(out.Text, "latest_attempt") || !strings.Contains(out.Text, "attempt-1") {
		t.Fatalf("output lost task or attempt identity: %s", out.Text)
	}
}

func TestTaskListBoundsFieldsAndTotalOutput(t *testing.T) {
	tool := NewTaskListTool()
	tool.Wire(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		items := make([]taskbridge.TaskSummary, 100)
		for i := range items {
			items[i] = taskbridge.TaskSummary{
				ID: fmt.Sprintf("task-%03d", i), Profile: "coder", Status: "completed",
				Title: strings.Repeat("标题", 200), Prompt: strings.Repeat("需求", 2000), Result: strings.Repeat("结果", 8000),
				LatestAttempt: &taskbridge.TaskAttemptSummary{ID: fmt.Sprintf("attempt-%03d", i), Result: strings.Repeat("输出", 8000)},
			}
		}
		return taskbridge.TaskPage{SessionID: "parent", Total: 100, NextOffset: 100, Items: items}, nil
	})
	out, err := tool.Execute(context.Background(), map[string]any{"limit": float64(100)})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Text) > taskListOutputBudget {
		t.Fatalf("output budget = %d, got %d", taskListOutputBudget, len(out.Text))
	}
	var page taskbridge.TaskPage
	if err := json.Unmarshal([]byte(out.Text), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) == 0 || len(page.Items) == 100 || !page.HasMore || page.NextOffset != len(page.Items) {
		t.Fatalf("bounded pagination = count %d next %d more %v", len(page.Items), page.NextOffset, page.HasMore)
	}
	if !strings.Contains(out.Text, "truncated") || strings.Contains(out.Text, strings.Repeat("结果", 8000)) {
		t.Fatal("long fields were not truncated")
	}
}

func TestTaskListValidatesPaginationAndWiring(t *testing.T) {
	tool := NewTaskListTool()
	if _, err := tool.Execute(context.Background(), nil); err == nil {
		t.Fatal("unwired task_list succeeded")
	}
	called := false
	tool.Wire(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		called = true
		return taskbridge.TaskPage{}, nil
	})
	for _, args := range []map[string]any{{"offset": float64(-1)}, {"limit": float64(0)}, {"limit": float64(101)}, {"limit": 1.5}} {
		if _, err := tool.Execute(context.Background(), args); err == nil {
			t.Fatalf("invalid pagination accepted: %+v", args)
		}
	}
	if called {
		t.Fatal("invalid input reached lister")
	}
	if _, err := tool.Execute(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("default query did not reach lister")
	}
}

func TestTaskListPaginationFitsExecutorBudget(t *testing.T) {
	for _, text := range []string{strings.Repeat("结果", 8000), strings.Repeat("\x00", 8000)} {
		tool := NewTaskListTool()
		tool.Wire(func(_ context.Context, f taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
			end := min(f.Offset+f.Limit, 12)
			items := make([]taskbridge.TaskSummary, 0, end-f.Offset)
			for i := f.Offset; i < end; i++ {
				items = append(items, taskbridge.TaskSummary{ID: fmt.Sprint(i), Title: text, Prompt: text, Result: text,
					LatestAttempt: &taskbridge.TaskAttemptSummary{ID: fmt.Sprintf("attempt-%d", i), Result: text}})
			}
			return taskbridge.TaskPage{Items: items, Total: 12, NextOffset: end, HasMore: end < 12}, nil
		})
		offset := 0
		for {
			out, err := tool.Execute(t.Context(), map[string]any{"offset": float64(offset), "limit": float64(12)})
			if err != nil {
				t.Fatal(err)
			}
			if len(out.Text) > core.MaxOutputBytes {
				t.Fatalf("page exceeds executor budget: %d > %d", len(out.Text), core.MaxOutputBytes)
			}
			var page taskbridge.TaskPage
			if err := json.Unmarshal([]byte(out.Text), &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Items) == 0 || page.NextOffset != offset+len(page.Items) {
				t.Fatalf("pagination cannot advance: %+v", page)
			}
			for i, item := range page.Items {
				if item.ID != fmt.Sprint(offset+i) {
					t.Fatalf("skipped task: %s", item.ID)
				}
			}
			offset = page.NextOffset
			if !page.HasMore {
				break
			}
		}
		if offset != 12 {
			t.Fatalf("incomplete inventory: %d", offset)
		}
	}
}

func TestTaskListOversizedMetadataDoesNotReturnEmptyContinuation(t *testing.T) {
	tool := NewTaskListTool()
	tool.Wire(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		return taskbridge.TaskPage{Items: []taskbridge.TaskSummary{{ID: "task", SchedulingNote: strings.Repeat("x", core.MaxOutputBytes)}}, Total: 1, NextOffset: 1}, nil
	})
	if _, err := tool.Execute(t.Context(), nil); err == nil {
		t.Fatal("oversized metadata returned an empty page that cannot advance")
	}
}

func TestTaskListPreviewPreservesSourcePage(t *testing.T) {
	full := strings.Repeat("任务", 200)
	attempt := &taskbridge.TaskAttemptSummary{Result: full}
	items := []taskbridge.TaskSummary{{Prompt: full, LatestAttempt: attempt}}
	tool := NewTaskListTool()
	tool.Wire(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		return taskbridge.TaskPage{Items: items}, nil
	})
	out, err := tool.Execute(t.Context(), nil)
	if err != nil || !strings.Contains(out.Text, "[truncated]") {
		t.Fatalf("preview = %s, err = %v", out.Text, err)
	}
	if items[0].Prompt != full || items[0].LatestAttempt != attempt || attempt.Result != full {
		t.Fatal("generating a preview modified the lister's source page")
	}
}

func TestTaskListAttentionFilterAndSuggestionBudget(t *testing.T) {
	tool := NewTaskListTool()
	tool.Wire(func(_ context.Context, f taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		if !f.AttentionOnly || f.GroupID != "A" {
			t.Fatal(f)
		}
		return taskbridge.TaskPage{Items: []taskbridge.TaskSummary{{ID: "worker", Attention: "decision", AttemptReport: protocol.AttemptReport{NextAction: strings.Repeat("建议", 500)}}}}, nil
	})
	for _, v := range []any{1, nil, "true"} {
		if _, err := tool.Execute(t.Context(), map[string]any{"attention_only": v}); err == nil {
			t.Fatalf("accepted %v", v)
		}
	}
	out, err := tool.Execute(t.Context(), map[string]any{"attention_only": true, "group_id": "A"})
	if err != nil || !strings.Contains(out.Text, "decision") || !strings.Contains(out.Text, "[truncated]") || len(out.Text) > 1024 {
		t.Fatal(out.Text, err)
	}
}

func TestTaskListMarksQueuedHistoryWithoutChangingProvider(t *testing.T) {
	tool := NewTaskListTool()
	items := []taskbridge.TaskSummary{{ID: "task", Status: "queued", Result: "stale", AttemptReport: protocol.AttemptReport{ResultRef: "stale-ref", NextAction: "stale-action", ReportedFileCount: 3}, LatestAttempt: &taskbridge.TaskAttemptSummary{ID: "old"}}}
	tool.Wire(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		return taskbridge.TaskPage{Items: items, Total: 1}, nil
	})
	out, err := tool.Execute(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var page taskbridge.TaskPage
	if err := json.Unmarshal([]byte(out.Text), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || !page.Items[0].BeforeAttempt || strings.Contains(out.Text, "stale") || page.Items[0].ReportedFileCount != 0 || items[0].ResultRef != "stale-ref" || items[0].BeforeAttempt || page.Items[0].LatestAttempt == nil || page.Items[0].LatestAttempt.ID != "old" {
		t.Fatal(out.Text)
	}
}

func TestPlanIDCompatibility(t *testing.T) {
	tool := NewTaskListTool()
	calls := 0
	tool.Wire(func(_ context.Context, f taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		calls++
		if f.GroupID != "p" {
			t.Fatal(f)
		}
		return taskbridge.TaskPage{}, nil
	})
	for _, args := range []map[string]any{{"plan_id": "p"}, {"group_id": "p"}, {"plan_id": "p", "group_id": "p"}} {
		if _, err := tool.Execute(t.Context(), args); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range []map[string]any{{"plan_id": "p", "group_id": "q"}, {"plan_id": " "}, {"plan_id": false}} {
		if _, err := tool.Execute(t.Context(), args); err == nil {
			t.Fatal(args)
		}
	}
	if calls != 3 {
		t.Fatal(calls)
	}
}

func TestListContinuationKeepsModelPlanAndFilters(t *testing.T) {
	tool := NewTaskListTool()
	var got taskbridge.TaskListFilter
	tool.Wire(func(_ context.Context, f taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		got = f
		return taskbridge.TaskPage{GroupReview: &protocol.GroupReview{GroupID: f.GroupID, Tasks: 9}, NextOffset: 3, HasMore: f.Offset == 0}, nil
	})
	out, err := tool.Execute(t.Context(), map[string]any{"group_id": "p", "query": "abc", "status": "partial", "attention_only": true, "limit": 3})
	var page struct {
		Next map[string]any `json:"next_call"`
	}
	if err != nil || json.Unmarshal([]byte(out.Text), &page) != nil || strings.Contains(out.Text, "group_id") || strings.Count(out.Text, `"plan_id"`) != 2 {
		t.Fatal(out.Text, err)
	}
	out, err = tool.Execute(t.Context(), page.Next)
	if err != nil || strings.Contains(out.Text, "next_call") || got != (taskbridge.TaskListFilter{GroupID: "p", Offset: 3, Limit: 3, Query: "abc", Status: "partial", AttentionOnly: true}) {
		t.Fatal(got, out.Text, err)
	}
}

func TestTaskListOmitsArchivedEvidenceDuringExecution(t *testing.T) {
	tool := NewTaskListTool()
	items := []taskbridge.TaskSummary{{ID: "worker", Status: "running", AttemptReport: protocol.AttemptReport{ResultRef: "old-ref", Evidence: protocol.ReportedEvidence{Passed: 1}}, LatestAttempt: &taskbridge.TaskAttemptSummary{ID: "current"}}}
	tool.Wire(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		return taskbridge.TaskPage{Items: items, Total: 1}, nil
	})
	out, err := tool.Execute(t.Context(), nil)
	if err != nil || strings.Contains(out.Text, "old-ref") || strings.Contains(out.Text, "reported_evidence") || !strings.Contains(out.Text, "current") || items[0].ResultRef != "old-ref" {
		t.Fatal(out.Text, err)
	}
}

func TestTaskListComparesResultsBeforeClipping(t *testing.T) {
	prefix := strings.Repeat("x", 600)
	items := []taskbridge.TaskSummary{
		{ID: "same", Status: "completed", Delivery: "pending", AttemptReport: protocol.AttemptReport{ResultRef: "ref"}, Result: prefix, LatestAttempt: &taskbridge.TaskAttemptSummary{ID: "current", Result: prefix}},
		{ID: "different", Result: prefix + "a", LatestAttempt: &taskbridge.TaskAttemptSummary{Result: prefix + "b"}},
		{ID: "queued", Status: "queued", Result: prefix, LatestAttempt: &taskbridge.TaskAttemptSummary{Result: prefix}},
	}
	tool := NewTaskListTool()
	tool.Wire(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		return taskbridge.TaskPage{Items: items, Total: len(items)}, nil
	})
	out, err := tool.Execute(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var page taskbridge.TaskPage
	if err := json.Unmarshal([]byte(out.Text), &page); err != nil || len(page.Items) != len(items) {
		t.Fatal(out.Text, err)
	}
	preview := taskListPreview(prefix, 512)
	want := [][2]string{{preview, ""}, {preview, preview}, {"", preview}}
	for i, got := range page.Items {
		if got.LatestAttempt == nil || got.Result != want[i][0] || got.LatestAttempt.Result != want[i][1] {
			t.Fatal(out.Text)
		}
	}
	if page.Items[0].ResultRef != "ref" || page.Items[0].LatestAttempt.ID != "current" || items[0].LatestAttempt.Result != prefix {
		t.Fatal(out.Text)
	}
}

func TestTaskListRebindDuringCalls(t *testing.T) {
	tool := NewTaskListTool()
	list := func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		return taskbridge.TaskPage{SessionID: "parent"}, nil
	}
	tool.Wire(list)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 50 {
			tool.Wire(list)
		}
	}()
	for range 50 {
		if out, err := tool.Execute(t.Context(), nil); err != nil || !strings.Contains(out.Text, "parent") {
			t.Errorf("task_list during rebind: %s, %v", out.Text, err)
		}
	}
	<-done
}
