package background

import (
	"context"
	"errors"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/testsupport"
)

func TestTodoBackgroundActivityIsScopedToSessionAndPlan(t *testing.T) {
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	rt.background.mu.Lock()
	for _, task := range []backgroundstate.Task{
		{ID: "running", SessionID: "session", GroupID: "A", Status: "running"},
		{ID: "queued", SessionID: "session", GroupID: "A", Status: "waiting_dependencies"},
		{ID: "delivered", SessionID: "session", GroupID: "A", Status: "completed", Delivery: "delivered"},
		{ID: "claimed", SessionID: "session", GroupID: "A", Status: "partial", Delivery: "claimed"},
		{ID: "delivery-failed", SessionID: "session", GroupID: "A", Status: "partial", Delivery: "failed"},
		{ID: "finished", SessionID: "session", GroupID: "A", Status: "completed"},
		{ID: "other-plan", SessionID: "session", GroupID: "B", Status: "running"},
		{ID: "other-session", SessionID: "elsewhere", GroupID: "A", Status: "running"},
	} {
		rt.background.entries[task.ID] = &backgroundEntry{Task: task}
	}
	rt.background.mu.Unlock()

	if count := rt.background.PendingPlan(rt.CurrentSessionID(), "A"); count != 3 {
		t.Fatalf("plan A pending=%d", count)
	}
	if count := rt.background.PendingPlan(rt.CurrentSessionID(), "B"); count != 1 {
		t.Fatalf("plan B pending=%d", count)
	}
	if count := rt.background.PendingPlan(rt.CurrentSessionID(), "unknown"); count != 0 {
		t.Fatal("unknown plan inherited work")
	}
}

func TestResumeAfterNextAttemptFinishesDuringNotification(t *testing.T) {
	type turn struct {
		ctx    context.Context
		host   api.RunHost
		notice string
		yield  chan struct{}
	}
	turns := make(chan turn, 1)
	shutdown := make(chan struct{})
	services := testsupport.Services(t.TempDir())
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) { return nil, nil }
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, notice string, host api.RunHost) (string, error) {
		current := turn{ctx, host, notice, make(chan struct{})}
		select {
		case turns <- current:
		case <-shutdown:
			return "", nil
		}
		select {
		case <-current.yield:
		case <-shutdown:
		}
		return "reviewed", nil
	}), services)
	defer testutil.Cleanup(t, rt.Close)
	defer close(shutdown)

	work := protocol.BackgroundWork{ID: "worker", SessionID: "session", GroupID: "plan", ReadOnly: true,
		Run: func(_ context.Context, h protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			h.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentStatus: "partial"})
			return protocol.BackgroundResult{Text: "partial report"}, nil
		}}
	if _, err := rt.background.Submit(t.Context(), work); err != nil {
		t.Fatal(err)
	}
	nextTurn := func(seq int) turn {
		t.Helper()
		select {
		case current := <-turns:
			notice := decodeBatchNotice(t, current.notice)
			if len(notice.Results) != 1 || notice.Results[0].ID != work.ID || notice.Results[0].AttemptSeq != seq ||
				len(notice.GroupTasks) != 0 || notice.PendingReviews != 0 {
				t.Fatalf("notice for attempt %d = %+v", seq, notice)
			}
			return current
		case <-time.After(5 * time.Second):
			t.Fatalf("missing notice for attempt %d", seq)
			return turn{}
		}
	}
	first := nextTurn(1)
	submitter := first.host.(protocol.BackgroundSubmitter)
	if _, err := submitter.SubmitBackground(first.ctx, work); err != nil {
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, work.ID, "partial")
	page, err := rt.Subagents(api.SubagentFilter{SessionID: "session", Limit: 10})
	if err != nil || len(page.Items) != 1 || page.Items[0].Delivery != "pending" || page.Items[0].RunCount != 2 {
		t.Fatalf("second attempt awaiting notification: %+v, err=%v", page, err)
	}
	if n := first.host.(protocol.BackgroundPlanStatus).PendingBackgroundPlan("plan"); n != 1 {
		t.Fatalf("pending plan work = %d", n)
	}
	// Neither a reworded retry nor an ordinary submission from a different
	// plan can take over the report before its notification is claimed.
	for _, prompt := range []string{"continue", "finish the missing step"} {
		retry := work
		retry.Prompt = prompt
		if _, err := submitter.SubmitBackground(first.ctx, retry); !errors.Is(err, protocol.ErrBackgroundResumeDeliveryPending) {
			t.Fatalf("premature resume %q = %v", prompt, err)
		}
		retry.GroupID = "other"
		if _, err := rt.background.Submit(t.Context(), retry); !errors.Is(err, protocol.ErrBackgroundResumeDeliveryPending) {
			t.Fatalf("premature resume from another plan = %v", err)
		}
	}
	close(first.yield)
	second := nextTurn(2)
	if n := second.host.(protocol.BackgroundPlanStatus).PendingBackgroundPlan("plan"); n != 0 {
		t.Fatalf("claimed receipt still pending: %d", n)
	}
	if _, err := second.host.(protocol.BackgroundSubmitter).SubmitBackground(second.ctx, work); err != nil {
		t.Fatal(err)
	}
	close(second.yield)
	third := nextTurn(3)
	close(third.yield)
}

func TestWaitStateRespectsTaskOwnershipAndDelivery(t *testing.T) {
	b := &Service{entries: map[string]*backgroundEntry{}}
	b.host.Role = func() protocol.TaskRoleScope { return protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "owner"}} }
	b.host.SuperAgent = func() bool { return true }
	for _, name := range []string{"ready", "running", "queued", "waiting_dependencies", "waiting_question", "waiting_approval", "missing", "other session", "other plan", "other role", "truncated", "partial", "decision", "claimed", "stopped", "failed", "delivered", "budget unavailable"} {
		t.Run(name, func(t *testing.T) {
			e := &backgroundEntry{Task: backgroundstate.Task{ID: "task", SessionID: "s", GroupID: "plan", Status: "completed", Owner: b.host.Role().Role, ReviewComplete: true, Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: "complete", Summary: "checked"}}}}
			b.entries[e.ID] = e
			switch name {
			case "running", "queued", "waiting_dependencies", "waiting_question", "waiting_approval":
				e.Status = name
			case "missing":
				delete(b.entries, e.ID)
			case "other session":
				e.SessionID = "elsewhere"
			case "other plan":
				e.GroupID = "other"
			case "other role":
				e.Owner.ID = "other"
			case "truncated":
				e.ReviewComplete = false
			case "partial":
				e.Status = "partial"
			case "decision":
				e.Review.Outcome = "blocked"
			case "budget unavailable":
				e.BudgetBinding = "detached"
			case "claimed", "stopped", "failed", "delivered":
				e.SetDelivery(name)
			}
			before := e.Delivery
			state := b.WaitState("s", "plan", "task")
			want := protocol.BackgroundWait{
				Running:        name == "running" || name == "queued" || name == "waiting_dependencies",
				ReviewPending:  name == "ready" || name == "partial" || name == "decision" || name == "truncated",
				ReviewComplete: name == "ready",
			}
			if state != want || e.Delivery != before || e.DeliveryAttempts != 0 {
				t.Fatalf("state=%+v want=%+v delivery=%q attempts=%d", state, want, e.Delivery, e.DeliveryAttempts)
			}
		})
	}
}
