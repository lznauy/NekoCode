package headless

import (
	"context"
	"slices"
	"strings"
	"testing"

	rt "nekocode/runtime"
)

func TestWorktreeControl(t *testing.T) {
	h := newHarnessWithServices(t, func(context.Context, string, rt.RunHost) (string, error) {
		t.Error("unexpected model turn")
		return "", nil
	}, Options{}, rt.ServiceGroups{
		Commands: rt.CommandsServices{Worktree: func(_ context.Context, q rt.WorktreeRequest) (rt.WorktreeResult, error) {
			if q.SessionID != "session-test" || q.Action != "list" && q.Action != "prune" && q.TaskID != "child" || q.Action == "remove" && q.Discard {
				t.Errorf("wrong request %+v", q)
			}
			return rt.WorktreeResult{SessionID: q.SessionID, TaskID: q.TaskID, Removed: q.Action == "remove"}, nil
		}},
	})
	methods := rpc(t, h, "server.info", nil)["result"].(map[string]any)["methods"].([]any)
	for _, action := range []string{"list", "diff", "apply", "verify", "remove", "prune"} {
		method := "worktrees." + action
		if !slices.Contains(methods, any(method)) {
			t.Fatal(methods)
		}
		fields := map[string]any{}
		if action != "list" && action != "prune" {
			fields["session_id"] = "session-test"
			fields["task_id"] = "child"
		}
		if action == "apply" {
			fields["patch_id"] = strings.Repeat("a", 64)
		}
		f := rpc(t, h, method, fields)
		if f["ok"] != true || f["result"].(map[string]any)["session_id"] != "session-test" {
			t.Fatal(f)
		}
	}
	if f := rpc(t, h, "worktrees.remove", map[string]any{"session_id": "wrong", "task_id": "child", "discard": true}); f["ok"] != false || f["error_code"] != "conflict" {
		t.Fatal(f)
	}
	h.finish(t)
}
