package background

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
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

// Stall storage at its path boundary rather than relying on disk speed.
func stalledBackgroundStorage(t *testing.T) (api.ServiceGroups, *atomic.Bool, <-chan struct{}, func()) {
	t.Helper()
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	path := services.Sessions.BackgroundStatePath
	var armed atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	services.Sessions.BackgroundStatePath = func(id string) string {
		if armed.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		return path(id)
	}
	t.Cleanup(unblock)
	return services, &armed, entered, unblock
}

func TestBackgroundSnapshotWriteDoesNotBlockReadsProgressOrCancellation(t *testing.T) {
	services, armed, entered, unblock := stalledBackgroundStorage(t)
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	defer unblock()
	b := rt.background
	if err := b.load("session"); err != nil {
		t.Fatal(err)
	}
	workerCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.mu.Lock()
	b.entries["worker"] = &backgroundEntry{interactionID: "scope", cancel: cancel, Task: backgroundstate.Task{ResultVersion: 1, ID: "worker", SessionID: "session", Status: "running"}}
	b.entries["queued"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "queued", SessionID: "session", Status: "queued"}}
	b.order = []string{"worker", "queued"}
	b.mu.Unlock()
	armed.Store(true)
	written := make(chan error, 1)
	go func() { written <- rt.AppendBackgroundTask(t.Context(), "session", "queued", "more detail") }()
	testsupport.Await(t, entered)
	responsive := make(chan error, 1)
	go func() {
		tasks, err := rt.BackgroundTasks("session")
		if err != nil {
			responsive <- err
			return
		}
		for _, task := range tasks {
			if task.ID == "queued" && len(task.PendingUpdates) != 0 {
				responsive <- errors.New("an uncommitted update became visible")
				return
			}
		}
		(backgroundHost{tasks: rt.background, ctx: workerCtx, id: "worker", sessionID: "session", interactionID: "scope"}).Step(protocol.StepEvent{Action: protocol.StepActionSubAgentUpdate})
		responsive <- rt.CancelBackgroundTask(t.Context(), "session", "worker")
	}()
	select {
	case err := <-responsive:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Error("snapshot storage blocked state reads, progress or cancellation")
	}
	if workerCtx.Err() == nil {
		t.Error("running worker did not receive cancellation while storage was stalled")
	}
	unblock()
	if err := <-written; err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundResultCommitDoesNotBlockAnotherWorkerCancellation(t *testing.T) {
	services, armed, entered, unblock := stalledBackgroundStorage(t)
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	defer unblock()
	finish, started, cancelled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "finishing", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		select {
		case <-finish:
		case <-ctx.Done():
			return protocol.BackgroundResult{}, ctx.Err()
		}
		return protocol.BackgroundResult{Text: "committed result"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "worker", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		return protocol.BackgroundResult{}, ctx.Err()
	}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	armed.Store(true)
	close(finish)
	testsupport.Await(t, entered)
	responsive := make(chan error, 1)
	go func() {
		// Completion already owns this attempt; cancellation cannot rewrite its
		// canonical outcome even while its result file is being committed.
		if err := rt.CancelBackgroundTask(t.Context(), "session", "finishing"); err != nil {
			responsive <- err
			return
		}
		responsive <- rt.CancelBackgroundTask(t.Context(), "session", "worker")
	}()
	select {
	case err := <-responsive:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Error("result commit blocked cancellation of an independent worker")
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Error("worker kept running during result commit")
	}
	unblock()
	task := waitBackgroundStatus(t, rt, "finishing", "completed")
	page, err := rt.background.ReadBackgroundResult(t.Context(), "session", protocol.ResultQuery{ID: task.ID, Ref: task.ResultRef, Limit: 100})
	if err != nil || page.Content != "committed result" {
		t.Fatalf("lost committed result: %+v %v", page, err)
	}
	waitBackgroundStatus(t, rt, "worker", "interrupted")
}

func TestStopSignalsWorkersBeforeWaitingForSnapshotStorage(t *testing.T) {
	services, armed, entered, unblock := stalledBackgroundStorage(t)
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	defer unblock()
	b := rt.background
	if err := b.load("session"); err != nil {
		t.Fatal(err)
	}
	workerCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.mu.Lock()
	b.entries["worker"] = &backgroundEntry{cancel: cancel, Task: backgroundstate.Task{ResultVersion: 1, ID: "worker", SessionID: "session", Status: "running"}}
	b.entries["queued"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "queued", SessionID: "session", Status: "queued"}}
	b.order = []string{"worker", "queued"}
	b.mu.Unlock()
	armed.Store(true)
	written := make(chan error, 1)
	go func() { written <- rt.AppendBackgroundTask(t.Context(), "session", "queued", "more detail") }()
	testsupport.Await(t, entered)
	stopped := make(chan error, 1)
	go func() { stopped <- rt.StopBackgroundTasks(t.Context(), "session") }()
	select {
	case <-workerCtx.Done():
	case <-time.After(time.Second):
		t.Error("stop waited for storage before signalling the worker")
	}
	unblock()
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "queued", "interrupted")
}

func TestTaskReceiptPreservesProgressDuringStorage(t *testing.T) {
	e := &backgroundEntry{Task: backgroundstate.Task{ID: "worker", SessionID: "session", Status: "running", AttemptSeq: 1, ResultVersion: 1}}
	b := &Service{entries: map[string]*backgroundEntry{e.ID: e}}
	b.lockMutation()
	defer b.unlockMutation()
	next := e.Task
	next.UpdateSequence = 1
	next.PendingUpdates = []string{"more detail"}
	if err := b.saveTaskLocked(e, next); err == nil || e.UpdateSequence != 0 {
		t.Fatalf("update silently inserted an existing task missing from history: %v", err)
	}
	b.order = []string{e.ID}
	path := filepath.Join(t.TempDir(), "state.json")
	b.host.Storage.StatePath = func(string) string {
		// The storage callback runs with mu released, just like a worker step.
		b.mu.Lock()
		defer b.mu.Unlock()
		if e.UpdateSequence != 0 {
			t.Error("uncommitted update visible")
		}
		e.Status, e.AttemptSeq = "waiting_question", 2
		return path
	}
	if err := b.saveTaskLocked(e, next); err != nil {
		t.Fatal(err)
	}
	if e.Status != "waiting_question" || e.AttemptSeq != 2 || e.UpdateSequence != 1 {
		t.Fatalf("progress lost: status=%s attempt=%d update=%d", e.Status, e.AttemptSeq, e.UpdateSequence)
	}
}

// Host errors can consult the runtime or wait on unrelated application state.
type workerDiagnostic func() string

func (d workerDiagnostic) Error() string { return d() }

func TestWorkerDiagnosticDoesNotBlockCancellation(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	started, formatting, resume := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "other", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		close(started)
		<-ctx.Done()
		return protocol.BackgroundResult{}, ctx.Err()
	}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	_, err = rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "report", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{}, workerDiagnostic(func() string {
			close(formatting)
			<-resume
			return "host diagnostic"
		})
	}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, formatting)
	done := make(chan error, 1)
	go func() { done <- rt.CancelBackgroundTask(t.Context(), "session", "other") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		unblock()
		t.Fatalf("worker error formatting blocked cancellation (eventual result: %v)", <-done)
	}
	unblock()
	if got := waitBackgroundStatus(t, rt, "report", "failed"); got.Error != "host diagnostic" {
		t.Fatal(got.Error)
	}
	waitBackgroundStatus(t, rt, "other", "interrupted")
}

func TestShutdownPersistenceErrorIsReportedOutsideStateLocks(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	b := rt.background
	if err := b.load("session"); err != nil {
		t.Fatal(err)
	}
	path := services.Sessions.BackgroundStatePath("session")
	b.host.Storage.StatePath = func(string) string { return filepath.Join(path, "unwritable") }
	var notified bool
	b.host.Notify = func(string) {
		notified = true
		if !b.mutationMu.TryLock() {
			t.Error("shutdown notification held the state writer")
			return
		}
		defer b.mutationMu.Unlock()
		if !b.mu.TryLock() {
			t.Error("shutdown notification blocked task status reads")
			return
		}
		b.mu.Unlock()
	}
	testutil.Cleanup(t, rt.Close)
	if !notified {
		t.Fatal("missing shutdown persistence diagnostic")
	}
}
