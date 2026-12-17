package background

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/testsupport"
)

func TestBackgroundMutatorsLoadColdSession(t *testing.T) {
	for _, operation := range []string{"cancel", "append"} {
		for _, parent := range []string{"session", "other"} {
			t.Run(operation+"/"+parent, func(t *testing.T) {
				services := testsupport.Services(t.TempDir())
				services.Modes.Current = func() mode.ID { return mode.Standard }
				path := services.Sessions.BackgroundStatePath(parent)
				state := backgroundstate.Snapshot{Version: 2, Tasks: []backgroundstate.Task{
					{ResultVersion: 1, ID: "saved", SessionID: parent, Status: "queued", PendingUpdates: []string{"retained guidance"}, UpdateSequence: 1},
					{ResultVersion: 1, ID: "history", SessionID: parent, Status: "completed", Delivery: "delivered", Result: "retained result"},
				}}
				data, err := json.Marshal(state)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
				defer testutil.Cleanup(t, rt.Close)
				if operation == "cancel" {
					if err := rt.CancelBackgroundTask(t.Context(), parent, "saved"); err != nil {
						t.Fatalf("cold cancel: %v", err)
					}
				} else {
					err := rt.AppendBackgroundTask(t.Context(), parent, "saved", "new guidance")
					// A restarted worker is interrupted, not silently replayed.
					if err == nil || !strings.Contains(err.Error(), "resume it explicitly") {
						t.Fatalf("cold append did not identify recovered task: %v", err)
					}
				}
				data, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var saved backgroundstate.Snapshot
				if err := json.Unmarshal(data, &saved); err != nil {
					t.Fatal(err)
				}
				if len(saved.Tasks) != 2 || saved.Tasks[0].Status != "interrupted" || saved.Tasks[0].PendingUpdates[0] != "retained guidance" || saved.Tasks[1].Result != "retained result" {
					t.Fatalf("recovery lost session state: %+v", saved.Tasks)
				}
			})
		}
	}
}

func TestBackgroundMutatorsPropagateLoadFailure(t *testing.T) {
	for _, operation := range []string{"cancel", "append"} {
		t.Run(operation, func(t *testing.T) {
			services := testsupport.Services(t.TempDir())
			path := services.Sessions.BackgroundStatePath("other")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			original := []byte("invalid background state")
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
			defer testutil.Cleanup(t, rt.Close)
			var err error
			if operation == "cancel" {
				err = rt.CancelBackgroundTask(t.Context(), "other", "saved")
			} else {
				err = rt.AppendBackgroundTask(t.Context(), "other", "saved", "guidance")
			}
			if err == nil || !strings.Contains(err.Error(), "read background state") {
				t.Fatalf("load error was hidden: %v", err)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != string(original) {
				t.Fatalf("failed load rewrote state: %q %v", data, err)
			}
		})
	}
}

func resolveDependencies(b *Service) ([]dependencyChange, error) {
	var releases workReleases
	defer releases.run()
	b.lockMutation()
	defer b.unlockMutation()
	return b.resolveDependenciesLocked(1, &releases)
}

func TestDependencySaveFailurePreservesExecutionAndDiagnostic(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	services := testsupport.Services(root)
	services.Sessions.BackgroundStatePath = func(string) string { return filepath.Join(blocker, "background.json") }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	var released atomic.Int32
	b := rt.background
	b.mu.Lock()
	b.entries["upstream"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "upstream", SessionID: "session", Status: "failed", Delivery: "delivered"}}
	e := &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "dependent", SessionID: "session", Status: "waiting_dependencies", Error: "previous diagnostic", After: []string{"upstream"}}, run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Text: ""}, nil
	}, release: func() { released.Add(1) }}
	b.entries[e.ID] = e
	b.order = []string{"upstream", e.ID}
	b.mu.Unlock()
	blocked, err := resolveDependencies(b)
	b.mu.Lock()
	status, diagnostic, hasRun, hasRelease := e.Status, e.Error, e.run != nil, e.release != nil
	b.mu.Unlock()
	if err == nil || len(blocked) != 0 {
		t.Fatalf("uncommitted dependency transition returned terminal events: %+v, err=%v", blocked, err)
	}
	if status != "waiting_dependencies" || diagnostic != "previous diagnostic" || !hasRun || !hasRelease || released.Load() != 0 {
		t.Fatalf("failed persistence changed execution state: status=%s diagnostic=%q run=%v release=%v released=%d", status, diagnostic, hasRun, hasRelease, released.Load())
	}
}

func TestDependencyPersistenceRecoversWithoutAnotherWake(t *testing.T) {
	for _, upstreamStatus := range []string{"completed", "failed"} {
		t.Run(upstreamStatus, func(t *testing.T) {
			root := t.TempDir()
			blocker := filepath.Join(root, "blocker")
			if err := os.WriteFile(blocker, []byte("not a directory"), 0600); err != nil {
				t.Fatal(err)
			}
			var failing atomic.Bool
			attempt := make(chan struct{}, 8)
			services := testsupport.Services(root)
			services.Modes.Current = func() mode.ID { return mode.Standard }
			goodPath := services.Sessions.BackgroundStatePath("session")
			services.Sessions.BackgroundStatePath = func(string) string {
				if failing.Load() {
					select {
					case attempt <- struct{}{}:
					default:
					}
					return filepath.Join(blocker, "background.json")
				}
				return goodPath
			}
			rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
			defer testutil.Cleanup(t, rt.Close)
			var ran, released atomic.Int32
			b := rt.background
			if err := b.load("session"); err != nil {
				t.Fatal(err)
			}
			failing.Store(true)
			b.mu.Lock()
			b.entries["upstream"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "upstream", SessionID: "session", Status: upstreamStatus, Delivery: "delivered"}}
			e := &backgroundEntry{interactionID: "task_scope_recovery", Task: backgroundstate.Task{ResultVersion: 1, ID: "dependent", SessionID: "session", Status: "waiting_dependencies", After: []string{"upstream"}}, run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
				ran.Add(1)
				return protocol.BackgroundResult{Text: "done"}, nil
			}, release: func() { released.Add(1) }}
			b.entries[e.ID] = e
			b.order = []string{"upstream", e.ID}
			b.mu.Unlock()
			b.Signal()
			testsupport.Await(t, attempt)
			// Wait for the failed transaction to finish before restoring storage.
			b.mu.Lock()
			status := e.Status
			b.mu.Unlock()
			if status != "waiting_dependencies" {
				t.Fatal(status)
			}
			failing.Store(false)
			want := "completed"
			if upstreamStatus == "failed" {
				want = "blocked"
			}
			waitBackgroundStatus(t, rt, e.ID, want)
			wantRuns := int32(1)
			if upstreamStatus == "failed" {
				wantRuns = 0
			}
			if ran.Load() != wantRuns || released.Load() != 1 {
				t.Fatalf("retry replayed or leaked worker: runs=%d releases=%d", ran.Load(), released.Load())
			}
			data, err := os.ReadFile(goodPath)
			if err != nil {
				t.Fatal(err)
			}
			var saved backgroundstate.Snapshot
			if err = json.Unmarshal(data, &saved); err != nil || len(saved.Tasks) != 2 || saved.Tasks[1].Status != want {
				t.Fatalf("recovered state not durable: %+v %v", saved, err)
			}
			if err = rt.Close(); err != nil {
				t.Fatal(err)
			}
			if released.Load() != 1 {
				t.Fatal("shutdown released worker twice")
			}
		})
	}
}

func TestDependencyRetryShutdownReleasesWithoutExecuting(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	attempts := make(chan struct{}, 8)
	services := testsupport.Services(root)
	services.Modes.Current = func() mode.ID { return mode.Standard }
	goodPath := services.Sessions.BackgroundStatePath("session")
	var failing atomic.Bool
	services.Sessions.BackgroundStatePath = func(string) string {
		if !failing.Load() {
			return goodPath
		}

		select {
		case attempts <- struct{}{}:
		default:
		}
		return filepath.Join(blocker, "background.json")
	}
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	var ran, released atomic.Int32
	b := rt.background
	if err := b.load("session"); err != nil {
		t.Fatal(err)
	}
	failing.Store(true)
	b.mu.Lock()
	b.entries["upstream"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "upstream", SessionID: "session", Status: "failed", Delivery: "delivered"}}
	e := &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "dependent", SessionID: "session", Status: "waiting_dependencies", After: []string{"upstream"}}, run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		ran.Add(1)
		return protocol.BackgroundResult{Text: ""}, nil
	}, release: func() { released.Add(1) }}
	b.entries[e.ID] = e
	b.order = []string{"upstream", e.ID}
	b.mu.Unlock()
	b.Signal()
	testsupport.Await(t, attempts)
	testsupport.Await(t, attempts)
	closed := make(chan struct{})
	go func() { testutil.Cleanup(t, rt.Close); close(closed) }()
	testsupport.Await(t, closed)
	if ran.Load() != 0 || released.Load() != 1 {
		t.Fatalf("shutdown ran or double-released pending task: runs=%d releases=%d", ran.Load(), released.Load())
	}
}

func TestResumedBackgroundTaskKeepsDemandAcrossRestart(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	path := services.Sessions.BackgroundStatePath("session")
	state := backgroundstate.Snapshot{Version: 2, Tasks: []backgroundstate.Task{
		{ResultVersion: 1, ID: "saved", SessionID: "session", GroupID: "original", Status: "completed", Delivery: "delivered"},
		{ResultVersion: 1, ID: "other", SessionID: "session", GroupID: "unrelated", Status: "completed", Delivery: "delivered"},
	}}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	delivered := make(chan string, 1)
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		delivered <- protocol.CoordinationFromContext(ctx).GroupID
		return "reviewed", nil
	}), services)
	defer testutil.Cleanup(t, rt.Close)
	foreignCtx := protocol.WithCoordination(t.Context(), protocol.Coordination{GroupID: "unrelated", Notification: true})
	if _, err := rt.background.Submit(foreignCtx, protocol.BackgroundWork{ID: "saved", SessionID: "session", GroupID: "unrelated", Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Text: ""}, nil
	}}); err == nil {
		t.Fatal("foreign completion notification resumed a legacy task")
	}
	workerGroup := make(chan string, 1)
	receipt, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "saved", SessionID: "session", GroupID: "new-run", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		workerGroup <- protocol.CoordinationFromContext(ctx).GroupID
		return protocol.BackgroundResult{Text: "done"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.GroupID != "original" {
		t.Fatalf("receipt changed demand: %+v", receipt)
	}
	select {
	case group := <-workerGroup:
		if group != "original" {
			t.Fatalf("worker changed demand: %s", group)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not start")
	}
	select {
	case group := <-delivered:
		if group != "original" {
			t.Fatalf("notification changed demand: %s", group)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("notification was not delivered")
	}
	tasks, err := rt.BackgroundTasks("session")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		if task.ID == "other" && task.GroupID == "unrelated" {
			return
		}
	}
	t.Fatal("resume modified unrelated demand")
}

func TestDependencyCascadeCommitsOncePerSession(t *testing.T) {
	root := t.TempDir()
	b := &Service{entries: make(map[string]*backgroundEntry)}
	var writes, releases int
	// A resumed task keeps its history position, so a dependent can precede its upstream.
	for _, row := range []struct{ id, status, after string }{
		{"leaf", "waiting_dependencies", "middle"},
		{"middle", "waiting_dependencies", "failed"},
		{"ready", "waiting_dependencies", "done"},
		{"failed", "failed", ""},
		{"done", "completed", ""},
	} {
		task := backgroundstate.Task{ID: row.id, SessionID: "session", ResultVersion: 1, Status: row.status}
		if row.after != "" {
			task.After = []string{row.after}
			task.QueueReason = row.status
		}
		b.entries[row.id] = &backgroundEntry{Task: task, release: func() { releases++ }}
		b.order = append(b.order, row.id)
	}
	path := filepath.Join(root, "state.json")
	b.host.Storage.StatePath = func(string) string {
		writes++
		return path
	}
	changes, err := resolveDependencies(b)
	if err != nil || !slices.Equal(changes, []dependencyChange{{"leaf", "session", "blocked"}, {"middle", "session", "blocked"}, {"ready", "session", "queued"}}) || releases != 2 || writes != 1 {
		t.Fatalf("changes=%v releases=%d writes=%d err=%v", changes, releases, writes, err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, file.Close)
	state, err := backgroundstate.ReadSnapshot(file, "session")
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"blocked", "blocked", "queued"} {
		task := state.Tasks[i]
		live := b.entries[task.ID]
		reason := ""
		if want == "queued" {
			reason = "dispatch_pending"
		}
		if task.Status != want || live.Status != want || task.QueueReason != reason || live.QueueReason != reason || live.Error != task.Error || (live.release == nil) != (want == "blocked") {
			t.Fatalf("task %s saved=%s live=%s want=%s", task.ID, task.Status, live.Status, want)
		}
	}
	b.lockMutation()
	err = b.saveQueueReasonsLocked(1)
	b.unlockMutation()
	if err != nil || writes != 1 {
		t.Fatalf("extra dependency snapshot: writes=%d err=%v", writes, err)
	}
	if events, err := resolveDependencies(b); err != nil || len(events) != 0 || writes != 1 || releases != 2 {
		t.Fatalf("replayed cascade: %v %v writes=%d releases=%d", events, err, writes, releases)
	}
}

func TestDependencyFailureIsIsolatedToOneSession(t *testing.T) {
	root := t.TempDir()
	b := &Service{entries: make(map[string]*backgroundEntry)}
	releases := make(map[string]int)
	for _, session := range []string{"good", "bad"} {
		for _, id := range []string{session + "1", session + "2"} {
			task := backgroundstate.Task{ID: id, SessionID: session, ResultVersion: 1, Status: "waiting_dependencies", After: []string{"missing"}}
			b.entries[id] = &backgroundEntry{Task: task, release: func() { releases[session]++ }}
			b.order = append(b.order, id)
		}
	}
	failing := true
	b.host.Storage.StatePath = func(session string) string {
		if failing && session == "bad" {
			return root
		}
		return filepath.Join(root, session+".json")
	}
	blocked, err := resolveDependencies(b)
	if err == nil || len(blocked) != 2 || releases["good"] != 2 || releases["bad"] != 0 {
		t.Fatalf("blocked=%v releases=%v err=%v", blocked, releases, err)
	}
	for _, id := range []string{"bad1", "bad2"} {
		if e := b.entries[id]; e.Status != "waiting_dependencies" || e.release == nil {
			t.Fatalf("uncommitted task %s was changed", id)
		}
	}
	failing = false
	blocked, err = resolveDependencies(b)
	if err != nil || len(blocked) != 2 || releases["bad"] != 2 || releases["good"] != 2 {
		t.Fatalf("retry blocked=%v releases=%v err=%v", blocked, releases, err)
	}
}

func TestDependencyCascadeConvergingBranches(t *testing.T) {
	b := &Service{entries: make(map[string]*backgroundEntry)}
	var released []string
	add := func(id, status string, after ...string) {
		b.order = append(b.order, id)
		b.entries[id] = &backgroundEntry{Task: backgroundstate.Task{ID: id, SessionID: "session", Status: status, After: after}, release: func() { released = append(released, id) }}
	}
	// Both branches reach leaf. A failed prerequisite wins over a running one.
	add("leaf", "waiting_dependencies", "left", "right", "active")
	add("left", "waiting_dependencies", "parent")
	add("right", "waiting_dependencies", "parent")
	add("parent", "waiting_dependencies", "failed")
	add("failed", "partial")
	add("active", "running")
	add("independent", "waiting_dependencies", "active")
	add("next", "waiting_dependencies", "ready")
	add("ready", "waiting_dependencies", "done")
	add("done", "completed")
	original := slices.Clone(b.order)
	events, err := resolveDependencies(b)
	want := []string{"leaf", "left", "right", "parent"}
	if err != nil || !slices.Equal(original, b.order) || !slices.Equal(released, want) || len(events) != len(want)+1 || events[len(want)].id != "ready" || events[len(want)].status != "queued" {
		t.Fatalf("order=%v releases=%v events=%v err=%v", b.order, released, events, err)
	}
	for i, id := range want {
		if events[i].id != id || b.entries[id].Status != "blocked" {
			t.Fatalf("wrong event %d: %+v", i, events[i])
		}
	}
	if b.entries["independent"].Status != "waiting_dependencies" || b.entries["next"].Status != "waiting_dependencies" || b.entries["ready"].Status != "queued" {
		t.Fatal("dependency advanced before its worker completed")
	}
}
