package background

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nekocode/internal/testutil"
	"nekocode/runtime/api"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/scheduler"
	"nekocode/runtime/internal/sessionlease"
	"nekocode/runtime/internal/testsupport"
)

func TestLocalActivityKeepsTransferredWaitersOutOfDispatch(t *testing.T) {
	b := &Service{host: storageHost(t.TempDir())}
	check := func(label string, work, retained bool) {
		t.Helper()
		goal, err := b.GoalBusy("s")
		if err != nil || goal != work || b.Busy() != work || b.Busy("other", "s") != work || b.SessionBusy("s") != retained {
			t.Fatalf("%s: goal=%v err=%v busy=%v retained=%v", label, goal, err, b.Busy(), b.SessionBusy("s"))
		}
		if b.Busy("other") || b.SessionBusy("other") {
			t.Fatalf("%s leaked activity to another session", label)
		}
	}
	in := &backgroundInput{sessionID: "s"}
	b.inputs = inputQueue{in}
	check("queued", true, true)
	in.handedOff = true
	check("transferred", false, true)
	b.inputs = nil
	e := &backgroundEntry{Task: backgroundstate.Task{SessionID: "s", Status: "completed"}}
	b.entries = map[string]*backgroundEntry{"worker": e}
	check("awaiting review", false, false)
	e.publishingQueue = true
	check("publishing", true, true)
	e.publishingQueue = false
	e.cancel = func() {}
	check("releasing slot", true, true)
	e.cancel = nil
	b.coordinator = &coordinatorTurn{sessionID: "s"}
	check("coordinator", true, true)
}

func TestGoalBusyFollowsRemoteOwnerAndReceipt(t *testing.T) {
	b := &Service{host: storageHost(t.TempDir())}
	path := b.path("s")
	owner, err := sessionlease.Acquire(path)
	testutil.Check(t, err)
	defer owner.Close()
	check := func(label string, want bool) {
		t.Helper()
		if got, err := b.GoalBusy("s"); err != nil || got != want {
			t.Fatalf("%s: goal busy=%v, want %v, err=%v", label, got, want, err)
		}
	}
	d := backgroundstate.Demand{ID: "queued_note", SessionID: "s", Input: core.Input{Text: "request"}}
	for _, status := range []string{"pending", "queued", "claimed", "interrupted", "done", "cancelled", "failed"} {
		d.Status = status
		state := backgroundstate.Snapshot{Demands: []backgroundstate.Demand{d}}
		testutil.Check(t, state.Save(path))
		check(status, status == "queued" || status == "claimed")
	}
	task := backgroundstate.Task{ID: "worker", SessionID: "s", ResultVersion: 1, Status: "completed"}
	for _, delivery := range []string{"", "failed", "delivered", "stopped", "claimed"} {
		task.SetDelivery(delivery)
		state := backgroundstate.Snapshot{Tasks: []backgroundstate.Task{task}}
		testutil.Check(t, state.Save(path))
		check(delivery, delivery == "claimed")
	}
	owner.Close()
	check("orphaned claim", false)
}

func TestReviewRetryRequiresIdleAttemptAndOriginalBudget(t *testing.T) {
	b := &Service{}
	b.host.EnsureOpen = func() error { return nil }
	release, err := b.Acquire("s")
	testutil.Check(t, err)
	defer release()
	task := backgroundstate.Task{ID: "worker", SessionID: "s", ResultVersion: 1, Status: "completed", Delivery: "failed"}
	e := &backgroundEntry{Task: task}
	b.entries[task.ID], b.order = e, []string{task.ID}
	check := func(label string) {
		t.Helper()
		if err := b.RetryBackgroundNotification(t.Context(), "s", task.ID); err == nil || e.Delivery != "failed" {
			t.Fatalf("%s reopened delivery %q, err=%v", label, e.Delivery, err)
		}
	}
	e.publishingQueue = true
	check("publishing")
	e.publishingQueue = false
	e.Status = "running"
	check("active")
	e.Status = "completed"
	e.SetDelivery("delivered")
	if err := b.RetryBackgroundNotification(t.Context(), "s", task.ID); err == nil || e.Delivery != "delivered" {
		t.Fatal("reopened acknowledged delivery")
	}
	e.SetDelivery("failed")
	e.BudgetBinding = "connection"
	check("detached")
	e.BudgetBinding = ""
	testutil.Check(t, b.RetryBackgroundNotification(t.Context(), "s", task.ID))
	if !e.review().Ready("s") {
		t.Fatal("retry did not make the report claimable")
	}
}

func TestRestoredReviewWaitsForCapableHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		services := testsupport.Services(t.TempDir())
		services.Sessions.ResumeSession = func(string) error { return nil }
		path := services.Sessions.BackgroundStatePath("session")
		state := backgroundstate.Snapshot{Tasks: []backgroundstate.Task{{
			ID: "done", SessionID: "session", Status: "completed", ResultVersion: 1, Result: "ready",
		}}}
		if err := state.Save(path); err != nil {
			t.Fatal(err)
		}
		restore := func(services api.ServiceGroups, want string, attempts int) {
			t.Helper()
			rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
				return "reviewed", nil
			}), services)
			defer testutil.Cleanup(t, rt.Close)
			if err := rt.ResumeSession("session"); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			saved, err := backgroundstate.Load(path, "session", backgroundstate.Recovery{})
			if err != nil || len(saved.Tasks) != 1 {
				t.Fatalf("load review: %v (%d tasks)", err, len(saved.Tasks))
			}
			task := saved.Tasks[0]
			if task.Activity().DeliveryStatus() != want || task.DeliveryAttempts != attempts {
				t.Fatalf("delivery = %s after %d attempts, want %s after %d", task.Activity().DeliveryStatus(), task.DeliveryAttempts, want, attempts)
			}
		}
		readOnly := services
		readOnly.Modes.Resolve = nil
		restore(readOnly, "pending", 0)
		restore(services, "delivered", 1)
	})
}

func TestBackgroundQueryDoesNotWakeCoordinator(t *testing.T) {
	ran := make(chan struct{}, 1)
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		ran <- struct{}{}
		return "", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	b := rt.background
	b.mu.Lock()
	b.entries["done"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "done", SessionID: "session", Status: "completed", Result: "evidence"}}
	b.order = append(b.order, "done")
	b.mu.Unlock()
	if _, err := rt.BackgroundTasks("session"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ran:
		t.Fatal("receipt query started a model turn")
	case <-time.After(100 * time.Millisecond):
	}
	// Explicit activation must still deliver the saved notification.
	b.Signal()
	testsupport.Await(t, ran)
}

func TestBackgroundReviewAdmissionFailureIsVisibleAndNotReplayed(t *testing.T) {
	root := t.TempDir()
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("recording failure must prevent execution")
		return "", nil
	}), testsupport.Services(root))
	defer testutil.Cleanup(t, rt.Close)
	if err := rt.EnableEventRecording(root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "session"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "session", "runs"), []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	events, err := rt.Events(ctx, core.EventFilter{Types: []core.EventType{core.EventSystemMessage}})
	if err != nil {
		t.Fatal(err)
	}
	b := rt.background
	b.mu.Lock()
	b.entries["done"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "done", SessionID: "session", Status: "completed", Result: "evidence"}}
	b.order = append(b.order, "done")
	b.mu.Unlock()
	b.Signal()
	select {
	case <-events:
	case <-ctx.Done():
		t.Fatal("review admission failure was silent")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries["done"].Delivery != "failed" || b.entries["done"].Activity().DeliverySettled() {
		t.Fatalf("failed review must remain available for explicit recovery: %+v", b.entries["done"])
	}
}

func TestBackgroundCoordinatorReleaseAlwaysWakes(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	turn := &coordinatorTurn{sessionID: "session", ctx: ctx, cancel: cancel, retry: &scheduler.Backoff{}}
	b := &Service{coordinator: turn, wake: make(chan struct{}, 1)}
	b.host.RunCoordinator = func(context.Context, context.Context, core.Input, coordination.Admission) (coordination.Outcome, error) {
		return coordination.Completed, nil
	}
	b.wg.Add(1)
	b.runCoordinator(turn)
	if b.coordinator != nil || ctx.Err() == nil {
		t.Fatal("coordinator reservation was retained")
	}
	select {
	case <-b.wake:
	default:
		t.Fatal("released reservation lost pending work wake")
	}
}

func TestCoordinatorRetryOnlyDelaysItsOwnDemand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		services := testsupport.Services(t.TempDir())
		services.Sessions.BackgroundStatePath = nil
		session := "one"
		services.Sessions.CurrentSessionID = func() string { return session }
		rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
		defer testutil.Cleanup(t, rt.Close)
		b := rt.background
		calls := make(chan string, 8)
		b.host.RunCoordinator = func(_ context.Context, _ context.Context, input core.Input, admission coordination.Admission) (coordination.Outcome, error) {
			calls <- input.Text
			if input.Text == "cancel" || input.Text == "first" && len(calls) == 1 {
				return coordination.Retry, nil
			}
			return coordination.Completed, admission.Claim()
		}
		queue := func(text string) core.RunID {
			t.Helper()
			id, err := b.QueueInput(t.Context(), core.Input{Text: text})
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			return id
		}
		first := queue("first")
		done := b.DemandDone(first)
		queue("second")
		if done == nil || b.DemandDone(first) != done || len(calls) != 1 {
			t.Fatal("retry lost its waiter or queue order")
		}
		session = "two"
		queue("other")
		if len(calls) != 2 {
			t.Fatal("one session's retry stalled another")
		}
		session = "one"
		b.Signal()
		synctest.Wait()
		time.Sleep(scheduler.RetryMin - time.Nanosecond)
		synctest.Wait()
		if len(calls) != 2 {
			t.Fatal("unrelated wake bypassed backoff")
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if len(calls) != 4 || b.Busy() {
			t.Fatalf("queue did not drain after %d attempts", len(calls))
		}
		for _, want := range []string{"first", "other", "first", "second"} {
			if got := <-calls; got != want {
				t.Fatalf("queued input = %q, want %q", got, want)
			}
		}
		select {
		case <-done:
		default:
			t.Fatal("retried input did not release its original waiter")
		}
		blocked := queue("cancel")
		queue("next")
		if err := rt.CancelRun(t.Context(), blocked); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(calls) != 2 || <-calls != "cancel" || <-calls != "next" || b.Busy() {
			t.Fatal("cancelled retry stalled the next queued demand")
		}
	})
}

func TestCoordinatorRetriesTransientClaimWrite(t *testing.T) {
	for _, demand := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued-demand-%t", demand), func(t *testing.T) {
			root := t.TempDir()
			tmpFile := filepath.Join(root, "file")
			if err := os.WriteFile(tmpFile, nil, 0600); err != nil {
				t.Fatal(err)
			}
			services := testsupport.Services(root)
			path := services.Sessions.BackgroundStatePath
			var failNext atomic.Bool
			services.Sessions.BackgroundStatePath = func(id string) string {
				if failNext.CompareAndSwap(true, false) {
					return filepath.Join(tmpFile, "background.json")
				}
				return path(id)
			}
			ran := make(chan struct{}, 1)
			rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { ran <- struct{}{}; return "ok", nil }), services)
			defer testutil.Cleanup(t, rt.Close)
			b := rt.background
			if err := b.load("session"); err != nil {
				t.Fatal(err)
			}
			if demand {
				// Hold admission so the input is queued before the failing claim.
				rt.background.host.Gate.Lock()
				_, err := rt.background.QueueInput(t.Context(), core.Input{Text: "queued"})
				failNext.Store(true)
				rt.background.host.Gate.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			} else {
				b.mu.Lock()
				b.entries["result"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "result", SessionID: "session", Status: "completed", Result: "ready"}}
				b.order = append(b.order, "result")
				failNext.Store(true)
				b.mu.Unlock()
				b.Signal()
			}
			select {
			case <-ran:
			case <-time.After(2 * time.Second):
				t.Fatal("ready work stranded after one failed claim write")
			}
			if failNext.Load() {
				t.Fatal("failure was not exercised")
			}
		})
	}
}

func TestReviewSettlementHonorsClaimOwnershipAndReceiptWrite(t *testing.T) {
	for _, failWrite := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail-write-%t", failWrite), func(t *testing.T) {
			root := t.TempDir()
			if failWrite {
				root = filepath.Join(root, "blocked")
				if err := os.WriteFile(root, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			b := &Service{host: storageHost(root),
				order: []string{"current", "replaced", "stopped", "delivered"}, entries: make(map[string]*backgroundEntry)}
			claimed := make(map[string]*backgroundEntry)
			for _, id := range b.order {
				e := &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: id, SessionID: "session", Delivery: "claimed"}}
				b.entries[id], claimed[id] = e, e
			}
			replacement := *b.entries["replaced"]
			b.entries["replaced"] = &replacement
			b.entries["stopped"].Delivery = "stopped"
			b.entries["delivered"].SetDelivery("delivered")

			b.lockMutation()
			err := b.settleReviewsLocked("session", claimed, coordination.Completed, "")
			b.unlockMutation()
			current := b.entries["current"]
			if failWrite {
				if err == nil || current.Activity().DeliverySettled() || current.Delivery != "failed" {
					t.Fatalf("failed receipt write: task=%+v error=%v", current, err)
				}
			} else if err != nil || !current.Activity().DeliverySettled() || current.Delivery != "delivered" {
				t.Fatalf("completion: task=%+v error=%v", current, err)
			}
			if !b.entries["delivered"].Activity().DeliverySettled() || b.entries["delivered"].DeliveryError != "" {
				t.Fatal("settlement rewrote acknowledged delivery")
			}
			if replacement.Delivery != "claimed" || replacement.Activity().DeliverySettled() || b.entries["stopped"].Delivery != "stopped" || !b.entries["stopped"].Activity().DeliverySettled() {
				t.Fatal("settlement modified a replaced or stopped claim")
			}
		})
	}
}

func TestLateDemandSettlementKeepsCurrentWaiter(t *testing.T) {
	for _, outcome := range []coordination.Outcome{coordination.Completed, coordination.Retry, coordination.Interrupted} {
		d := &backgroundstate.Demand{ID: "queued_reused", SessionID: "session", Status: "queued", Input: core.Input{Text: "next"}}
		ctx, cancel := context.WithCancel(t.Context())
		old := &backgroundInput{id: d.ID, sessionID: d.SessionID, ctx: ctx, cancel: cancel, done: make(chan struct{})}
		cancel()
		current := &backgroundInput{id: d.ID, sessionID: d.SessionID, done: make(chan struct{})}
		b := &Service{host: storageHost(t.TempDir()), demandOrder: []core.RunID{d.ID}, demands: map[core.RunID]*backgroundstate.Demand{d.ID: d},
			inputs: []*backgroundInput{current}}
		b.lockMutation()
		err := b.settleDemandLocked(old, outcome, "late")
		b.unlockMutation()
		if err != nil || d.Status != "queued" || len(b.inputs) != 1 || b.DemandDone(d.ID) != current.done {
			t.Errorf("late outcome %v changed the replacement: status=%s inputs=%d err=%v", outcome, d.Status, len(b.inputs), err)
		}
	}
}

func TestDemandReceiptFailureReleasesClaim(t *testing.T) {
	root := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(root, nil, 0600); err != nil {
		t.Fatal(err)
	}
	demand := &backgroundstate.Demand{ID: "queued_test", SessionID: "session", Status: "claimed"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input := &backgroundInput{id: demand.ID, sessionID: demand.SessionID, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	b := &Service{host: storageHost(root), demandOrder: []core.RunID{demand.ID},
		demands: map[core.RunID]*backgroundstate.Demand{demand.ID: demand}, inputs: inputQueue{input}}
	b.lockMutation()
	err := b.settleDemandLocked(input, coordination.Completed, "")
	b.unlockMutation()
	if err == nil || demand.Status != "interrupted" || demand.Error == "" || len(b.inputs) != 0 {
		t.Fatalf("receipt could not be inspected or discarded after the write failure: %+v, err=%v", demand, err)
	}
}

func TestRecoveredClaimRequiresExplicitReviewRetry(t *testing.T) {
	root := t.TempDir()
	services := testsupport.Services(root)
	task := backgroundstate.Task{ID: "done", SessionID: "session", Status: "completed", ResultVersion: 1, Result: "ready"}
	task.ClaimDelivery()
	state := backgroundstate.Snapshot{Tasks: []backgroundstate.Task{task}}
	if err := state.Save(services.Sessions.BackgroundStatePath("session")); err != nil {
		t.Fatal(err)
	}
	checkRecoveredReview(t, root)
}

// Stop a separate process after the real foreground runtime publishes the
// answer but before control returns to the scheduler to settle the claim.
func TestPublishedReviewCrashBeforeReceipt(t *testing.T) {
	const env = "NEKOCODE_TEST_REVIEW_CRASH_DIR"
	const published = 73
	if root := os.Getenv(env); root != "" {
		services := testsupport.Services(root)
		services.Sessions.ResumeSession = func(string) error { return nil }
		rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
			return "published review", nil
		}), services)
		run := rt.background.host.RunCoordinator
		rt.background.host.RunCoordinator = func(ctx, lifetime context.Context, input core.Input, admission coordination.Admission) (coordination.Outcome, error) {
			outcome, err := run(ctx, lifetime, input, admission)
			if err == nil && outcome == coordination.Completed {
				for _, ev := range rt.EventHistory(core.EventFilter{Types: []core.EventType{core.EventRunDone}}) {
					if result, ok := ev.Payload.(core.RunResult); ok && result.Output == "published review" {
						os.Exit(published)
					}
				}
			}
			panic(fmt.Sprintf("expected completed review before receipt, got %v: %v", outcome, err))
		}
		if err := rt.ResumeSession("session"); err != nil {
			t.Fatal(err)
		}
		<-time.After(10 * time.Second)
		t.Fatal("review never reached settlement")
	}
	root := t.TempDir()
	task := backgroundstate.Task{ID: "done", SessionID: "session", Status: "completed", ResultVersion: 1, Result: "ready"}
	state := backgroundstate.Snapshot{Tasks: []backgroundstate.Task{task}}
	if err := state.Save(testsupport.Services(root).Sessions.BackgroundStatePath("session")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPublishedReviewCrashBeforeReceipt$")
	cmd.Env = append(os.Environ(), env+"="+root)
	output, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != published {
		t.Fatalf("unexpected exit: %v\n%s", err, output)
	}
	checkRecoveredReview(t, root)
}

func checkRecoveredReview(t *testing.T, root string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		services := testsupport.Services(root)
		services.Sessions.ResumeSession = func(string) error { return nil }
		path := services.Sessions.BackgroundStatePath("session")
		var turns atomic.Int32
		rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
			turns.Add(1)
			return "reviewed", nil
		}), services)
		defer testutil.Cleanup(t, rt.Close)
		if err := rt.ResumeSession("session"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		// A read-only observer can project recovery without owning the snapshot.
		view, err := rt.BackgroundTasks("session")
		if err != nil || len(view) != 1 || view[0].Delivery != "failed" || view[0].DeliveryError == "" || turns.Load() != 0 {
			t.Errorf("unexpected recovery view %v, err=%v, turns=%d", view, err, turns.Load())
		}
		load := func() backgroundstate.Task {
			t.Helper()
			saved, err := backgroundstate.Load(path, "session", backgroundstate.Recovery{})
			if err != nil || len(saved.Tasks) != 1 {
				t.Fatalf("saved tasks: %v (%d)", err, len(saved.Tasks))
			}
			return saved.Tasks[0]
		}
		if got := load(); got.Delivery != "claimed" {
			t.Fatalf("observer rewrote claim as %q", got.Delivery)
		}
		release, err := rt.background.Acquire("session")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		check := func(delivery string, attempts int, calls int32) {
			t.Helper()
			synctest.Wait()
			tasks, err := rt.BackgroundTasks("session")
			if err != nil || len(tasks) != 1 {
				t.Fatalf("tasks: %v (%d)", err, len(tasks))
			}
			got := tasks[0]
			if got.Status != "completed" || got.Delivery != delivery || got.DeliveryAttempts != attempts || turns.Load() != calls || got.AwaitingNotification() {
				t.Fatalf("delivery=%s attempts=%d turns=%d status=%s", got.Delivery, got.DeliveryAttempts, turns.Load(), got.Status)
			}
			if (got.DeliveryError != "") != (delivery == "failed") {
				t.Errorf("%s review diagnostic = %q", delivery, got.DeliveryError)
			}
			if s := load(); s.Delivery != got.Delivery || s.DeliveryAttempts != attempts || s.DeliveryError != got.DeliveryError || s.Result != "ready" {
				t.Errorf("saved receipt differs from view or lost result: %+v", s)
			}
		}
		check("failed", 1, 0)
		if err := rt.RetryBackgroundNotification(t.Context(), "session", "done"); err != nil {
			t.Fatal(err)
		}
		check("delivered", 2, 1)
	})
}

func TestCoordinatorClaimRequiresCompleteSnapshot(t *testing.T) {
	for _, kind := range []string{"demand", "reviews"} {
		t.Run(kind, func(t *testing.T) {
			// A map entry missing from the ordered snapshot must not be acknowledged.
			d := &backgroundstate.Demand{ID: "queued_in", SessionID: "session", Status: "queued", Input: core.Input{Text: "work"}}
			in := &backgroundInput{id: d.ID, sessionID: d.SessionID}
			b := &Service{host: storageHost(t.TempDir()), demands: map[core.RunID]*backgroundstate.Demand{d.ID: d},
				inputs: inputQueue{in}, entries: make(map[string]*backgroundEntry)}
			var claimed map[string]*backgroundEntry
			if kind == "reviews" {
				in = nil
				for _, id := range []string{"one", "two"} {
					b.entries[id] = &backgroundEntry{Task: backgroundstate.Task{ID: id, SessionID: "session", ResultVersion: 1, Status: "completed", DeliveryAttempts: 2}}
				}
				b.order = []string{"one"}
				claimed = b.entries
			}
			if err := b.claimCoordinator(&coordinatorTurn{sessionID: "session", demand: in, reviews: claimed}); err == nil {
				t.Fatal("claim succeeded without a complete durable receipt")
			}
			if d.Status != "queued" {
				t.Fatal(d.Status)
			}
			for _, e := range claimed {
				if e.Delivery != "" || e.DeliveryAttempts != 2 {
					t.Fatalf("partial claim for %s", e.ID)
				}
			}
			if _, err := os.Stat(b.path("session")); !os.IsNotExist(err) {
				t.Fatalf("unexpected snapshot: %v", err)
			}
		})
	}
}

func TestWaitRunDuringShutdownWaitsForAdmittedDemand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
			close(started)
			<-ctx.Done()
			<-release
			return "", ctx.Err()
		}), testsupport.Services(t.TempDir()))
		defer testutil.Cleanup(t, rt.Close)
		id, err := rt.background.QueueInput(t.Context(), core.Input{Text: "queued"})
		if err != nil {
			t.Fatal(err)
		}
		testsupport.Await(t, started)
		waited, closed := make(chan error, 1), make(chan error, 1)
		go func() { waited <- rt.WaitRun(t.Context(), id) }()
		synctest.Wait()
		go func() { closed <- rt.Close() }()
		synctest.Wait()
		if len(waited) != 0 {
			t.Error("WaitRun returned while the admitted runner was still cleaning up")
		}
		close(release)
		if err := <-waited; err != nil {
			t.Fatal(err)
		}
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
	})
}
