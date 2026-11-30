package background

import (
	"context"
	"testing"

	"nekocode/runtime/api"
	"nekocode/runtime/internal/backgroundstate"
	"nekocode/runtime/internal/testsupport"
)

func TestTodoBackgroundActivityIsScopedToSessionAndPlan(t *testing.T) {
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), testsupport.Services(t.TempDir()))
	defer rt.Close()
	rt.background.mu.Lock()
	for _, task := range []backgroundstate.Task{
		{ID: "running", SessionID: "session", GroupID: "A", Status: "running"},
		{ID: "queued", SessionID: "session", GroupID: "A", Status: "waiting_dependencies"},
		{ID: "finished", SessionID: "session", GroupID: "A", Status: "completed"},
		{ID: "other-plan", SessionID: "session", GroupID: "B", Status: "running"},
		{ID: "other-session", SessionID: "elsewhere", GroupID: "A", Status: "running"},
	} {
		rt.background.entries[task.ID] = &backgroundEntry{Task: task}
	}
	rt.background.mu.Unlock()

	if count := rt.background.PendingPlan(rt.CurrentSessionID(), "A"); count != 2 {
		t.Fatalf("plan A pending=%d", count)
	}
	if count := rt.background.PendingPlan(rt.CurrentSessionID(), "B"); count != 1 {
		t.Fatalf("plan B pending=%d", count)
	}
	if count := rt.background.PendingPlan(rt.CurrentSessionID(), "unknown"); count != 0 {
		t.Fatal("unknown plan inherited work")
	}
}
