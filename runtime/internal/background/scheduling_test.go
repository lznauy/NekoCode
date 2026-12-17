package background

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/broker"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
	"nekocode/runtime/internal/scheduler"
	"nekocode/runtime/internal/testsupport"
)

func TestTaskViewsOnlyReadLimitsForLocalQueues(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) { return nil, nil }
	services.Sessions.ListSessions = func() []api.SessionMeta { return []api.SessionMeta{{ID: "archive"}, {ID: "session"}} }
	var calls atomic.Int32
	var b *Service
	limit := 1
	services.Config.ConfigView = func() api.ConfigView {
		calls.Add(1)
		// A host is allowed to ask about live work while resolving settings.
		if !b.mu.TryLock() {
			t.Fatal("settings read while holding scheduler mutex")
		}
		b.mu.Unlock()
		return api.ConfigView{MaxConcurrentSubagents: limit}
	}
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	b = rt.background
	e := &backgroundEntry{Task: backgroundstate.Task{ID: "worker", SessionID: "session", Status: "completed", AttemptID: "initial", AttemptSeq: 1}}
	b.entries["worker"] = e
	b.order = []string{"worker"}
	check := func(reason string, reads int32) {
		t.Helper()
		calls.Store(0)
		page, err := rt.Subagents(api.SubagentFilter{AllSessions: true, Limit: 1})
		if err != nil || len(page.Items) != 1 || page.Items[0].QueueReason != reason {
			t.Fatalf("page=%+v, err=%v", page, err)
		}
		tasks, err := rt.BackgroundTasks("session")
		if err != nil || len(tasks) != 1 || tasks[0].QueueReason != reason {
			t.Fatalf("tasks=%+v, err=%v", tasks, err)
		}
		if calls.Load() != reads {
			t.Fatalf("queue reason %q read settings %d times, want %d", reason, calls.Load(), reads)
		}
	}
	check("", 0)
	e.AttemptID = ""
	e.Status = "waiting_dependencies"
	check("waiting_dependencies", 0)
	e.Status = "queued"
	b.slots.Start(scheduler.Candidate{SessionID: "session"})
	check("concurrency_limit", 2)
	limit = 2
	check("dispatch_pending", 2)
}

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
	defer testutil.Cleanup(t, rt.Close)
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
	defer testutil.Cleanup(t, observer.Close)
	// A remote observer reads the owner's persisted queue reason.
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

func TestCommandAdmissionDuringBackgroundWork(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	var commandCalls atomic.Int32
	services.Commands.ExecuteCommand = func(context.Context, string, api.RunHost) (api.CommandResult, error) {
		commandCalls.Add(1)
		return api.CommandResult{Action: api.CommandHandled}, nil
	}
	services.Commands.CommandMenu = func(context.Context, string) (api.CommandMenu, bool) { return api.CommandMenu{}, false }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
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
	for command, allowed := range map[string]bool{
		"/worktree": true, "/worktree list": true, "/worktree list --all": true,
		"/worktree diff completed-task": true, "/worktree verify completed-task": true,
		"/worktree apply completed-task": true, "/worktree apply task extra": false,
		"/worktree remove task --discard": false, "/worktree unknown": false,
		"/model": true, "/effort": true, "/EFFORT high": true,
		"/reasoning high": false, "/compact": false, "/custom": false,
	} {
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
			wantStatus, wantCalls := core.RunFailed, int32(0)
			if allowed {
				wantStatus, wantCalls = core.RunDone, 1
			}
			if !ok || view.Status != wantStatus || commandCalls.Load()-before != wantCalls {
				t.Fatalf("allowed=%v: status=%v calls=%d", allowed, view.Status, commandCalls.Load()-before)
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
		if next, err := b.coordinate(); err != nil || !next.Poll {
			t.Fatalf("poll: %v", err)
		}
	}
	poll()
	state := backgroundstate.Snapshot{Tasks: []backgroundstate.Task{{ResultVersion: 1, ID: "worker", SessionID: "session", Status: "completed", AttemptID: "initial", AttemptSeq: 1, Delivery: "delivered"}}}
	if err := state.Save(path); err != nil {
		t.Fatal(err)
	}
	poll()
	poll()
	if calls != 0 {
		t.Fatalf("idle polls rebuilt the role %d times", calls)
	}
	state.Tasks[0].SetDelivery("")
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

func TestSchedulerResolvesOnlyNecessaryHostState(t *testing.T) {
	for _, tc := range []struct {
		name, status          string
		super, notified, keep bool
		roles                 int
	}{
		{"running", "running", true, false, true, 0},
		{"settled", "completed", true, true, false, 0},
		{"other role", "completed", true, false, false, 1},
		{"standard", "completed", false, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := storageHost(t.TempDir())
			host.Gate = runcontrol.NewGate()
			host.Session = func() string { return "session" }
			host.Idle = func() bool { return true }
			host.SuperAgent = func() bool { return tc.super }
			b := &Service{host: host, ctx: t.Context(), wake: make(chan struct{}, 1)}
			roles, configs := 0, 0
			b.host.Scheduling = func() int { configs++; return 1 }
			b.host.Role = func() protocol.TaskRoleScope {
				if !b.mutationMu.TryLock() {
					t.Fatal("role read under mutation lock")
				}
				b.mutationMu.Unlock()
				_ = b.Busy()
				roles++
				return protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "reader"}, Mixed: true}
			}
			release, err := b.Acquire("session")
			testutil.Check(t, err)
			defer b.owners["session"].Close()
			b.entries["worker"] = &backgroundEntry{Task: backgroundstate.Task{
				ResultVersion: 1, ID: "worker", SessionID: "session", Status: tc.status,
				Owner: protocol.RoleIdentity{ID: "writer"}, Delivery: testDelivery(tc.notified),
			}}
			b.order = []string{"worker"}
			release()
			_, err = b.schedule()
			testutil.Check(t, err)
			if configs != 0 || roles != tc.roles || (b.owners["session"] != nil) != tc.keep {
				t.Fatalf("configuration reads=%d role reads=%d retained=%v", configs, roles, b.owners["session"] != nil)
			}
		})
	}
}

func TestWorklineRebalancingOnCancellationAndCapacityChanges(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	var limit atomic.Int32
	limit.Store(3)
	services.Config.ConfigView = func() api.ConfigView { return api.ConfigView{MaxConcurrentSubagents: int(limit.Load())} }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "reviewed", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	started := make(chan string, 10)
	done := make(chan struct{})
	var released atomic.Int32
	submit := func(id string) {
		t.Helper()
		_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{
			ID: id, GroupID: id[:1], SessionID: "session", ReadOnly: true,
			Release: func() { released.Add(1) },
			Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
				started <- id
				select {
				case <-ctx.Done():
					return protocol.BackgroundResult{}, ctx.Err()
				case <-done:
					return protocol.BackgroundResult{Text: "done"}, nil
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("got worker %s, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("worker %s did not start", want)
		}
	}
	cancel := func(id string) {
		t.Helper()
		if err := rt.background.CancelBackgroundTask(t.Context(), "session", id); err != nil {
			t.Fatal(err)
		}
		waitBackgroundStatus(t, rt, id, "interrupted")
	}
	// No capacity is reserved for hypothetical future arrivals.
	for _, id := range []string{"A1", "A2", "A3"} {
		submit(id)
		expect(id)
	}
	for _, id := range []string{"A4", "A5", "D1", "B1", "B2", "C1", "C2"} {
		submit(id)
	}
	cancel("D1")
	cancel("A1")
	expect("B1")
	cancel("A2")
	expect("C1")
	// Lowering capacity does not preempt active workers. Let them drain.
	limit.Store(1)
	cancel("A3")
	cancel("B1")
	if err := rt.background.dispatch(); err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "C1", "running")
	for _, id := range []string{"A4", "A5", "B2", "C2"} {
		if task := waitBackgroundStatus(t, rt, id, "queued"); task.QueueReason != "concurrency_limit" {
			t.Fatal(task)
		}
	}
	// Both lines without a slot get one before C gets a second.
	limit.Store(2)
	rt.background.Signal()
	expect("A4")
	limit.Store(3)
	rt.background.Signal()
	expect("B2")
	close(done)
	for _, id := range []string{"A4", "A5", "B2", "C1", "C2"} {
		waitBackgroundStatus(t, rt, id, "completed")
	}
	rt.background.mu.Lock()
	active := rt.background.slots.Active()
	rt.background.mu.Unlock()
	if active != 0 || released.Load() != 10 {
		t.Fatalf("active=%d releases=%d", active, released.Load())
	}
}

func TestResumedTaskDoesNotOvertakeAnotherWorklinesReadyReview(t *testing.T) {
	type delivery struct {
		ctx  context.Context
		host api.RunHost
		text string
	}
	turns := make(chan delivery, 3)
	yield := make(chan struct{})
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, text string, host api.RunHost) (string, error) {
		select {
		case turns <- delivery{ctx, host, text}:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		select {
		case <-yield:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		return "reviewed", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	next := func(group string, seq int) delivery {
		t.Helper()
		select {
		case d := <-turns:
			n := decodeBatchNotice(t, d.text)
			if n.GroupID != group || len(n.Results) != 1 || n.Results[0].AttemptSeq != seq {
				t.Fatalf("want %s attempt %d, got %+v", group, seq, n)
			}
			return d
		case <-time.After(5 * time.Second):
			t.Fatal("no review")
			return delivery{}
		}
	}
	work := func(id string) protocol.BackgroundWork {
		return protocol.BackgroundWork{ID: id, GroupID: id, SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			return protocol.BackgroundResult{Text: "report"}, nil
		}}
	}
	if _, err := rt.background.Submit(t.Context(), work("A")); err != nil {
		t.Fatal(err)
	}
	first := next("A", 1)
	if _, err := rt.background.Submit(t.Context(), work("B")); err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "B", "completed")
	if _, err := first.host.(protocol.BackgroundSubmitter).SubmitBackground(first.ctx, work("A")); err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "A", "completed")
	yield <- struct{}{}
	next("B", 1)
	yield <- struct{}{}
	next("A", 2)
	close(yield)
}

func TestQueueReasonCommitsWithAdmissionAndRetriesChangedLimit(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "state.json")
	writes := 0
	b := &Service{}
	b.initMapsLocked()
	b.host.Scheduling = func() int { return 1 }
	b.host.Storage.StatePath = func(string) string { writes++; return path }
	b.slots.Start(scheduler.Candidate{SessionID: "s", Group: "busy"})
	work := protocol.BackgroundWork{ID: "queued", SessionID: "s"}
	if _, err := b.enqueue(t.Context(), work, protocol.TaskRoleScope{}, b.host.Scheduling()); err != nil {
		t.Fatal(err)
	}
	b.lockMutation()
	defer b.unlockMutation()
	check := func(want string, count int) {
		t.Helper()
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer testutil.Cleanup(t, file.Close)
		snap, err := backgroundstate.ReadSnapshot(file, "s")
		if err != nil || len(snap.Tasks) != 1 {
			t.Fatalf("snapshot=%+v err=%v", snap, err)
		}
		if live, disk := b.entries[work.ID].QueueReason, snap.Tasks[0].QueueReason; live != want || disk != want || writes != count {
			t.Errorf("live=%q saved=%q writes=%d, want %q in %d writes", live, disk, writes, want, count)
		}
	}
	check("concurrency_limit", 1)
	if err := b.saveQueueReasonsLocked(1); err != nil {
		t.Fatal(err)
	}
	check("concurrency_limit", 1)
	// Force a write error by using a regular file as the parent directory.
	original := path
	path = filepath.Join(original, "invalid")
	if err := b.saveQueueReasonsLocked(2); err == nil {
		t.Fatal("failed save reported success")
	}
	path = original
	check("concurrency_limit", 2)
	if err := b.saveQueueReasonsLocked(2); err != nil {
		t.Fatal(err)
	}
	check("dispatch_pending", 3)
}

func TestSchedulerSharesTimerWithoutPostponingPollsOrRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wake := make(chan struct{}, 1)
		start := time.Now()
		const step = scheduler.RetryMin
		var cycles, reports atomic.Int32
		go scheduler.Run(ctx, wake, func() (scheduler.Wake, error) {
			next := scheduler.Wake{Poll: true, RetryAt: start.Add(4 * step)}
			switch cycles.Add(1) {
			case 1, 2, 3:
				return next, os.ErrPermission
			case 4:
				return next, nil
			case 5:
				return scheduler.Wake{}, os.ErrPermission
			default:
				return scheduler.Wake{}, nil
			}
		}, func(error) { reports.Add(1) })

		check := func(elapsed time.Duration, signal bool, wantCycles, wantReports int32) {
			t.Helper()
			time.Sleep(time.Until(start.Add(elapsed)))
			if signal {
				wake <- struct{}{}
			}
			synctest.Wait()
			if cycles.Load() != wantCycles || reports.Load() != wantReports {
				t.Fatalf("after %v: cycles=%d reports=%d, want %d and %d", elapsed, cycles.Load(), reports.Load(), wantCycles, wantReports)
			}
		}
		check(0, true, 1, 1)
		check(step/2, true, 2, 1) // local wake leaves the first poll due at step
		check(step, false, 3, 1)
		check(3*step, false, 4, 1)
		check(4*step, false, 5, 2) // admission retry wins over the next poll
		check(7*step, false, 6, 2)
		check(2*scheduler.RetryMax, false, 6, 2) // settled work disarms the timer
	})
}

func TestReadyDependencyWaitingForSlotPublishesQueueOnce(t *testing.T) {
	b := &Service{}
	b.initMapsLocked()
	b.host.Gate = runcontrol.NewGate()
	b.host.Scheduling = func() int { return 1 }
	path := filepath.Join(t.TempDir(), "state.json")
	b.host.Storage.StatePath = func(string) string { return path }
	b.slots.Start(scheduler.Candidate{SessionID: "s", Group: "busy"})
	b.order = []string{"done", "next"}
	b.entries["done"] = &backgroundEntry{Task: backgroundstate.Task{ID: "done", SessionID: "s", Status: "completed", ResultVersion: 1}}
	b.entries["next"] = &backgroundEntry{Task: backgroundstate.Task{ID: "next", SessionID: "s", Status: "waiting_dependencies", After: []string{"done"}}}
	updates := 0
	b.host.PublishStep = func(_ core.RunID, ev protocol.StepEvent, session string) {
		updates++
		if session != "s" || ev.Action != protocol.StepActionSubAgentUpdate || ev.SubAgentID != "next" || ev.SubAgentStatus != "queued" {
			t.Errorf("step=%+v session=%q", ev, session)
		}
		if !b.host.Gate.TryLock() {
			t.Fatal("queue notification under mutation gate")
		}
		defer b.host.Gate.Unlock()
		if !b.mu.TryLock() {
			t.Fatal("queue notification under task lock")
		}
		defer b.mu.Unlock()
		if task := b.entries["next"]; task.Status != "queued" || task.QueueReason != "concurrency_limit" {
			t.Errorf("status=%s reason=%s", task.Status, task.QueueReason)
		}
	}
	for range 2 {
		if err := b.dispatch(); err != nil {
			t.Fatal(err)
		}
	}
	if updates != 1 {
		t.Errorf("queue notifications=%d, want 1", updates)
	}
}

// Force another scheduler tick or a cancellation between persistence and
// delivery of the very first event. The observer must be free to reenter.
// A preallocated wake channel lets the test advance dispatch explicitly.
func manualScheduler(t *testing.T) *Service {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	b := &Service{ctx: ctx, cancel: cancel, wake: make(chan struct{}, 1), host: coordination.Host{
		Gate: runcontrol.NewGate(), Scheduling: func() int { return 1 },
		EnsureOpen: func() error { return nil }, Session: func() string { return "" },
		Notify:         func(string) {},
		PublishStep:    func(core.RunID, protocol.StepEvent, string) {},
		BeginRecording: func(core.RunID, string) func() { return nil },
		StopForeground: func(string) (func(), error) { return nil, nil },
		Approvals:      broker.NewApprovalBroker(nil, core.SourceRef{}, nil),
		Questions:      broker.NewQuestionBroker(nil, core.SourceRef{}, nil),
	}}
	b.initMapsLocked()
	return b
}

func TestQueueReceiptPrecedesReentrantTransitions(t *testing.T) {
	for _, action := range []string{"dispatch", "cancel", "stop", "start", "blocked"} {
		t.Run(action, func(t *testing.T) {
			b := manualScheduler(t)
			b.entries["done"] = &backgroundEntry{Task: backgroundstate.Task{ID: "done", Status: "completed", ResultVersion: 1, Delivery: "delivered"}}
			b.order = []string{"done"}
			var events []string
			releases := 0
			release := func() {
				releases++
				if !b.mu.TryLock() {
					t.Error("release under task lock")
					return
				}
				if action == "start" && (b.slots.Active() != 1 || b.entries["next"].Status != "running") {
					t.Error("worker exposed a free slot or terminal receipt before releasing resources")
				}
				b.mu.Unlock()
				if !b.mutationMu.TryLock() {
					t.Error("release under mutation lock")
					return
				}
				b.mutationMu.Unlock()
				if !b.host.Gate.TryLock() {
					t.Error("release under host gate")
					return
				}
				b.host.Gate.Unlock()
				if action == "cancel" || action == "blocked" {
					if ready, waiting := b.coordinatorWork("", protocol.TaskRoleScope{}, nil); ready || !waiting {
						t.Errorf("coordinator during cleanup: ready=%t waiting=%t", ready, waiting)
					}
				}
			}
			b.host.PublishStep = func(_ core.RunID, ev protocol.StepEvent, _ string) {
				if ev.Action == protocol.StepActionSubAgentStart {
					var err error
					switch action {
					case "dispatch", "start":
						err = b.dispatch()
						b.mu.Lock()
						if b.slots.Active() != 0 {
							t.Error("worker admitted before receipt")
						}
						b.mu.Unlock()
					case "cancel":
						err = b.CancelBackgroundTask(t.Context(), "", "next")
					case "stop":
						err = b.StopBackgroundTasks(t.Context(), "")
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				events = append(events, ev.SubAgentStatus)
			}
			admitted := make(chan struct{})
			work := protocol.BackgroundWork{ID: "next", Release: release, After: []string{"done"}}
			initial, final := "waiting_dependencies", "interrupted"
			switch action {
			case "dispatch":
				final = "queued"
			case "blocked":
				b.entries["done"].Status = "failed"
				final = "blocked"
			case "start":
				initial, final = "queued", "completed"
				work.After = nil
				work.Run = func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
					<-admitted
					return protocol.BackgroundResult{Text: "done"}, nil
				}
			}
			receipt, err := b.Submit(t.Context(), work)
			if err != nil || receipt.Status != initial {
				t.Fatalf("receipt=%+v error=%v", receipt, err)
			}
			if err := b.dispatch(); err != nil {
				t.Fatal(err)
			}
			close(admitted)
			b.wg.Wait()
			if !slices.Equal(events, []string{initial, final}) {
				t.Fatalf("observed %v, want %s before %s", events, initial, final)
			}
			if (action == "cancel" || action == "blocked") && !b.entries["next"].review().Ready("") {
				t.Error("terminal notification did not make review eligible")
			}
			if (action == "dispatch") != (releases == 0) {
				t.Fatalf("releases before close=%d", releases)
			}
			b.Close()
			if releases != 1 {
				t.Fatalf("releases after close=%d", releases)
			}
		})
	}
}

func testDelivery(acknowledged bool) string {
	if acknowledged {
		return "delivered"
	}
	return ""
}
