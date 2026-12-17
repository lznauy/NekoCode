package task

import (
	"context"
	"nekocode/tools/taskbridge"
	"testing"
)

func TestTaskListRejectsInvalidFilterTypes(t *testing.T) {
	tool := NewTaskListTool()
	calls := 0
	tool.Wire(func(context.Context, taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		calls++
		return taskbridge.TaskPage{}, nil
	})
	for _, key := range []string{"query", "status", "group_id"} {
		for _, value := range []any{nil, []any{"running"}, 42} {
			if _, err := tool.Execute(context.Background(), map[string]any{key: value}); err == nil {
				t.Errorf("invalid %s accepted: %#v", key, value)
			}
		}
	}
	if _, err := tool.Execute(context.Background(), map[string]any{"group_id": "  "}); err == nil {
		t.Fatal("blank group accepted")
	}
	if calls != 0 {
		t.Fatalf("invalid filters reached backend: %d", calls)
	}
}
