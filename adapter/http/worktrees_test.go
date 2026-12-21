package httpapi

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"nekocode/internal/testutil"
	rt "nekocode/runtime"
)

func TestWorktreeHTTP(t *testing.T) {
	var got rt.WorktreeRequest
	backend := rt.New(rt.RunnerFunc(func(context.Context, string, rt.RunHost) (string, error) {
		t.Error("unexpected model turn")
		return "", nil
	}), rt.ServiceGroups{
		Sessions: rt.SessionsServices{CurrentSessionID: func() string { return "parent" }},
		Commands: rt.CommandsServices{Worktree: func(_ context.Context, q rt.WorktreeRequest) (rt.WorktreeResult, error) {
			got = q
			return rt.WorktreeResult{SessionID: q.SessionID, TaskID: q.TaskID}, nil
		}},
	})
	defer testutil.Cleanup(t, backend.Close)
	handler := New(backend).Handler()
	hash := strings.Repeat("a", 64)
	for _, tc := range []struct {
		method, path, body, action string
		status                     int
	}{
		{"POST", "/worktrees/prune", `{"execute":true}`, "prune", 200},
		{"POST", "/worktrees/prune", `{"execute":true,"discard_target":"s/t"}`, "", 400},
		{"POST", "/worktrees/prune", `{"discard":true}`, "", 400},
		{"GET", "/worktrees?all=1", "", "list", 200},
		{"GET", "/worktrees/task/diff?session_id=parent&cursor=page", "", "diff", 200},
		{"GET", "/worktrees/task/verify?session_id=parent", "", "verify", 200},
		{"POST", "/worktrees/task/apply?session_id=parent", `{"patch_id":"` + hash + `"}`, "apply", 200},
		{"DELETE", "/worktrees/task?session_id=parent", `{"discard":true}`, "remove", 200},
		{"DELETE", "/worktrees/task?session_id=other", "", "", 409},
		{"DELETE", "/worktrees/task", "", "", 400},
		{"POST", "/worktrees/task/apply?session_id=parent", `{}`, "", 400},
		{"DELETE", "/worktrees/task?session_id=parent", `{"force":true}`, "", 400},
	} {
		got = rt.WorktreeRequest{}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if rec.Code != tc.status || got.Action != tc.action {
			t.Fatalf("%s: %+v %d %s", tc.path, got, rec.Code, rec.Body.String())
		}
		if tc.status == 200 && (got.SessionID != "parent" || got.Action != "list" && got.Action != "prune" && got.TaskID != "task" || got.Action == "prune" && !got.Execute || got.Action == "list" && !got.All || got.Action == "remove" && !got.Discard || got.Action == "diff" && got.Cursor != "page" || got.Action == "apply" && got.PatchID != hash) {
			t.Fatalf("%s: %+v", tc.path, got)
		}
	}
}
