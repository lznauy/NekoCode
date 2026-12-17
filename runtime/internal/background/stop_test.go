package background

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/testsupport"
)

func TestStopBackgroundTasksStopsWorkersAndQueuedDemands(t *testing.T) {
	started, finished := make(chan struct{}, 2), make(chan struct{}, 2)
	var reviews, queuedRuns atomic.Int32
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, input string, host api.RunHost) (string, error) {
		if protocol.CoordinationFromContext(ctx).Notification {
			reviews.Add(1)
			return "", nil
		}
		if input == "queued" {
			queuedRuns.Add(1)
			return "", nil
		}
		if input == "fresh" {
			return "fresh accepted", nil
		}
		for _, id := range []string{"a", "b"} {
			_, err := host.(protocol.BackgroundSubmitter).SubmitBackground(ctx, protocol.BackgroundWork{ID: id, SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
				started <- struct{}{}
				<-ctx.Done()
				finished <- struct{}{}
				return protocol.BackgroundResult{Text: ""}, ctx.Err()
			}})
			if err != nil {
				return "", err
			}
		}
		<-ctx.Done()
		return "", ctx.Err()
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	run, err := rt.StartRun(ctx, core.Input{Text: "spawn"})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	testsupport.Await(t, started)
	queued, err := rt.StartRun(ctx, core.Input{Text: "queued"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.StopBackgroundTasks(ctx, "session"); err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(ctx, queued); err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, finished)
	testsupport.Await(t, finished)
	tasks, err := rt.BackgroundTasks("session")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		if !task.DeliverySettled() || task.Delivery != "stopped" {
			t.Fatalf("review still eligible: %+v", task)
		}
	}
	if reviews.Load() != 0 || queuedRuns.Load() != 0 {
		t.Fatal("stopped work was restarted")
	}
	fresh, err := rt.StartRun(ctx, core.Input{Text: "fresh"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(ctx, fresh); err != nil {
		t.Fatal(err)
	}
}

func TestStopBackgroundTasksKeepsOtherSessionAndReservedTurnCancelled(t *testing.T) {
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("reserved turn restarted")
		return "", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	b := rt.background
	reserved, cancel := context.WithCancel(t.Context())
	foreign, cancelForeign := context.WithCancel(t.Context())
	defer cancelForeign()
	b.mu.Lock()
	b.coordinator = &coordinatorTurn{sessionID: "session", cancel: cancel}
	b.entries["foreign"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "foreign", SessionID: "other", Status: "running"}, cancel: cancelForeign}
	b.order = append(b.order, "foreign")
	b.mu.Unlock()
	if err := rt.StopBackgroundTasks(t.Context(), "session"); err != nil {
		t.Fatal(err)
	}
	if reserved.Err() == nil || foreign.Err() != nil {
		t.Fatal("wrong cancellation scope")
	}
	if _, err := rt.StartRun(reserved, core.Input{Text: "reserved review"}); err == nil {
		t.Fatal("cancelled reservation admitted")
	}
}

func TestBackgroundDemandRejectsChangedSession(t *testing.T) {
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("wrong session ran")
		return "", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	if _, err := rt.SubmitBackgroundDemand(t.Context(), "stale", core.Input{Text: "keep draft"}); err == nil {
		t.Fatal("stale session admitted")
	}
}

func TestStopReportsSuppressedUnconsumedResults(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	events, err := rt.Events(t.Context(), core.EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	b := rt.background
	b.mu.Lock()
	for _, task := range []backgroundstate.Task{
		{ResultVersion: 1, ID: "unread", SessionID: "session", Status: "completed", Result: "retained evidence"},
		{ResultVersion: 1, ID: "consumed", SessionID: "session", Status: "completed", Delivery: "delivered"},
		{ResultVersion: 1, ID: "other", SessionID: "other", Status: "completed"},
	} {
		b.entries[task.ID] = &backgroundEntry{Task: task}
		b.order = append(b.order, task.ID)
	}
	b.mu.Unlock()
	if err = rt.StopBackgroundTasks(t.Context(), "session"); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case ev := <-events:
			if ev.Type != core.EventSystemMessage {
				continue
			}
			payload, ok := ev.Payload.(core.MessagePayload)
			if !ok || !strings.Contains(payload.Content, "1 项已结束但尚未消费") {
				t.Fatalf("incorrect suppression notice: %+v", ev)
			}
			byID := map[string]core.BackgroundTask{}
			for _, session := range []string{"session", "other"} {
				tasks, err := rt.BackgroundTasks(session)
				if err != nil {
					t.Fatal(err)
				}
				for _, task := range tasks {
					byID[task.ID] = task
				}
			}
			if len(byID) != 3 || byID["consumed"].Delivery != "delivered" || byID["unread"].Delivery != "stopped" || byID["unread"].Result != "retained evidence" || byID["other"].DeliverySettled() {
				t.Fatalf("unexpected receipts after stop: %+v", byID)
			}
			return
		case <-time.After(time.Second):
			t.Fatal("suppression notice missing")
		}
	}
}

func TestStopActiveQueuedDemandReleasesItsPendingLifecycle(t *testing.T) {
	firstStarted, releaseFirst, queuedStarted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, input string, _ api.RunHost) (string, error) {
		switch input {
		case "first":
			close(firstStarted)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		case "queued":
			close(queuedStarted)
			<-ctx.Done()
			return "", ctx.Err()
		}
		return input, nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	first, err := rt.StartRun(ctx, core.Input{Text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, firstStarted)
	queued, err := rt.StartRun(ctx, core.Input{Text: "queued"})
	if err != nil {
		t.Fatal(err)
	}
	close(releaseFirst)
	testsupport.Await(t, queuedStarted)
	// Queued IDs are real run identities once admitted, not a disjoint namespace.
	current := rt.Status().ActiveRun
	if current != queued {
		t.Fatalf("queued demand did not become current: current=%s queued=%s", current, queued)
	}
	if err := rt.StopBackgroundTasks(ctx, "session"); err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(ctx, queued); err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(ctx, first); err != nil {
		t.Fatal(err)
	}
	if rt.background.DemandDone(queued) != nil {
		t.Fatal("stopped queued demand retained pending lifecycle")
	}
	fresh, err := rt.StartRun(ctx, core.Input{Text: "fresh"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(ctx, fresh); err != nil {
		t.Fatal(err)
	}
}

func TestBatchStopPreservesAcknowledgementsAndClearsQueueReason(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("stopped work ran")
		return "", nil
	}), services)
	defer testutil.Cleanup(t, rt.Close)
	b := rt.background
	release, err := b.Acquire("session")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	b.mu.Lock()
	for _, task := range []backgroundstate.Task{
		{ResultVersion: 1, ID: "acked", SessionID: "session", Status: "completed", LegacyNotified: true, Delivery: "future-state"},
		{ResultVersion: 1, ID: "waiting", SessionID: "session", Status: "waiting_dependencies", QueueReason: "waiting_dependencies"},
	} {
		b.entries[task.ID] = &backgroundEntry{Task: task}
		b.order = append(b.order, task.ID)
	}
	b.mu.Unlock()
	if err := rt.StopBackgroundTasks(t.Context(), "session"); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(b.path("session"))
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, file.Close)
	saved, err := backgroundstate.ReadSnapshot(file, "session")
	if err != nil {
		t.Fatal(err)
	}
	check := func(source string, tasks []backgroundstate.Task) {
		t.Helper()
		if len(tasks) != 2 {
			t.Fatalf("%s: expected two receipts, got %d", source, len(tasks))
		}
		for _, got := range tasks {
			switch got.ID {
			case "acked":
				if got.Delivery != "future-state" || !got.Activity().DeliverySettled() {
					t.Errorf("%s: acknowledgement lost: delivery=%q notified=%v", source, got.Delivery, got.Activity().DeliverySettled())
				}
			case "waiting":
				if got.Status != "interrupted" || got.QueueReason != "" || got.Delivery != "stopped" {
					t.Errorf("%s: stale queue: status=%q reason=%q delivery=%q", source, got.Status, got.QueueReason, got.Delivery)
				}
			default:
				t.Fatalf("%s: unexpected task %s", source, got.ID)
			}
		}
	}
	check("saved", saved.Tasks)
	b.mu.Lock()
	live := b.snapshotLocked("session")
	b.mu.Unlock()
	check("live", live.Tasks)
}

func TestFailedCancellationRetainsWorkUntilIrreversibleStop(t *testing.T) {
	b := manualScheduler(t)
	defer b.Close()
	path := filepath.Join(t.TempDir(), "state.json")
	target := path
	b.host.Storage.StatePath = func(string) string { return target }
	releases := 0
	work := protocol.BackgroundWork{
		ID: "work", SessionID: "session", Release: func() { releases++ },
		Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			t.Fatal("stopped task was replayed")
			return protocol.BackgroundResult{}, nil
		},
	}
	if _, err := b.Submit(t.Context(), work); err != nil {
		t.Fatal(err)
	}
	target = filepath.Join(path, "unwritable")
	e, owner := b.entries[work.ID], b.owners[work.SessionID]
	if err := b.CancelBackgroundTask(t.Context(), work.SessionID, work.ID); err == nil ||
		e.Status != "queued" || e.run == nil || releases != 0 || owner.Dirty {
		t.Fatalf("cancel: status=%s releases=%d dirty=%t err=%v", e.Status, releases, owner.Dirty, err)
	}
	if err := b.StopBackgroundTasks(t.Context(), work.SessionID); err == nil ||
		e.Status != "interrupted" || e.run != nil || releases != 1 || !owner.Dirty {
		t.Fatalf("stop: status=%s releases=%d dirty=%t err=%v", e.Status, releases, owner.Dirty, err)
	}
	target = path
	b.lockMutation()
	err := b.releaseIdleOwnersLocked("", nil)
	b.unlockMutation()
	if err != nil || b.owners[work.SessionID] != nil || b.entries[work.ID] != nil {
		t.Fatalf("retry retained the session: %v", err)
	}
	tasks, err := b.BackgroundTasks(work.SessionID)
	if err != nil || len(tasks) != 1 || tasks[0].Status != "interrupted" || tasks[0].Delivery != "stopped" || releases != 1 {
		t.Fatalf("after retry: tasks=%v releases=%d err=%v", tasks, releases, err)
	}
}
