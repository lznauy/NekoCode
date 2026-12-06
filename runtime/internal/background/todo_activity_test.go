package background

import (
	"context"
	"errors"
	"testing"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/backgroundstate"
	"nekocode/runtime/internal/testsupport"
)

func TestTodoBackgroundActivityIsScopedToSessionAndPlan(t *testing.T) {
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), testsupport.Services(t.TempDir()))
	defer rt.Close()
	rt.background.mu.Lock()
	for _, task := range []backgroundstate.Task{
		{ID: "running", SessionID: "session", GroupID: "A", Status: "running"},
		{ID: "queued", SessionID: "session", GroupID: "A", Status: "waiting_dependencies"},
		{ID: "delivered", SessionID: "session", GroupID: "A", Status: "completed", Notified: true, Delivery: "delivered"},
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
	defer rt.Close()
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
				len(notice.GroupTasks) != 1 || notice.GroupTasks[0].Delivery != "claimed" {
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
	if _, err := submitter.SubmitBackground(first.ctx, work); !errors.Is(err, protocol.ErrBackgroundResumeDeliveryPending) {
		t.Fatalf("premature resume = %v", err)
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
