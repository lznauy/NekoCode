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
	"nekocode/util/filelock"
	"nekocode/util/fs"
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

func TestWorktreeApplyCannotBypassActiveBackgroundBarrier(t *testing.T) {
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
	id, err := rt.StartRun(t.Context(), core.Input{Text: "/worktree apply completed-task"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	view, ok := rt.LookupRun(id)
	if !ok || view.Status != core.RunFailed || commandCalls.Load() != 0 {
		t.Fatalf("apply bypassed background barrier: %+v calls=%d", view, commandCalls.Load())
	}
}

func TestIsolatedTaskWaitsForItsCheckoutAndReleasesAfterCompletion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	checkout, err := fs.WorktreeCheckoutPath("session", "private")
	if err != nil {
		t.Fatal(err)
	}
	testIsolatedCheckoutAdmission(t, checkout, checkout)
}
func testIsolatedCheckoutAdmission(t *testing.T, submitted, checkout string) {
	t.Helper()
	services := testsupport.Services(t.TempDir())
	state := services.Sessions.BackgroundStatePath("session")
	window, err := filelock.WorkspaceWriter(state, filepath.Join(checkout, "module"))
	if err != nil {
		t.Fatal(err)
	}
	defer window.Close()
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer rt.Close()
	started, finish := make(chan struct{}), make(chan struct{})
	_, err = rt.background.Submit(t.Context(), protocol.BackgroundWork{
		ID: "private", SessionID: "session", Workspace: submitted, Isolation: "worktree",
		Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			if err := filelock.WithWorkspaceWriteGrant(ctx, checkout, func() error { return nil }); err != nil {
				return protocol.BackgroundResult{}, err
			}
			close(started)
			select {
			case <-finish:
				return protocol.BackgroundResult{Text: "ok"}, nil
			case <-ctx.Done():
				return protocol.BackgroundResult{}, ctx.Err()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.background.dispatch(); !errors.Is(err, filelock.ErrWorkspaceBusy) {
		t.Fatalf("competing checkout: %v", err)
	}
	queued := waitBackgroundStatus(t, rt, "private", "queued")
	if queued.AttemptID != "" || queued.AttemptSeq != 0 || queued.QueueReason != "workspace_busy" {
		t.Fatalf("busy checkout consumed attempt: %+v", queued)
	}
	window.Close()
	testsupport.Await(t, started)
	if l, err := filelock.WorkspaceWriter(state, checkout); !errors.Is(err, filelock.ErrWorkspaceBusy) {
		if l != nil {
			l.Close()
		}
		t.Fatalf("running task did not reserve its checkout: %v", err)
	}
	close(finish)
	done := waitBackgroundStatus(t, rt, "private", "completed")
	if done.AttemptSeq != 1 {
		t.Fatalf("unexpected attempts: %+v", done)
	}
	next, err := filelock.WorkspaceWriter(state, checkout)
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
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
