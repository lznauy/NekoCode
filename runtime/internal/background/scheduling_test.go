package background

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/backgroundstate"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
	"nekocode/runtime/internal/testsupport"
)

func TestBackgroundConfiguredLimitAndIndependentWorkspaces(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) { return nil, nil }
	var limit atomic.Int32
	limit.Store(2)
	services.Config.ConfigView = func() api.ConfigView { return api.ConfigView{MaxConcurrentSubagents: int(limit.Load())} }
	services.Config.ResolveModelProfile = func(api.ModelSpec) api.ModelProfile { return api.ModelProfile{} }
	services.Config.ApplyConfig = func(view api.ConfigView) (api.ConfigView, error) {
		limit.Store(int32(view.MaxConcurrentSubagents))
		return view, nil
	}
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer rt.Close()
	started := make(chan string, 3)
	release := make(chan struct{})
	checkouts := t.TempDir()
	for _, id := range []string{"A", "B", "C"} {
		id := id
		_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: id, SessionID: "session", Isolation: "worktree", Workspace: filepath.Join(checkouts, id), Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			started <- id
			select {
			case <-release:
				return protocol.BackgroundResult{Text: "done"}, nil
			case <-ctx.Done():
				return protocol.BackgroundResult{Text: ""}, ctx.Err()
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("independent writers did not overlap")
		}
	}
	task := waitBackgroundStatus(t, rt, "C", "queued")
	if task.QueueReason != "concurrency_limit" {
		t.Fatalf("queue reason: %+v", task)
	}
	observer := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer observer.Close()
	// The sidecar records the scheduler's last admission pass. A newly
	// submitted receipt may be visible before that first pass completes.
	deadline := time.Now().Add(5 * time.Second)
	for {
		tasks, err := observer.background.BackgroundTasks("session")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, item := range tasks {
			if item.ID == "C" && item.QueueReason == "concurrency_limit" {
				found = true
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("observer lost owner queue reason: %+v", tasks)
		}
		time.Sleep(5 * time.Millisecond)
	}
	page, err := observer.Subagents(api.SubagentFilter{SessionID: "session", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.ID == "C" && (item.QueueReason != "concurrency_limit" || item.Isolation != "worktree") {
			t.Fatalf("projection lost scheduling: %+v", item)
		}
	}
	select {
	case id := <-started:
		t.Fatalf("configured limit exceeded: %s", id)
	default:
	}
	// A larger limit admits queued work without restarting existing workers.
	limit.Store(3)
	rt.background.Signal()
	select {
	case id := <-started:
		if id != "C" {
			t.Fatal(id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("new limit did not wake queued task")
	}
	close(release)
}

func TestWorktreeReviewAndApplyDuringBackgroundWork(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	var commandCalls atomic.Int32
	services.Commands.ExecuteCommand = func(context.Context, string, api.RunHost) (api.CommandResult, error) {
		commandCalls.Add(1)
		return api.CommandResult{Action: api.CommandHandled}, nil
	}
	services.Commands.CommandMenu = func(context.Context, string) (api.CommandMenu, bool) { return api.CommandMenu{}, false }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer rt.Close()
	started := make(chan struct{})
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "writer", SessionID: "session", Workspace: "shared", Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		close(started)
		<-ctx.Done()
		return protocol.BackgroundResult{Text: ""}, ctx.Err()
	}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	for _, command := range []string{"/worktree", "/worktree list", "/worktree list --all", "/worktree diff completed-task", "/worktree apply completed-task"} {
		t.Run(command, func(t *testing.T) {
			before := commandCalls.Load()
			id, err := rt.StartRun(t.Context(), core.Input{Text: command})
			if err != nil {
				t.Fatal(err)
			}
			if err := rt.WaitRun(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			view, ok := rt.LookupRun(id)
			if !ok || view.Status != core.RunDone || commandCalls.Load() != before+1 {
				t.Fatalf("command blocked by unrelated background work: %+v calls=%d", view, commandCalls.Load()-before)
			}
		})
	}
}

func TestIdleCoordinatorSkipsRoleForAbsentAndSettledReceipts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session", "background.json")
	calls := 0
	b := &Service{host: coordination.Host{
		Gate: runcontrol.NewGate(), Session: func() string { return "session" },
		SuperAgent: func() bool { return true }, Idle: func() bool { return true },
		Role: func() protocol.TaskRoleScope {
			calls++
			return protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "other"}, Mixed: true}
		},
		Storage: coordination.TaskStorage{StatePath: func(string) string { return path }},
	}}
	poll := func() {
		t.Helper()
		if err := b.coordinate(); !errors.Is(err, errObserveBackground) {
			t.Fatalf("poll: %v", err)
		}
	}
	poll()
	state := backgroundstate.Snapshot{Tasks: []backgroundstate.Task{{ResultVersion: 1, ID: "worker", SessionID: "session", Status: "completed", Notified: true}}}
	if err := state.Save(path); err != nil {
		t.Fatal(err)
	}
	poll()
	poll()
	if calls != 0 {
		t.Fatalf("idle polls rebuilt the role %d times", calls)
	}
	state.Tasks[0].Notified = false
	state.Tasks[0].Owner = protocol.RoleIdentity{ID: "worker-role"}
	if err := state.Save(path); err != nil {
		t.Fatal(err)
	}
	poll()
	poll()
	if calls != 2 {
		t.Fatalf("role changes must be checked for an undelivered receipt; calls=%d", calls)
	}
}
