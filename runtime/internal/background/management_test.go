package background

import (
	"context"
	"errors"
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

func waitBackgroundStatus(t *testing.T, rt *testRuntime, id, status string) core.BackgroundTask {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tasks, err := rt.BackgroundTasks("session")
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range tasks {
			if item.ID == id && item.Status == status {
				return item
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("task %s did not become %s", id, status)
	return core.BackgroundTask{}
}
func TestBackgroundDependenciesDoNotOccupySlotsAndPinUpstream(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	release := make(chan struct{})
	defer close(release)
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "A", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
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
	var ran atomic.Int32
	for _, id := range []string{"B", "C"} {
		receipt, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: id, SessionID: "session", ReadOnly: true, After: []string{"A"}, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			ran.Add(1)
			return protocol.BackgroundResult{Text: "done"}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		if receipt.Status != "waiting_dependencies" {
			t.Errorf("task %s was admitted as %q while A was running", id, receipt.Status)
		}
		snap, ok := rt.LookupRun(core.TaskRunID(id))
		if !ok || len(snap.SubAgents) != 1 || snap.SubAgents[0].Status != "waiting_dependencies" {
			t.Errorf("task %s live view at admission: %+v", id, snap.SubAgents)
		}
	}
	waitBackgroundStatus(t, rt, "A", "running")
	waitBackgroundStatus(t, rt, "B", "waiting_dependencies")
	rt.background.mu.Lock()
	active := rt.background.slots.Active()
	rt.background.mu.Unlock()
	if active != 1 {
		t.Fatalf("waiting tasks occupied slots: %d", active)
	}
	if _, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "A", SessionID: "session", After: []string{"B"}, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Text: ""}, nil
	}}); err == nil {
		t.Fatal("cycle/resume of leased dependency accepted")
	}
	if err := rt.CancelBackgroundTask(t.Context(), "session", "A"); err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "A", "interrupted")
	waitBackgroundStatus(t, rt, "B", "blocked")
	waitBackgroundStatus(t, rt, "C", "blocked")
	if ran.Load() != 0 {
		t.Fatal("dependent ran after upstream cancellation")
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"B", "C"} {
		events := rt.EventHistory(core.EventFilter{SubAgentID: id, Types: []core.EventType{core.EventSubAgentEnded}})
		if len(events) != 1 || events[0].Payload.(core.SubAgentPayload).Status != "blocked" {
			t.Errorf("blocked dependent %s terminal events: %+v", id, events)
		}
		snapshot, ok := rt.LookupRun(core.RunID("task_" + id))
		if !ok || len(snapshot.SubAgents) != 1 || snapshot.SubAgents[0].Active || snapshot.SubAgents[0].Status != "blocked" {
			t.Errorf("blocked dependent %s still appears queued: %+v", id, snapshot.SubAgents)
		}
	}
}
func TestBackgroundDependenciesRunAfterSuccess(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	release := make(chan struct{})
	done := make(chan struct{})
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "A", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		<-release
		return protocol.BackgroundResult{Text: "ready"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "B", SessionID: "session", ReadOnly: true, After: []string{"A"}, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		close(done)
		return protocol.BackgroundResult{Text: "done"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	testsupport.Await(t, done)
	waitBackgroundStatus(t, rt, "B", "completed")
}

func TestPartialBackgroundHandoffDoesNotSatisfyDependencies(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "unfinished", SessionID: "session", ReadOnly: true, Run: func(_ context.Context, host protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentStatus: "partial"})
		return protocol.BackgroundResult{Text: "remaining regression not run"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "unfinished", "partial")
	var ran atomic.Int32
	_, err = rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "dependent", SessionID: "session", ReadOnly: true, After: []string{"unfinished"}, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		ran.Add(1)
		return protocol.BackgroundResult{Text: "should not run"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "dependent", "blocked")
	if ran.Load() != 0 {
		t.Fatal("unfinished upstream admitted dependent work")
	}
}
func TestRetryBackgroundReviewDoesNotReplayWorker(t *testing.T) {
	var reviews, workers atomic.Int32
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		if reviews.Add(1) == 1 {
			return "", errors.New("model unavailable")
		}
		return "reviewed", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "A", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		workers.Add(1)
		return protocol.BackgroundResult{Text: "evidence"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		tasks, _ := rt.BackgroundTasks("session")
		if len(tasks) > 0 && tasks[0].Delivery == "failed" {
			if tasks[0].AwaitingNotification() || tasks[0].DeliverySettled() {
				t.Fatal("failed delivery must wait for explicit retry")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no failed receipt")
		}
		time.Sleep(time.Millisecond)
	}
	if err := rt.RetryBackgroundNotification(t.Context(), "other", "A"); err == nil {
		t.Fatal("cross-session retry accepted")
	}
	if err := rt.RetryBackgroundNotification(t.Context(), "session", "A"); err != nil {
		t.Fatal(err)
	}
	for {
		tasks, _ := rt.BackgroundTasks("session")
		if tasks[0].DeliverySettled() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("retry not delivered")
		}
		time.Sleep(time.Millisecond)
	}
	if workers.Load() != 1 || reviews.Load() != 2 {
		t.Fatalf("workers=%d reviews=%d", workers.Load(), reviews.Load())
	}
}
func TestBackgroundKeepsOriginOnSessionSwitch(t *testing.T) {
	var selected atomic.Value
	selected.Store("session")
	root := t.TempDir()
	services := testsupport.Services(root)
	services.Sessions.CurrentSessionID = func() string { return selected.Load().(string) }
	services.Sessions.ResumeSession = func(id string) error { selected.Store(id); return nil }
	services.Models.SwitchModel = func(string) (api.ModelSelection, error) { return api.ModelSelection{}, nil }
	services.Skills.RefreshSkillManagement = func() api.SkillManagementView { return api.SkillManagementView{} }
	notices := make(chan string, 8)
	rt := newTestRuntime(api.RunnerFunc(func(_ context.Context, text string, _ api.RunHost) (string, error) {
		notices <- text
		return "reviewed", nil
	}), services)
	defer testutil.Cleanup(t, rt.Close)
	if err := rt.EnableEventRecording(filepath.Join(root, "recordings")); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	started := make(chan struct{})
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "A", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, h protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		h.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentAttemptID: "attempt", SubAgentStatus: "running"})
		close(started)
		<-release
		if err := h.(protocol.BackgroundUsageSink).Usage(protocol.BackgroundUsage{TotalTokens: 12}); err != nil {
			return protocol.BackgroundResult{}, err
		}
		return protocol.BackgroundResult{Text: "origin evidence"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	if err := rt.ResumeSession("other"); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SwitchModel("new-model"); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.RefreshSkillManagement(); err == nil {
		t.Fatal("destructive resource refresh bypassed lease")
	}
	close(release)
	waitBackgroundStatus(t, rt, "A", "completed")
	select {
	case <-notices:
		t.Fatal("old result injected into selected session")
	default:
	}
	usage, err := rt.BackgroundUsage("session")
	if err != nil || usage.TotalTokens != 12 {
		t.Fatalf("usage %+v %v", usage, err)
	}
	other, _ := rt.BackgroundUsage("other")
	if other.TotalTokens != 0 {
		t.Fatal("usage leaked")
	}
	entries, _ := os.ReadDir(filepath.Join(root, "recordings", "session", "runs"))
	if len(entries) == 0 {
		t.Fatal("worker events not archived in original session")
	}
	if err := rt.ResumeSession("session"); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-notices:
		if !strings.Contains(text, "origin evidence") {
			t.Fatal(text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("returning to origin did not wake review")
	}
}

func TestBackgroundUsageCheckpointRecoveryAndRetiredTotals(t *testing.T) {
	root := t.TempDir()
	services := testsupport.Services(root)
	services.Modes.Current = func() mode.ID { return mode.Standard }
	usageSaved, release := make(chan struct{}), make(chan struct{})
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "usage", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, h protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		sink := h.(protocol.BackgroundUsageSink)
		if err := sink.Usage(protocol.BackgroundUsage{TotalTokens: 15, ToolUseCount: 2}); err != nil {
			return protocol.BackgroundResult{Text: ""}, err
		}
		if err := sink.Usage(protocol.BackgroundUsage{TotalTokens: 20, ToolUseCount: 3}); err != nil {
			return protocol.BackgroundResult{Text: ""}, err
		}
		close(usageSaved)
		select {
		case <-release:
			return protocol.BackgroundResult{Text: "done"}, nil
		case <-ctx.Done():
			return protocol.BackgroundResult{Text: ""}, ctx.Err()
		}
	}})
	if err != nil {
		testutil.Cleanup(t, rt.Close)
		t.Fatal(err)
	}
	testsupport.Await(t, usageSaved)
	raw, err := os.ReadFile(filepath.Join(root, "session", "background.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Recover a copy of the committed state as if the worker process died now.
	copied := t.TempDir()
	if err := os.MkdirAll(filepath.Join(copied, "session"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, "session", "background.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	recoveredServices := testsupport.Services(copied)
	recoveredServices.Modes.Current = func() mode.ID { return mode.Standard }
	recoveredServices.Sessions.SubagentUsage = func(string, string) (api.BackgroundUsage, error) {
		return api.BackgroundUsage{TotalTokens: 22, ToolUseCount: 3}, nil
	}
	recovered := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), recoveredServices)
	defer testutil.Cleanup(t, recovered.Close)
	total, err := recovered.BackgroundUsage("session")
	if err != nil || total.TotalTokens != 22 {
		t.Fatalf("canonical recovery total %+v %v", total, err)
	}
	close(release)
	waitBackgroundStatus(t, rt, "usage", "completed")
	releaseOwner, err := rt.background.Acquire("session")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseOwner()
	rt.background.lockMutation()
	e := rt.background.entries["usage"]
	err = rt.background.removeTaskLocked(e, false)
	rt.background.unlockMutation()
	if err != nil {
		t.Fatal(err)
	}
	total, err = rt.BackgroundUsage("session")
	if err != nil || total.TotalTokens != 20 || total.ToolUseCount != 3 {
		t.Fatalf("checkpoint counted twice or retired use lost %+v %v", total, err)
	}
	testutil.Cleanup(t, rt.Close)
	again := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, again.Close)
	total, err = again.BackgroundUsage("session")
	if err != nil || total.TotalTokens != 20 {
		t.Fatalf("retired use lost after restart %+v %v", total, err)
	}
}

func TestTaskListLoadsAdmissionReceiptsWithoutBackgroundPanel(t *testing.T) {
	root := t.TempDir()
	services := testsupport.Services(root)
	services.Modes.Current = func() mode.ID { return mode.Standard }
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) { return nil, nil }
	path := filepath.Join(root, "session", "background.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"version":2,"tasks":[{"result_version":1,"id":"queued-before-exit","session_id":"session","status":"waiting_dependencies","after":["upstream"]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	page, err := rt.Subagents(api.SubagentFilter{SessionID: "session", Limit: 20})
	if err != nil || page.Total != 1 || page.Items[0].Status != "interrupted" {
		t.Fatalf("admission receipt missing after restart: %+v %v", page, err)
	}
}

func TestBackgroundReleasesCapturedResourcesForUnstartedTasks(t *testing.T) {
	for _, action := range []string{"cancel", "stop", "close", "blocked"} {
		t.Run(action, func(t *testing.T) {
			services := testsupport.Services(t.TempDir())
			services.Modes.Current = func() mode.ID { return mode.Standard }
			rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
			var released atomic.Int32
			rt.background.mu.Lock()
			rt.background.entries["upstream"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "upstream", SessionID: "session", Status: "running"}}
			rt.background.order = append(rt.background.order, "upstream")
			rt.background.mu.Unlock()
			_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "dependent", SessionID: "session", ReadOnly: true, After: []string{"upstream"}, Release: func() { released.Add(1) }, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
				t.Error("unstarted task ran")
				return protocol.BackgroundResult{Text: ""}, nil
			}})
			if err != nil {
				testutil.Cleanup(t, rt.Close)
				t.Fatal(err)
			}
			switch action {
			case "cancel":
				err = rt.CancelBackgroundTask(t.Context(), "session", "dependent")
			case "stop":
				err = rt.StopBackgroundTasks(t.Context(), "session")
			case "close":
				err = rt.Close()
			case "blocked":
				rt.background.mu.Lock()
				rt.background.entries["upstream"].Status = "failed"
				rt.background.mu.Unlock()
				rt.background.Signal()
				waitBackgroundStatus(t, rt, "dependent", "blocked")
			}
			if err != nil {
				t.Fatal(err)
			}
			testutil.Cleanup(t, rt.Close)
			if released.Load() != 1 {
				t.Fatalf("resource released %d times", released.Load())
			}
		})
	}
}

func TestRetiredResumeUsageDoesNotDoubleAfterRestart(t *testing.T) {
	root := t.TempDir()
	services := testsupport.Services(root)
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	if err := rt.background.load("session"); err != nil {
		t.Fatal(err)
	}
	rt.background.lockMutation()
	rt.background.retired["session"] = api.BackgroundUsage{TotalTokens: 20, ToolUseCount: 2}
	rt.background.retiredByTask["session"] = map[string]api.BackgroundUsage{"resumed": {TotalTokens: 20, ToolUseCount: 2}}
	rt.background.entries["resumed"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "resumed", SessionID: "session", Status: "completed", Usage: api.BackgroundUsage{TotalTokens: 10, ToolUseCount: 1}}}
	rt.background.order = []string{"resumed"}
	err := rt.background.saveLocked("session")
	rt.background.unlockMutation()
	if err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, rt.Close)
	services.Sessions.SubagentUsage = func(string, string) (api.BackgroundUsage, error) {
		return api.BackgroundUsage{TotalTokens: 30, ToolUseCount: 3}, nil
	}
	recovered := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, recovered.Close)
	total, err := recovered.BackgroundUsage("session")
	if err != nil || total.TotalTokens != 30 || total.ToolUseCount != 3 {
		t.Fatalf("double counted retired attempt: %+v %v", total, err)
	}

	// Retire the resumed attempt again, then recover a newer canonical checkpoint.
	if err := recovered.background.load("session"); err != nil {
		t.Fatal(err)
	}
	recovered.background.lockMutation()
	usage := recovered.background.entries["resumed"].Usage
	recovered.background.retired["session"] = recovered.background.retired["session"].Add(usage)
	recovered.background.retiredByTask["session"]["resumed"] = recovered.background.retiredByTask["session"]["resumed"].Add(usage)
	recovered.background.entries["resumed"].Usage = api.BackgroundUsage{TotalTokens: 5, ToolUseCount: 1}
	err = recovered.background.saveLocked("session")
	recovered.background.unlockMutation()
	if err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, recovered.Close)
	services.Sessions.SubagentUsage = func(string, string) (api.BackgroundUsage, error) {
		return api.BackgroundUsage{TotalTokens: 37, ToolUseCount: 4}, nil
	}
	again := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, again.Close)
	total, err = again.BackgroundUsage("session")
	if err != nil || total.TotalTokens != 37 || total.ToolUseCount != 4 {
		t.Fatalf("repeated retirement lost canonical checkpoint: %+v %v", total, err)
	}
}

func TestDeleteHistoryChecksCancellationAfterAcquiringSession(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	path := services.Sessions.BackgroundStatePath
	services.Sessions.BackgroundStatePath = func(id string) string {
		cancel()
		return path(id)
	}
	deleted := false
	services.Sessions.DeleteSubagent = func(string, string) error {
		deleted = true
		return nil
	}
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	err := rt.DeleteSubagent(ctx, "session", "child")
	if !errors.Is(err, context.Canceled) || deleted {
		t.Fatalf("cancelled deletion: storage called=%v err=%v", deleted, err)
	}
}
