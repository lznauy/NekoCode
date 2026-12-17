package background

import (
	"context"
	"errors"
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

func TestEnqueueRechecksWorkerCapacityAfterCoordinatorRequest(t *testing.T) {
	b, _ := modelbudget.New(3)
	ctx := modelbudget.WithBudget(t.Context(), b)
	// The coordinator could offer task_submit, but another worker then
	// consumed the last ordinary call before the tool reached the queue.
	for _, role := range []modelbudget.Role{modelbudget.Coordinator, modelbudget.Work} {
		if err := modelbudget.Admit(modelbudget.WithRole(ctx, role, "")); err != nil {
			t.Fatal(err)
		}
	}
	var service Service
	work := protocol.BackgroundWork{ID: "task", SessionID: "session"}
	_, err := service.enqueue(ctx, work, protocol.TaskRoleScope{}, 1)
	if !errors.Is(err, modelbudget.ErrExhausted) || b.Snapshot().CoordinatorRemaining != 1 {
		t.Fatalf("enqueue error=%v budget=%+v", err, b.Snapshot())
	}
}

func TestBudgetSurvivesWorkerAndResultCoordination(t *testing.T) {
	budget, _ := modelbudget.New(100)
	observations := make(chan *modelbudget.Budget, 2)
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, input string, host api.RunHost) (string, error) {
		if protocol.CoordinationFromContext(ctx).Notification {
			observations <- modelbudget.FromContext(ctx)
			return "reviewed", nil
		}
		_, err := host.(protocol.BackgroundSubmitter).SubmitBackground(ctx, protocol.BackgroundWork{ID: "task", SessionID: "session", GroupID: "plan", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			observations <- modelbudget.FromContext(ctx)
			return protocol.BackgroundResult{Text: "evidence"}, nil
		}})
		return "accepted", err
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	ctx, cancel := context.WithTimeout(modelbudget.WithBudget(t.Context(), budget), 5*time.Second)
	defer cancel()
	id, err := rt.StartRun(ctx, core.Input{Text: "review"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case got := <-observations:
			if got != budget {
				t.Fatal("budget detached from execution tree")
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
func TestQueuedDemandRetainsConnectionBudget(t *testing.T) {
	budget, _ := modelbudget.New(100)
	release := make(chan struct{})
	started := make(chan struct{})
	observed := make(chan *modelbudget.Budget, 1)
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, input string, _ api.RunHost) (string, error) {
		if input == "first" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		} else {
			observed <- modelbudget.FromContext(ctx)
		}
		return "done", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	ctx, cancel := context.WithTimeout(modelbudget.WithBudget(t.Context(), budget), 5*time.Second)
	defer cancel()
	if _, err := rt.StartRun(ctx, core.Input{Text: "first"}); err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	if _, err := rt.StartRun(ctx, core.Input{Text: "queued"}); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case got := <-observed:
		if got != budget {
			t.Fatal("queued demand dropped budget")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestResultDeliveriesNeverMixExecutionBudgetsInOnePlan(t *testing.T) {
	first, _ := modelbudget.New(20)
	second, _ := modelbudget.New(30)
	old, _ := modelbudget.New(40)
	observed := make(chan *modelbudget.Budget, 2)
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, input string, _ api.RunHost) (string, error) {
		observed <- modelbudget.FromContext(ctx)
		return "reviewed", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	b := rt.background
	if err := b.load("session"); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	for _, task := range []struct {
		id       string
		budget   *modelbudget.Budget
		notified bool
	}{{"old", old, true}, {"first", first, false}, {"second", second, false}} {
		b.entries[task.id] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: task.id, SessionID: "session", GroupID: "same-plan", Status: "completed", Result: "evidence", Delivery: testDelivery(task.notified)}, callBudget: task.budget}
		b.order = append(b.order, task.id)
	}
	b.mu.Unlock()
	b.Signal()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	seen := map[*modelbudget.Budget]bool{}
	for range 2 {
		select {
		case got := <-observed:
			seen[got] = true
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if len(seen) != 2 || !seen[first] || !seen[second] || seen[old] {
		t.Fatal("deliveries mixed or charged historical budgets")
	}
}

func TestPendingWorkerKeepsItsOwnBudgetReserve(t *testing.T) {
	b := &Service{entries: map[string]*backgroundEntry{}}
	budget, _ := modelbudget.New(400)
	other, _ := modelbudget.New(400)
	ctx := modelbudget.WithBudget(t.Context(), budget)
	for modelbudget.Admit(ctx) == nil {
	}
	for _, status := range []string{"queued", "waiting_dependencies", "running", "waiting_approval", "waiting_question"} {
		b.entries["worker"] = &backgroundEntry{Task: backgroundstate.Task{Status: status}, callBudget: budget}
		b.ReleaseIdleHandoffs(budget)
		if budget.Snapshot().HandoffRemaining != 8 {
			t.Fatalf("released reserve while %s", status)
		}
	}
	b.entries["worker"].Status = "completed"
	b.entries["other"] = &backgroundEntry{Task: backgroundstate.Task{Status: "running"}, callBudget: other}
	b.ReleaseIdleHandoffs(budget)
	if s := budget.Snapshot(); s.HandoffRemaining != 0 || s.CoordinatorRemaining != 12 {
		t.Fatal(s)
	}
}

func TestReviewLimitAppliesWithinOneBudget(t *testing.T) {
	first, _ := modelbudget.New(20)
	second, _ := modelbudget.New(20)
	b := &Service{ctx: t.Context(), entries: map[string]*backgroundEntry{}}
	budgets := []*modelbudget.Budget{first, second}
	for i := range 32 {
		id := fmt.Sprint(i)
		b.order = append(b.order, id)
		b.entries[id] = &backgroundEntry{callBudget: budgets[i%2], Task: backgroundstate.Task{
			ID: id, SessionID: "s", GroupID: "g", Status: "completed", BudgetBinding: "binding-" + id, TokenCeiling: int64(1000 + i),
		}}
	}
	scope := protocol.TaskRoleScope{}
	for turn, want := range budgets {
		selected, _ := b.nextTurnLocked("s", scope)
		if selected == nil {
			t.Fatal("missing review")
		}
		defer selected.cancel()
		ctx, claimed := selected.ctx, selected.reviews
		notice := protocol.CoordinationFromContext(ctx)
		t.Logf("turn %d: %d reports, %d pending", turn+1, len(claimed), notice.PendingReviews)
		if len(claimed) != 16 || modelbudget.FromContext(ctx) != want || modelbudget.TokenCeiling(ctx) != int64(1000+turn) || notice.PendingReviews != 16*(1-turn) {
			t.Fatalf("incorrect review %d: ceiling=%d pending=%d", turn, modelbudget.TokenCeiling(ctx), notice.PendingReviews)
		}
		for id, e := range claimed {
			if e.callBudget != want || e.Activity().DeliverySettled() {
				t.Fatalf("duplicate or mixed budget: %s", id)
			}
			e.SetDelivery("delivered")
		}
	}
	if selected, _ := b.nextTurnLocked("s", scope); selected != nil {
		selected.cancel()
		t.Fatal("unexpected extra review")
	}
}
