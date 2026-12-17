package background

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/mode"
	"nekocode/internal/filelock"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/testsupport"
)

// Fixtures that directly install workers own the scheduler until Close.
func (b *Service) load(id string) error { _, err := b.Acquire(id); return err }

func TestBackgroundObserverCannotRecoverAnotherWindowsWorker(t *testing.T) {
	root := t.TempDir()
	services := testsupport.Services(root)
	services.Modes.Current = func() mode.ID { return mode.Standard }
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) { return nil, nil }
	runner := api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil })
	owner := newTestRuntime(runner, services)
	var historyReads atomic.Int32
	services.Sessions.SubagentUsage = func(string, string) (api.BackgroundUsage, error) {
		historyReads.Add(1)
		return api.BackgroundUsage{}, nil
	}
	other := newTestRuntime(runner, services)
	defer testutil.Cleanup(t, owner.Close)
	defer testutil.Cleanup(t, other.Close)
	started, finish := make(chan struct{}), make(chan struct{})
	_, err := owner.background.Submit(t.Context(), protocol.BackgroundWork{ID: "reader", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		close(started)
		select {
		case <-finish:
			return protocol.BackgroundResult{Text: "finished"}, nil
		case <-ctx.Done():
			return protocol.BackgroundResult{}, ctx.Err()
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	statePath := services.Sessions.BackgroundStatePath("session")
	read := func() []byte {
		t.Helper()
		data, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := read()
	if busy, err := other.background.GoalBusy("session"); err != nil || !busy {
		t.Fatalf("remote goal admission: busy=%v, err=%v", busy, err)
	}
	if n := historyReads.Load(); n != 0 {
		t.Fatalf("goal admission read task usage %d times", n)
	}
	for range 2 {
		tasks, err := other.BackgroundTasks("session")
		if err != nil || len(tasks) != 1 || tasks[0].Status != "running" {
			t.Fatalf("foreign worker: %+v %v", tasks, err)
		}
		if _, err = other.Subagents(api.SubagentFilter{SessionID: "session", Limit: 5}); err != nil {
			t.Fatal(err)
		}
	}
	if err = other.AppendBackgroundTask(t.Context(), "session", "reader", "extra"); !errors.Is(err, filelock.ErrSessionActive) {
		t.Fatalf("foreign mutation: %v", err)
	}
	if err = other.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, read()) {
		t.Fatal("observing or closing a second runtime rewrote the active scheduler")
	}
	close(finish)
	waitBackgroundStatus(t, owner, "reader", "completed")
	observer := newTestRuntime(runner, services)
	defer testutil.Cleanup(t, observer.Close)
	tasks, err := observer.BackgroundTasks("session")
	if err != nil || len(tasks) != 1 || tasks[0].Status != "completed" || tasks[0].Result != "finished" {
		t.Fatalf("completed result: %+v %v", tasks, err)
	}
}

type coordinatedTestWriter struct {
	busy       atomic.Bool
	stale      atomic.Bool
	attempts   atomic.Int32
	modelCalls atomic.Int32
	ceiling    atomic.Int64
}

func (w *coordinatedTestWriter) BeginSubmission(ctx context.Context, _ string) (context.Context, func(), error) {
	w.attempts.Add(1)
	if w.busy.Load() {
		return ctx, nil, protocol.ErrSessionWriteBusy
	}
	if w.stale.Load() {
		return ctx, nil, protocol.ErrSessionWriteConflict
	}
	return ctx, func() {}, nil
}
func (w *coordinatedTestWriter) Run(ctx context.Context, _ string, _ api.RunHost) (string, error) {
	w.ceiling.Store(modelbudget.TokenCeiling(ctx))
	w.modelCalls.Add(1)
	return "complete", nil
}

func TestBackgroundCoordinatorRetriesBeforePublishingAnyTurn(t *testing.T) {
	for _, demand := range []bool{true, false} {
		name := "review"
		if demand {
			name = "demand"
		}
		t.Run(name, func(t *testing.T) {
			runner := new(coordinatedTestWriter)
			runner.busy.Store(true)
			runner.stale.Store(true)
			services := testsupport.Services(t.TempDir())
			var refreshed atomic.Int32
			services.Sessions.ResumeSession = func(string) error { refreshed.Add(1); runner.stale.Store(false); return nil }
			rt := newTestRuntime(runner, services)
			defer testutil.Cleanup(t, rt.Close)
			if demand {
				if _, err := rt.background.QueueInput(t.Context(), core.Input{Text: "review the plan"}); err != nil {
					t.Fatal(err)
				}
			} else {
				_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "reader", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
					return protocol.BackgroundResult{Text: "review the plan"}, nil
				}})
				if err != nil {
					t.Fatal(err)
				}
			}
			deadline := time.Now().Add(5 * time.Second)
			for runner.attempts.Load() == 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond * 5)
			}
			if runner.attempts.Load() != 1 {
				t.Fatalf("admission attempted %d times", runner.attempts.Load())
			}
			for range 10 {
				rt.background.Signal()
				time.Sleep(time.Millisecond * 5)
			}
			if runner.attempts.Load() != 1 || runner.modelCalls.Load() != 0 {
				t.Fatalf("busy admission spun or ran model: attempts=%d calls=%d", runner.attempts.Load(), runner.modelCalls.Load())
			}
			if demand {
				receipts, err := rt.BackgroundDemands("session")
				if err != nil || len(receipts) != 1 || receipts[0].Status != "queued" {
					t.Fatalf("busy demand was claimed: %+v %v", receipts, err)
				}
			} else {
				receipts, err := rt.BackgroundTasks("session")
				if err != nil || len(receipts) != 1 || receipts[0].Delivery != "" || receipts[0].DeliveryAttempts != 0 {
					t.Fatalf("busy result was claimed: %+v %v", receipts, err)
				}
			}
			runner.busy.Store(false)
			for time.Now().Before(deadline) {
				if demand {
					ds, err := rt.BackgroundDemands("session")
					if err != nil {
						t.Fatal(err)
					}
					if len(ds) == 1 && ds[0].Status == "done" {
						break
					}
				} else {
					tasks, err := rt.BackgroundTasks("session")
					if err != nil {
						t.Fatal(err)
					}
					if len(tasks) == 1 && tasks[0].DeliverySettled() {
						break
					}
				}
				time.Sleep(time.Millisecond * 5)
			}
			if time.Now().After(deadline) || runner.modelCalls.Load() != 1 || refreshed.Load() != 1 {
				t.Fatalf("settlement: calls=%d refreshes=%d attempts=%d", runner.modelCalls.Load(), refreshed.Load(), runner.attempts.Load())
			}
		})
	}
}

func TestBackgroundCrashObservationPreservesReceipts(t *testing.T) {
	const fixture = "NEKOCODE_BACKGROUND_CRASH_FIXTURE"
	root := os.Getenv(fixture)
	if root != "" {
		services := testsupport.Services(root)
		services.Modes.Current = func() mode.ID { return mode.Standard }
		rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
		started := make(chan struct{})
		_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "task", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			close(started)
			<-ctx.Done()
			return protocol.BackgroundResult{}, ctx.Err()
		}})
		if err != nil {
			t.Fatal(err)
		}
		testsupport.Await(t, started)
		// Exit with the scheduler and worker still active, without Runtime.Close.
		os.Exit(0)
	}
	root = t.TempDir()
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBackgroundCrashObservationPreservesReceipts$")
	child.Env = append(os.Environ(), fixture+"="+root)
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("child: %v %s", err, output)
	}
	services := testsupport.Services(root)
	path := services.Sessions.BackgroundStatePath("session")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Fatal("crashed job was replayed")
		return "", nil
	}), services)
	tasks, err := rt.BackgroundTasks("session")
	if err != nil || len(tasks) != 1 || tasks[0].Status != "interrupted" {
		t.Fatalf("orphan query: %+v %v", tasks, err)
	}
	if err = rt.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatalf("query persisted orphan recovery: %s %v", after, err)
	}
}

func TestBackgroundObserversCanReadOrphanWhileAWriterTakesOver(t *testing.T) {
	root := t.TempDir()
	services := testsupport.Services(root)
	services.Modes.Current = func() mode.ID { return mode.Standard }
	path := services.Sessions.BackgroundStatePath("session")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"version":2,"tasks":[{"result_version":1,"id":"old","session_id":"session","status":"running"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	runner := api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil })
	entered, finish := make(chan struct{}), make(chan struct{})
	slowServices := services
	slowServices.Sessions.SubagentUsage = func(string, string) (api.BackgroundUsage, error) {
		close(entered)
		<-finish
		return api.BackgroundUsage{}, nil
	}
	slow := newTestRuntime(runner, slowServices)
	defer testutil.Cleanup(t, slow.Close)
	done := make(chan error, 1)
	go func() {
		tasks, err := slow.BackgroundTasks("session")
		if err == nil && (len(tasks) != 1 || tasks[0].Status != "interrupted") {
			err = errors.New("first observer reported crashed task as live")
		}
		done <- err
	}()
	unblock := sync.OnceFunc(func() { close(finish) })
	defer unblock()
	testsupport.Await(t, entered)
	second := newTestRuntime(runner, services)
	defer testutil.Cleanup(t, second.Close)
	tasks, err := second.BackgroundTasks("session")
	if err != nil || len(tasks) != 1 || tasks[0].Status != "interrupted" {
		t.Fatalf("second observer: %+v %v", tasks, err)
	}
	writer := newTestRuntime(runner, services)
	defer testutil.Cleanup(t, writer.Close)
	release, err := writer.background.Acquire("session")
	if err != nil {
		t.Fatalf("slow observer blocked the writer: %v", err)
	}
	defer release()
	// The slow reader already selected its immutable snapshot before takeover.
	// Unblock it here to ensure that its result also passes before the test exits.
	unblock()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSharedWorkspaceAdmissionAcrossWindows(t *testing.T) {
	const fixture = "NEKOCODE_SHARED_WORKSPACE_LOCK_TEST"
	if root := os.Getenv(fixture); root != "" {
		services := testsupport.Services(root)
		services.Modes.Current = func() mode.ID { return mode.Standard }
		services.Sessions.CurrentSessionID = func() string { return "other-process" }
		window := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
			return "", nil
		}), services)
		defer testutil.Cleanup(t, window.Close)
		id, err := window.StartRun(t.Context(), core.Input{Text: "edit from another process"})
		if err != nil {
			t.Fatalf("process admission: %v", err)
		}
		if err := window.WaitRun(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		return
	}
	root := t.TempDir()
	services := testsupport.Services(root)
	worker := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, worker.Close)
	services.Modes.Current = func() mode.ID { return mode.Standard }
	services.Modes.Resolve = func(string) (mode.Snapshot, error) { d, err := mode.Resolve(mode.Standard); return d.Snapshot, err }
	services.Sessions.CurrentSessionID = func() string { return "second" }
	entered, finishForeground := make(chan struct{}), make(chan struct{})
	foreground := newTestRuntime(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		close(entered)
		select {
		case <-finishForeground:
		case <-ctx.Done():
		}
		return "", nil
	}), services)
	defer testutil.Cleanup(t, foreground.Close)
	submit := func(id string, readOnly bool, isolation string) (chan struct{}, chan struct{}) {
		t.Helper()
		start, finish := make(chan struct{}), make(chan struct{})
		workspace := root
		if isolation == "worktree" {
			workspace = filepath.Join(root, id)
		}
		_, err := worker.background.Submit(t.Context(), protocol.BackgroundWork{ID: id, SessionID: "session", Workspace: workspace, ReadOnly: readOnly, Isolation: isolation, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			close(start)
			select {
			case <-finish:
			case <-ctx.Done():
			}
			return protocol.BackgroundResult{}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		return start, finish
	}
	started, stop := submit("first-writer", false, "shared")
	testsupport.Await(t, started)
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSharedWorkspaceAdmissionAcrossWindows$")
	child.Env = append(os.Environ(), fixture+"="+root)
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("second process: %s, %v", out, err)
	}
	run, err := foreground.StartRun(t.Context(), core.Input{Text: "edit the draft"})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, entered)
	services.Sessions.CurrentSessionID = func() string { return "third" }
	other := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		return "", nil
	}), services)
	defer testutil.Cleanup(t, other.Close)
	if _, err := other.StartRun(t.Context(), core.Input{Text: "another edit"}); err != nil {
		t.Fatalf("competing foreground admission: %v", err)
	}
	blocked, finishWorker := submit("second-writer", false, "shared")
	reading, finishRead := submit("reader", true, "shared")
	isolated, finishIsolated := submit("isolated", false, "worktree")
	testsupport.Await(t, reading)
	testsupport.Await(t, isolated)
	testsupport.Await(t, blocked)
	close(stop)
	close(finishRead)
	close(finishIsolated)
	close(finishForeground)
	if err := foreground.WaitRun(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, blocked)
	close(finishWorker)
}

func TestQueuedDemandWaitsForSubmittingRole(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	var full atomic.Bool
	services.Permissions.SetFullAccess = func(on bool) { full.Store(on) }
	services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope {
		revision := "manual"
		if full.Load() {
			revision = "full"
		}
		return protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "writer", Revision: revision}}
	}
	w := new(coordinatedTestWriter)
	w.busy.Store(true)
	rt := newTestRuntime(w, services)
	defer testutil.Cleanup(t, rt.Close)
	id, err := rt.background.QueueInput(t.Context(), core.Input{Text: "continue the draft"})
	if err != nil {
		t.Fatal(err)
	}
	if err = rt.SetFullAccess(true); err != nil {
		t.Fatal(err)
	}
	w.busy.Store(false)
	if _, err = rt.background.coordinate(); err != nil {
		t.Fatal(err)
	}
	// Let any pre-change selection finish admission before inspecting its receipt.
	rt.background.host.Gate.Lock()
	receipts, err := rt.BackgroundDemands("session")
	rt.background.host.Gate.Unlock()
	if err != nil || len(receipts) != 1 || receipts[0].Owner.Revision != "manual" || (receipts[0].Status != "queued" && receipts[0].Status != "pending") || w.modelCalls.Load() != 0 {
		t.Fatalf("queued demand changed authority: %+v, %v", receipts, err)
	}
	if err = rt.SetFullAccess(false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err = rt.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := w.modelCalls.Load(); got != 1 {
		t.Fatalf("model calls after restoring the owner = %d", got)
	}
}

func TestDeleteIdleSessionWhileOtherDemandWaits(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	var selected atomic.Value
	selected.Store("session")
	services.Sessions.CurrentSessionID = func() string { return selected.Load().(string) }
	services.Sessions.ResumeSession = func(id string) error { selected.Store(id); return nil }
	deleted := ""
	services.Sessions.DeleteSession = func(id string) error { deleted = id; return nil }
	w := new(coordinatedTestWriter)
	w.busy.Store(true)
	rt := newTestRuntime(w, services)
	defer testutil.Cleanup(t, rt.Close)
	if _, err := rt.background.QueueInput(t.Context(), core.Input{Text: "wait for the draft"}); err != nil {
		t.Fatal(err)
	}
	if err := rt.ResumeSession("idle"); err != nil {
		t.Fatal(err)
	}
	if err := rt.DeleteSession("session"); err == nil {
		t.Fatal("deleted a session with pending work")
	}
	if err := rt.DeleteSession("idle"); err != nil || deleted != "idle" {
		t.Fatalf("idle session deletion: %q %v", deleted, err)
	}
}

func TestReviewWaitsWhenRoleChangesBeforeModelStart(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	owner := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "editor", Revision: "one"}}
	var selected atomic.Value
	selected.Store(owner)
	services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope { return selected.Load().(protocol.TaskRoleScope) }
	var calls atomic.Int32
	rejected, delivered := make(chan struct{}), make(chan struct{})
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		if protocol.TaskRoleFromContext(ctx) != owner {
			t.Error("notification sent to wrong role")
		}
		if calls.Add(1) == 1 {
			selected.Store(protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "editor", Revision: "two"}})
			close(rejected)
			return "", protocol.ErrTaskRoleChanged
		}
		close(delivered)
		return "reviewed", nil
	}), services)
	defer testutil.Cleanup(t, rt.Close)
	_, err := rt.background.Submit(protocol.WithTaskRole(t.Context(), owner), protocol.BackgroundWork{ID: "edit", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Text: "complete"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, rejected)
	selected.Store(owner)
	rt.background.Signal()
	testsupport.Await(t, delivered)
}

func TestOtherWindowResumesDemandUnderSubmittingRole(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	var selected atomic.Value
	selected.Store("session")
	services.Sessions.CurrentSessionID = func() string { return selected.Load().(string) }
	services.Sessions.ResumeSession = func(id string) error { selected.Store(id); return nil }
	manual := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "writer", Revision: "manual"}}
	var changed atomic.Bool
	services.Permissions.SetFullAccess = func(on bool) { changed.Store(on) }
	services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope {
		if changed.Load() {
			return protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "writer", Revision: "full"}}
		}
		return manual
	}
	firstWriter := new(coordinatedTestWriter)
	firstWriter.busy.Store(true)
	first := newTestRuntime(firstWriter, services)
	defer testutil.Cleanup(t, first.Close)
	id, err := first.background.QueueInput(modelbudget.WithTokenCeiling(t.Context(), 1234), core.Input{Text: "continue the same draft"})
	if err != nil {
		t.Fatal(err)
	}
	if err = first.SetFullAccess(true); err != nil {
		t.Fatal(err)
	}
	if err = first.ResumeSession("another"); err != nil {
		t.Fatal(err)
	}
	services.Sessions.CurrentSessionID = func() string { return "session" }
	secondWriter := new(coordinatedTestWriter)
	services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope { return manual }
	second := newTestRuntime(secondWriter, services)
	defer testutil.Cleanup(t, second.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// The scheduler lease can move, but another window cannot delete the
	// conversation while either window is responsible for the queued input.
	guard, probeErr := filelock.SessionActivity(filepath.Dir(services.Sessions.BackgroundStatePath("session")), true)
	if guard != nil {
		testutil.Cleanup(t, guard.Close)
	}
	if !errors.Is(probeErr, filelock.ErrSessionActive) {
		t.Fatalf("pending session lost deletion guard: %v", probeErr)
	}
	for {
		err = second.ResumeBackgroundDemand(modelbudget.WithTokenCeiling(ctx, 9999), "session", id)
		if !errors.Is(err, filelock.ErrSessionActive) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = second.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := secondWriter.ceiling.Load(); got != 1234 {
		t.Fatalf("resumed ceiling = %d", got)
	}
	if err = first.SetFullAccess(false); err != nil {
		t.Fatal(err)
	}
	if err = first.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	receipt, err := first.BackgroundDemands("session")
	if err != nil || len(receipt) != 1 || receipt[0].Status != "done" || firstWriter.modelCalls.Load() != 0 || secondWriter.modelCalls.Load() != 1 {
		t.Fatalf("wrong delivery: %+v, %v", receipt, err)
	}
}

func TestFailedClaimRollbackCanHandOffTheUnstartedDemand(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	owner := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "writer", Revision: "original"}}
	services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope { return owner }
	writer := new(coordinatedTestWriter)
	other := newTestRuntime(writer, services)
	defer testutil.Cleanup(t, other.Close)
	var changedRole, writeFault atomic.Bool
	services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope {
		if changedRole.Load() {
			return protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "reader"}}
		}
		return owner
	}
	path := services.Sessions.BackgroundStatePath("session")
	services.Sessions.BackgroundStatePath = func(string) string {
		if writeFault.Load() {
			return filepath.Join(path, "unwritable")
		}
		return path
	}
	first := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		changedRole.Store(true)
		writeFault.Store(true)
		return "", protocol.ErrTaskRoleChanged
	}), services)
	defer testutil.Cleanup(t, first.Close)
	failed := make(chan struct{}, 1)
	first.events.AddOrderedObserver(func(e core.Event) {
		if msg, ok := e.Payload.(core.MessagePayload); ok && e.Type == core.EventSystemMessage && strings.Contains(msg.Content, "save demand receipt") {
			select {
			case failed <- struct{}{}:
			default:
			}
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id, err := first.background.QueueInput(ctx, core.Input{Text: "continue the draft"})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, failed)
	writeFault.Store(false)
	for {
		err = other.ResumeBackgroundDemand(ctx, "session", id)
		if !errors.Is(err, filelock.ErrSessionActive) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = other.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err = first.WaitRun(ctx, id); err != nil || writer.modelCalls.Load() != 1 {
		t.Fatalf("transferred demand: model calls=%d, wait=%v", writer.modelCalls.Load(), err)
	}
}

func TestObservingWindowReviewsRemoteWorkerCompletion(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	manual := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "writer", Revision: "manual"}}
	var changed atomic.Bool
	services.Permissions.SetFullAccess = func(on bool) { changed.Store(on) }
	services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope {
		scope := manual
		if changed.Load() {
			scope.Role.Revision = "full"
		}
		return scope
	}
	services.Sessions.ResumeSession = func(string) error { return nil }
	started, release := make(chan struct{}), make(chan struct{})
	owner := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("review delivered under changed role")
		return "", nil
	}), services)
	defer testutil.Cleanup(t, owner.Close)
	services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope { return manual }
	seedWriter := new(coordinatedTestWriter)
	seedWriter.busy.Store(true)
	seed := newTestRuntime(seedWriter, services)
	demand, err := seed.background.QueueInput(t.Context(), core.Input{Text: "an earlier request"})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	reviewed := make(chan struct{}, 1)
	observer := newTestRuntime(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		if protocol.CoordinationFromContext(ctx).Notification {
			reviewed <- struct{}{}
		}
		return "reviewed", nil
	}), services)
	defer testutil.Cleanup(t, observer.Close)
	if err := observer.ResumeSession("session"); err != nil {
		t.Fatal(err)
	}
	if next, err := observer.background.coordinate(); err != nil || !next.Poll {
		t.Fatalf("did not start observing the open session: %v", err)
	}
	// Discard takes over the scheduler briefly. Once released, the same
	// selected session must keep observing work submitted in other windows.
	if err := observer.DiscardBackgroundDemand(t.Context(), "session", demand); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		observer.background.mu.Lock()
		owns := observer.background.owners["session"] != nil
		observer.background.mu.Unlock()
		if !owns {
			break
		}
		select {
		case <-deadline:
			t.Fatal("discard retained the session scheduler")
		case <-time.After(10 * time.Millisecond):
		}
	}
	_, err = owner.background.Submit(protocol.WithTaskRole(t.Context(), manual), protocol.BackgroundWork{ID: "draft", SessionID: "session", GroupID: "draft", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return protocol.BackgroundResult{Text: "ready"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	if err = owner.SetFullAccess(true); err != nil {
		t.Fatal(err)
	}
	close(release)
	testsupport.Await(t, reviewed)
}

func waitBackgroundOwnerReleased(t *testing.T, r *testRuntime, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r.background.mu.Lock()
		released := r.background.owners[id] == nil
		r.background.mu.Unlock()
		if released {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("scheduler for %s never released", id)
}

func TestCompletionRetainsOriginatingBudgetAfterSessionSwitch(t *testing.T) {
	root := t.TempDir()
	services := testsupport.Services(root)
	var selected atomic.Value
	selected.Store("session")
	services.Sessions.CurrentSessionID = func() string { return selected.Load().(string) }
	services.Sessions.ResumeSession = func(id string) error { selected.Store(id); return nil }
	budget, _ := modelbudget.New(2)
	workerStarted, finish := make(chan struct{}), make(chan struct{})
	review := make(chan error, 1)
	r := newTestRuntime(api.RunnerFunc(func(ctx context.Context, _ string, h api.RunHost) (string, error) {
		if protocol.CoordinationFromContext(ctx).Notification {
			review <- modelbudget.Admit(ctx)
			return "review", nil
		}
		_, err := h.(protocol.BackgroundSubmitter).SubmitBackground(ctx, protocol.BackgroundWork{ID: "task", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			if err := modelbudget.Admit(ctx); err != nil {
				return protocol.BackgroundResult{}, err
			}
			close(workerStarted)
			select {
			case <-finish:
				return protocol.BackgroundResult{Text: "completed by original host"}, nil
			case <-ctx.Done():
				return protocol.BackgroundResult{}, ctx.Err()
			}
		}})
		return "submitted", err
	}), services)
	defer testutil.Cleanup(t, r.Close)
	ctx, cancel := context.WithTimeout(modelbudget.WithBudget(t.Context(), budget), 5*time.Second)
	defer cancel()
	id, err := r.StartRun(ctx, core.Input{Text: "submit task"})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, workerStarted)
	if err = r.ResumeSession("other"); err != nil {
		t.Fatal(err)
	}
	close(finish)
	waitBackgroundStatus(t, r, "task", "completed")
	waitBackgroundOwnerReleased(t, r, "session")

	// A second host can read this report and coordinate its own ordinary
	// task in the same session. It must not dispatch the budgeted report.
	foreignReports := make(chan string, 2)
	foreign := newTestRuntime(api.RunnerFunc(func(ctx context.Context, input string, _ api.RunHost) (string, error) {
		foreignReports <- input
		return "reviewed", nil
	}), testsupport.Services(root))
	defer testutil.Cleanup(t, foreign.Close)
	_, err = foreign.background.Submit(t.Context(), protocol.BackgroundWork{ID: "unbudgeted", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Text: "foreign report"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case input := <-foreignReports:
		if !strings.Contains(input, "foreign report") || strings.Contains(input, "completed by original host") {
			t.Fatalf("foreign review: %s", input)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waitBackgroundOwnerReleased(t, foreign, "session")
	tasks, err := foreign.BackgroundTasks("session")
	if err != nil {
		t.Fatal(err)
	}
	var pending bool
	for _, task := range tasks {
		if task.ID == "task" {
			pending = !task.DeliverySettled() && task.Delivery == ""
		}
	}
	if !pending {
		t.Fatalf("foreign host consumed budgeted receipt: %+v", tasks)
	}

	// Use the remaining coordinator admission on the original connection.
	// Its later review must encounter the same exhausted counter.
	if err = modelbudget.Admit(modelbudget.WithRole(ctx, modelbudget.Coordinator, "")); err != nil {
		t.Fatal(err)
	}
	if err = r.ResumeSession("session"); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-review:
		if !errors.Is(err, modelbudget.ErrExhausted) {
			t.Fatalf("review escaped budget: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestHandedOffDemandRetainsItsConnectionBudget(t *testing.T) {
	root := t.TempDir()
	services := testsupport.Services(root)
	var selected atomic.Value
	selected.Store("session")
	services.Sessions.CurrentSessionID = func() string { return selected.Load().(string) }
	services.Sessions.ResumeSession = func(id string) error { selected.Store(id); return nil }
	budget, _ := modelbudget.New(1)
	var super atomic.Bool
	services.Modes.Current = func() mode.ID {
		if super.Load() {
			return mode.SuperAgent
		}
		return mode.Plan
	}
	got := make(chan *modelbudget.Budget, 1)
	original := newTestRuntime(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		got <- modelbudget.FromContext(ctx)
		return "handled", nil
	}), services)
	defer testutil.Cleanup(t, original.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id, err := original.background.QueueInput(modelbudget.WithBudget(ctx, budget), core.Input{Text: "finish my draft"})
	if err != nil {
		t.Fatal(err)
	}
	if err = original.ResumeSession("other"); err != nil {
		t.Fatal(err)
	}
	waitBackgroundOwnerReleased(t, original, "session")
	foreign := newTestRuntime(new(coordinatedTestWriter), testsupport.Services(root))
	defer testutil.Cleanup(t, foreign.Close)
	replacement, _ := modelbudget.New(100)
	err = foreign.ResumeBackgroundDemand(modelbudget.WithBudget(ctx, replacement), "session", id)
	if err == nil || !strings.Contains(err.Error(), "original connection") {
		t.Fatalf("foreign resume: %v", err)
	}
	waitBackgroundOwnerReleased(t, foreign, "session")
	super.Store(true)
	if err = original.ResumeSession("session"); err != nil {
		t.Fatal(err)
	}
	if err = original.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	select {
	case observed := <-got:
		if observed != budget {
			t.Fatal("originating budget replaced")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestPartialChildDeletionCannotRestoreOrReviewOldReport(t *testing.T) {
	root := t.TempDir()
	services := testsupport.Services(root)
	services.Modes.Current = func() mode.ID { return mode.Plan }
	statePath := services.Sessions.BackgroundStatePath("session")
	brokenParent := filepath.Join(t.TempDir(), "unwritable")
	if err := os.WriteFile(brokenParent, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "session", ".deleted-task")
	services.Sessions.SubagentDeleted = func(parent, id string) bool {
		if parent != "session" || id != "task" {
			return false
		}
		_, err := os.Stat(marker)
		return err == nil
	}
	var fault atomic.Bool
	services.Sessions.DeleteSubagent = func(string, string) error {
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			return err
		}
		fault.Store(true)
		return nil
	}
	services.Sessions.BackgroundStatePath = func(id string) string {
		if fault.Load() {
			return filepath.Join(brokenParent, "background.json")
		}
		return statePath
	}
	first := newTestRuntime(new(coordinatedTestWriter), services)
	defer testutil.Cleanup(t, first.Close)
	_, err := first.background.Submit(t.Context(), protocol.BackgroundWork{ID: "task", SessionID: "session", ReadOnly: true, Run: func(_ context.Context, host protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		err := host.(protocol.BackgroundUsageSink).Usage(protocol.BackgroundUsage{TotalTokens: 37})
		return protocol.BackgroundResult{Text: "deleted original report"}, err
	}})
	if err != nil {
		t.Fatal(err)
	}
	task := waitBackgroundStatus(t, first, "task", "completed")
	// A coordinator can select a group before the deletion obtains the
	// foreground gate. Its subsequent admission must revalidate that group.
	release, err := first.background.Acquire("session")
	if err != nil {
		t.Fatal(err)
	}
	first.background.mu.Lock()
	selected := first.background.entries["task"]
	first.background.mu.Unlock()
	err = first.DeleteSubagent(t.Context(), "session", "task")
	release()
	if err == nil || !strings.Contains(err.Error(), "result cleanup failed") || !strings.Contains(err.Error(), "receipt cleanup failed") {
		t.Fatalf("partial cleanup: %v", err)
	}
	if err = first.DeleteSubagent(t.Context(), "session", "task"); err == nil || !strings.Contains(err.Error(), "receipt cleanup failed") {
		t.Fatalf("retry acknowledged a receipt that still cannot be saved: %v", err)
	}
	if err = first.background.claimCoordinator(&coordinatorTurn{sessionID: "session", reviews: map[string]*backgroundEntry{"task": selected}}); err == nil {
		t.Fatal("deleted task still admitted")
	}
	guard, err := filelock.BackgroundOwner(filepath.Dir(statePath))
	if guard != nil {
		guard()
	}
	if !errors.Is(err, filelock.ErrSessionActive) {
		t.Fatalf("owner released with outstanding cleanup: %v", err)
	}
	check := func(r *testRuntime) {
		t.Helper()
		tasks, err := r.BackgroundTasks("session")
		if err != nil || len(tasks) != 0 {
			t.Fatalf("deleted receipt visible: %+v %v", tasks, err)
		}
		usage, err := r.BackgroundUsage("session")
		if err != nil || usage.TotalTokens != 37 {
			t.Fatalf("deleted task usage: %+v %v", usage, err)
		}
	}
	check(first)
	services.Sessions.BackgroundStatePath = func(string) string { return statePath }
	var review atomic.Bool
	services.Modes.Current = func() mode.ID { return mode.SuperAgent }
	services.Sessions.ResumeSession = func(string) error { return nil }
	second := newTestRuntime(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		if protocol.CoordinationFromContext(ctx).Notification {
			review.Store(true)
		}
		return "processed demand", nil
	}), services)
	defer testutil.Cleanup(t, second.Close)
	check(second)
	if _, err = second.background.ReadBackgroundResult(t.Context(), "session", protocol.ResultQuery{Ref: task.ResultRef, Limit: 100}); !errors.Is(err, protocol.ErrBackgroundResultNotFound) {
		t.Fatalf("old result is readable: %v", err)
	}
	// Losing the original owner with the fault still present leaves only the
	// old receipt and result on disk. The next owner must retire it once.
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	if err = second.ResumeSession("session"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id, err := second.background.QueueInput(ctx, core.Input{Text: "my next request"})
	if err != nil {
		t.Fatal(err)
	}
	if err = second.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	waitBackgroundOwnerReleased(t, second, "session")
	check(second)
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state backgroundstate.Snapshot
	if err = json.Unmarshal(data, &state); err != nil || len(state.Tasks) != 0 || state.RetiredUsage.TotalTokens != 37 || review.Load() {
		t.Fatalf("recovered scheduler: %+v, auto review %v, error %v", state, review.Load(), err)
	}
	_, err = second.background.Submit(ctx, protocol.BackgroundWork{ID: "task", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		t.Error("reused a deleted task ID")
		return protocol.BackgroundResult{}, nil
	}})
	if err == nil || !strings.Contains(err.Error(), "has been deleted") {
		t.Fatalf("resubmitting deleted task: %v", err)
	}
}

func TestTaskListDistinguishesRemoteAttemptFromLocalForegroundQueue(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes = api.ModesServices{Current: func() mode.ID { return mode.Standard }}
	var saved atomic.Pointer[api.SubagentSummary]
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) {
		if item := saved.Load(); item != nil {
			return []api.SubagentSummary{*item}, nil
		}
		return nil, nil
	}
	queued := protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "worker", SubAgentStatus: "queued"}
	ready := make(chan struct{})
	observer := newTestRuntime(api.RunnerFunc(func(ctx context.Context, _ string, host api.RunHost) (string, error) {
		host.Step(queued)
		close(ready)
		<-ctx.Done()
		return "", ctx.Err()
	}), services)
	defer testutil.Cleanup(t, observer.Close)
	other := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, other.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	observer.background.host.PublishStep("", queued, "session")
	_, err := other.background.Submit(ctx, protocol.BackgroundWork{
		ID: "worker", SessionID: "session", ReadOnly: true,
		Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			attempt := protocol.ExecutionFromContext(ctx).AttemptID
			saved.Store(&api.SubagentSummary{
				ID: "worker", SessionID: "session", Status: "completed", Recorded: true, Result: "done",
				LatestAttempt: &api.SubagentAttemptSummary{ID: attempt, Seq: 2, Status: "completed"}, UpdatedAt: time.Now(),
			})
			return protocol.BackgroundResult{Text: "done"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, other, "worker", "completed")
	waitBackgroundOwnerReleased(t, other, "session")
	// A late cancellation event from the observer's earlier admission must
	// lose even if the event arrives after the other window's durable commit.
	observer.background.host.PublishStep("", protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "worker", SubAgentStatus: "interrupted"}, "session")
	check := func(want string) {
		t.Helper()
		page, err := observer.Subagents(api.SubagentFilter{SessionID: "session", Limit: 5})
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("tasks = %+v, %v", page, err)
		}
		item := page.Items[0]
		if item.Status != want || item.LatestAttempt == nil || item.LatestAttempt.ID != saved.Load().LatestAttempt.ID || item.Result != "done" {
			t.Fatalf("wanted %q with remote result, got %+v", want, item)
		}
	}
	check("completed")
	id, err := observer.StartRun(ctx, core.Input{Text: "resume in foreground"})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, ready)
	check("queued")
	if err := observer.CancelRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := observer.WaitRun(ctx, id); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	check("interrupted")
}

func TestTaskListShowsRemoteAttemptBeforeFirstCheckpoint(t *testing.T) {
	t.Run("first attempt", func(t *testing.T) { checkRemoteAttemptBeforeCheckpoint(t, false) })
	t.Run("resumed attempt", func(t *testing.T) { checkRemoteAttemptBeforeCheckpoint(t, true) })
}

func checkRemoteAttemptBeforeCheckpoint(t *testing.T, resume bool) {
	t.Helper()
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	var stored []api.SubagentSummary
	if resume {
		stored = []api.SubagentSummary{{
			ID: "worker", SessionID: "session", Recorded: true, RunCount: 1, Status: "completed", Result: "previous answer",
			LatestAttempt: &api.SubagentAttemptSummary{ID: "previous", Seq: 1, Status: "completed", Result: "previous answer"},
		}}
	}
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) { return stored, nil }
	runner := api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil })
	owner, observer := newTestRuntime(runner, services), newTestRuntime(runner, services)
	defer testutil.Cleanup(t, owner.Close)
	defer testutil.Cleanup(t, observer.Close)
	if resume {
		b := owner.background
		release, err := b.Acquire("session")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		b.lockMutation()
		b.entries["worker"] = &backgroundEntry{Task: backgroundstate.Task{
			ID: "worker", SessionID: "session", ResultVersion: 1, Status: "completed", Delivery: "delivered", AttemptSeq: 1, AttemptID: "previous",
		}}
		b.order = append(b.order, "worker")
		b.unlockMutation()
	}

	started, finish := make(chan struct{}), make(chan struct{})
	preflightErr := errors.New("workspace changed before worker setup")
	_, err := owner.background.Submit(t.Context(), protocol.BackgroundWork{
		ID: "worker", SessionID: "session", Title: "Inspect workspace", Prompt: "Inspect project state", Profile: "executor", ReadOnly: true,
		Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			close(started)
			select {
			case <-finish:
				return protocol.BackgroundResult{}, preflightErr
			case <-ctx.Done():
				return protocol.BackgroundResult{}, ctx.Err()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	check := func(rt *testRuntime, want core.BackgroundTask) {
		t.Helper()
		page, err := rt.Subagents(api.SubagentFilter{SessionID: "session", Status: want.Status, Limit: 1})
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("task missing for %q: %+v, %v", want.Status, page, err)
		}
		item := page.Items[0]
		if item.Recorded != resume || item.Title != want.Title || item.Prompt != want.Prompt || item.Error != want.Error || item.Result != want.Result ||
			item.RunCount != want.AttemptSeq || item.LatestAttempt == nil || item.LatestAttempt.ID != want.AttemptID || item.LatestAttempt.Status != want.Status ||
			item.LatestAttempt.Prompt != want.Prompt || item.LatestAttempt.Result != want.Result {
			t.Fatalf("list row %+v, attempt %+v, receipt %+v", item, item.LatestAttempt, want)
		}
	}
	current := waitBackgroundStatus(t, owner, "worker", "running")
	check(observer, current)
	check(owner, current)
	close(finish)
	failed := waitBackgroundStatus(t, owner, "worker", "failed")
	if !strings.Contains(failed.Error, preflightErr.Error()) {
		t.Fatalf("unexpected failure: %+v", failed)
	}
	check(observer, failed)
	check(owner, failed)
}

type demandAdmissionBarrier struct {
	coordinatedTestWriter
	enter chan struct{}
	ready chan struct{}
}

func (w *demandAdmissionBarrier) BeginSubmission(ctx context.Context, _ string) (context.Context, func(), error) {
	select {
	case w.enter <- struct{}{}:
	case <-ctx.Done():
		return ctx, nil, ctx.Err()
	}
	select {
	case <-w.ready:
		return ctx, func() {}, nil
	case <-ctx.Done():
		return ctx, nil, ctx.Err()
	}
}

func newTransferredDemandRuntime(t *testing.T, writer api.Runner) (*testRuntime, func() core.RunID) {
	t.Helper()
	services := testsupport.Services(t.TempDir())
	var super atomic.Bool
	services.Modes.Current = func() mode.ID {
		if super.Load() {
			return mode.SuperAgent
		}
		return mode.Plan
	}
	rt := newTestRuntime(writer, services)
	t.Cleanup(func() { testutil.Cleanup(t, rt.Close) })
	return rt, func() core.RunID {
		t.Helper()
		id, err := rt.background.QueueInput(t.Context(), core.Input{Text: "outline the next chapter"})
		if err != nil {
			t.Fatal(err)
		}
		waitBackgroundOwnerReleased(t, rt, "session")
		super.Store(true)
		rt.background.Signal()
		return id
	}
}

func TestDiscardTransferredDemandWhileWaitingForAdmission(t *testing.T) {
	writer := &demandAdmissionBarrier{enter: make(chan struct{}, 1), ready: make(chan struct{})}
	rt, transfer := newTransferredDemandRuntime(t, writer)
	release := sync.OnceFunc(func() { close(writer.ready) })
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id := transfer()
	testsupport.Await(t, writer.enter)
	if err := rt.DiscardBackgroundDemand(ctx, "session", id); err != nil {
		t.Fatal(err)
	}
	release()
	if err := rt.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	waitBackgroundOwnerReleased(t, rt, "session")
	receipts, err := rt.BackgroundDemands("session")
	if err != nil || len(receipts) != 1 || receipts[0].Status != "cancelled" || writer.modelCalls.Load() != 0 {
		t.Fatalf("discarded demand executed: calls=%d receipts=%+v err=%v", writer.modelCalls.Load(), receipts, err)
	}
}

func TestResumeTransferredDemandWhileAutomaticResumeStarts(t *testing.T) {
	writer := &coordinatedTestWriter{}
	rt, transfer := newTransferredDemandRuntime(t, writer)
	started, ready := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(ready) })
	defer release()
	run := rt.background.host.RunCoordinator
	pause := sync.OnceFunc(func() {
		close(started)
		<-ready
	})
	rt.background.host.RunCoordinator = func(ctx, lifetime context.Context, input core.Input, admission coordination.Admission) (coordination.Outcome, error) {
		pause()
		return run(ctx, lifetime, input, admission)
	}
	id := transfer()
	testsupport.Await(t, started)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	original := rt.background.DemandDone(id)
	if err := rt.ResumeBackgroundDemand(ctx, "session", id); err == nil {
		t.Error("manual resume accepted a second admission for the same demand")
	}
	if original == nil || rt.background.DemandDone(id) != original {
		t.Error("manual resume changed the pending input's completion channel")
	}
	release()
	testsupport.Await(t, original)
	waitBackgroundOwnerReleased(t, rt, "session")
	receipts, err := rt.BackgroundDemands("session")
	if err != nil || len(receipts) != 1 || receipts[0].Status != "done" || writer.modelCalls.Load() != 1 {
		t.Fatalf("resumed demand: calls=%d receipts=%+v err=%v", writer.modelCalls.Load(), receipts, err)
	}
}

func TestWaitingTaskAfterProcessRestart(t *testing.T) {
	const fixture = "NEKOCODE_WAITING_TASK_CRASH_ROOT"
	for _, kind := range []string{"question", "approval"} {
		t.Run(kind, func(t *testing.T) {
			root := os.Getenv(fixture)
			child := root != ""
			if !child {
				root = t.TempDir()
				cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWaitingTaskAfterProcessRestart$/^"+kind+"$")
				cmd.Env = append(os.Environ(), fixture+"="+root)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("worker process: %v\n%s", err, output)
				}
			}
			services := testsupport.Services(root)
			services.Modes.Current = func() mode.ID { return mode.Standard }
			services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) { return nil, nil }
			rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
				return "", errors.New("unexpected foreground run")
			}), services)
			defer testutil.Cleanup(t, rt.Close)
			task := func() api.SubagentSummary {
				t.Helper()
				page, err := rt.Subagents(api.SubagentFilter{SessionID: "session", Limit: 5, PrioritizeActive: true})
				if err != nil || len(page.Items) != 1 || page.Items[0].LatestAttempt == nil {
					t.Fatalf("task list: %+v, %v", page, err)
				}
				return page.Items[0]
			}
			question := protocol.QuestionRequest{Questions: []protocol.QuestionItem{{Question: "Continue?", Custom: true}}}
			approval := protocol.ConfirmRequest{ToolName: "read", Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("read")}
			path := filepath.Join(root, "observed.json")
			var observed struct{ Request, Attempt string }
			if child {
				_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "worker", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, h protocol.BackgroundHost) (protocol.BackgroundResult, error) {
					if kind == "question" {
						h.Ask(question)
					} else {
						h.Confirm(approval)
					}
					return protocol.BackgroundResult{}, ctx.Err()
				}})
				if err != nil {
					t.Fatal(err)
				}
				waitBackgroundStatus(t, rt, "worker", "waiting_"+kind)
				row := task()
				if row.Status != "waiting_"+kind || row.LatestAttempt.ID == "" {
					t.Fatalf("live decision missing: %+v", row)
				}
				observed.Attempt = row.LatestAttempt.ID
				if kind == "question" {
					observed.Request = rt.background.host.Questions.Pending()[0].ID
				} else {
					observed.Request = rt.background.host.Approvals.Pending()[0].ID
				}
				data, err := json.Marshal(observed)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				os.Exit(0) // leave the worker blocked without a graceful shutdown
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &observed); err != nil {
				t.Fatal(err)
			}
			row := task()
			if row.Status != "interrupted" || row.LatestAttempt.ID != observed.Attempt || row.Error == "" {
				t.Fatalf("recovery lost interruption or attempt identity: %+v", row)
			}
			qs, as := rt.background.host.Questions, rt.background.host.Approvals
			if len(qs.Pending())+len(as.Pending()) != 0 {
				t.Fatal("recovered an expired request")
			}
			if kind == "question" {
				wait := qs.RegisterForRun("new", question)
				current := qs.Pending()[0].ID
				if err := rt.AnswerQuestion(t.Context(), observed.Request, protocol.QuestionReply{Rejected: true}); err == nil {
					t.Fatal("old reply matched the new question")
				}
				if err := rt.AnswerQuestion(t.Context(), current, protocol.QuestionReply{Answers: [][]string{{"yes"}}}); err != nil || wait().Rejected {
					t.Fatalf("new question failed: %v", err)
				}
			} else {
				wait := as.RegisterForRun("new", approval)
				current := as.Pending()[0].ID
				if err := rt.DecideApproval(t.Context(), observed.Request, core.ApprovalDecision{}); err == nil {
					t.Fatal("old reply matched the new approval")
				}
				if err := rt.DecideApproval(t.Context(), current, core.ApprovalDecision{Allowed: true}); err != nil || !wait().Allowed {
					t.Fatalf("new approval failed: %v", err)
				}
			}
		})
	}
}
