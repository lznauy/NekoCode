package background

import (
	"context"
	"fmt"
	"testing"
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/testsupport"
)

func TestBackgroundFullHistoryStillAllowsExistingTaskResume(t *testing.T) {
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	b := rt.background
	b.mu.Lock()
	for i := range backgroundstate.HistoryLimit {
		id := fmt.Sprintf("task-%d", i)
		b.entries[id] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: id, SessionID: "session", Status: "completed", Delivery: "delivered", PendingUpdates: []string{"unread instruction"}, UpdateSequence: 1}}
		b.order = append(b.order, id)
	}
	b.mu.Unlock()
	_, err := b.Submit(t.Context(), protocol.BackgroundWork{ID: "task-0", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		<-ctx.Done()
		return protocol.BackgroundResult{Text: ""}, ctx.Err()
	}})
	if err != nil {
		t.Fatalf("resume does not add history and must remain possible: %v", err)
	}
	b.mu.Lock()
	if len(b.entries) != backgroundstate.HistoryLimit || len(b.entries["task-0"].PendingUpdates) != 1 {
		t.Error("resume lost history or unread instructions")
	}
	b.mu.Unlock()
	if _, err := b.Submit(t.Context(), protocol.BackgroundWork{ID: "brand-new", SessionID: "session", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Text: ""}, nil
	}}); err == nil {
		t.Fatal("new task bypassed full history bound")
	}
}

func TestBackgroundCancellationOverridesPartialHandoff(t *testing.T) {
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events, err := rt.Events(ctx, core.EventFilter{SubAgentID: "task", Types: []core.EventType{core.EventSubAgentEnded}})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	_, err = rt.background.Submit(ctx, protocol.BackgroundWork{ID: "task", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, host protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentStatus: "partial", SubAgentAttemptID: "attempt", SubAgentAttemptSeq: 1})
		close(started)
		<-ctx.Done()
		return protocol.BackgroundResult{Text: "partial handoff"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	select {
	case event := <-events:
		t.Errorf("worker published premature terminal event: %+v", event.Payload)
	default:
	}
	if err := rt.CancelBackgroundTask(ctx, "session", "task"); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-events:
		if event.Payload.(core.SubAgentPayload).Status != "interrupted" {
			t.Fatalf("partial result overrode cancellation: %+v", event.Payload)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	tasks, err := rt.BackgroundTasks("session")
	if err != nil || len(tasks) != 1 || tasks[0].Status != "interrupted" {
		t.Fatalf("wrong final receipt: %+v %v", tasks, err)
	}
}

func TestBackgroundAdmissionPrunesEnoughLoadedTerminalHistory(t *testing.T) {
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	b := rt.background
	b.mu.Lock()
	// Session history can be loaded independently, exceeding the admission cache.
	for i := range backgroundstate.HistoryLimit + 3 {
		id := fmt.Sprintf("history-%d", i)
		sessionID := "session"
		if i >= backgroundstate.HistoryLimit {
			sessionID = "previous-session"
		}
		b.entries[id] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: id, SessionID: sessionID, Status: "completed", Delivery: "delivered"}}
		b.order = append(b.order, id)
	}
	b.mu.Unlock()
	_, err := b.Submit(t.Context(), protocol.BackgroundWork{ID: "new-task", SessionID: "session", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		<-ctx.Done()
		return protocol.BackgroundResult{Text: ""}, ctx.Err()
	}})
	if err != nil {
		t.Fatalf("eligible history required multiple failed retries: %v", err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.entries) > backgroundstate.HistoryLimit {
		t.Fatal("admission did not restore the history bound")
	}
}

func TestPendingBackgroundPlanScopesActiveTasks(t *testing.T) {
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	b := rt.background
	b.mu.Lock()
	for i, status := range []string{"queued", "running", "waiting_dependencies", "waiting_approval", "waiting_question", "completed", "failed", "interrupted"} {
		id := fmt.Sprintf("plan-task-%d", i)
		b.entries[id] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: id, SessionID: "session", GroupID: "plan", Status: status}}
	}
	b.entries["other-plan"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "other-plan", SessionID: "session", GroupID: "other", Status: "running"}}
	b.entries["other-session"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "other-session", SessionID: "previous", GroupID: "plan", Status: "running"}}
	b.mu.Unlock()

	if got := rt.background.PendingPlan(rt.CurrentSessionID(), "plan"); got != 8 {
		t.Fatalf("active tasks and pending receipts = %d, want 8", got)
	}
	if got := rt.background.PendingPlan(rt.CurrentSessionID(), "missing"); got != 0 {
		t.Fatalf("unknown plan tasks = %d, want 0", got)
	}
}

func TestAdmissionAtHistoryLimitKeepsItsSelectedDependency(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "reviewed", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	b := rt.background
	release, err := b.Acquire("session")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	b.lockMutation()
	for i := range backgroundstate.HistoryLimit {
		id := fmt.Sprintf("done-%03d", i)
		b.entries[id] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: id, SessionID: "session", Status: "completed", Delivery: "delivered"}}
		b.order = append(b.order, id)
	}
	b.unlockMutation()
	_, err = b.Submit(t.Context(), protocol.BackgroundWork{
		ID: "new", SessionID: "session", ReadOnly: true, After: []string{"done-000"},
		Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			return protocol.BackgroundResult{Text: "done"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := rt.BackgroundTasks("session")
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for _, task := range tasks {
		seen[task.ID] = true
	}
	if !seen["done-000"] || seen["done-001"] || !seen["new"] {
		t.Fatalf("admission discarded the wrong task: dependency=%v unrelated=%v dependent=%v", seen["done-000"], seen["done-001"], seen["new"])
	}
	waitBackgroundStatus(t, rt, "new", "completed")
}

func TestBudgetPeersFollowLedgerAcrossPlans(t *testing.T) {
	budget, _ := modelbudget.New(36)
	other, _ := modelbudget.New(36)
	self := &backgroundEntry{Task: backgroundstate.Task{ID: "a", Status: "running", GroupID: "first"}, callBudget: budget}
	sibling := &backgroundEntry{Task: backgroundstate.Task{ID: "b", Status: "running", GroupID: "second"}, callBudget: other}
	h := backgroundHost{id: "a", tasks: &Service{entries: map[string]*backgroundEntry{"a": self, "b": sibling}}}
	if h.BudgetPeers() != 0 {
		t.Fatal("independent ledger reduced share")
	}
	sibling.callBudget = budget
	for _, status := range []string{"queued", "running", "waiting_dependencies", "waiting_approval", "waiting_question"} {
		sibling.Status = status
		if h.BudgetPeers() != 1 {
			t.Fatalf("missing peer in %s", status)
		}
	}
	sibling.Status = "completed"
	if h.BudgetPeers() != 0 {
		t.Fatal("settled task still holds a share")
	}
	self.settling = true
	if h.BudgetPeers() != 1 {
		t.Fatal("stale host claimed exclusive use")
	}
}
