package budget

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestConcurrentAdmissionPreservesFinalizationReserve(t *testing.T) {
	b, _ := New(100)
	ctx := WithBudget(t.Context(), b)
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if Admit(ctx) == nil {
				admitted.Add(1)
			}
		}()
	}
	wg.Wait()
	if admitted.Load() != 88 || b.Snapshot().Admitted != 88 {
		t.Fatalf("ordinary admission: %+v", b.Snapshot())
	}
	for i := range 8 {
		actor := string(rune('a' + i))
		ctx := WithRole(ctx, Handoff, actor)
		if err := Admit(ctx); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(Admit(ctx), ErrExhausted) {
			t.Fatal("same attempt drained another handoff")
		}
	}
	for range 4 {
		if err := Admit(WithRole(ctx, Coordinator, "")); err != nil {
			t.Fatal(err)
		}
	}
	if err := Admit(WithRole(ctx, Coordinator, "")); !errors.Is(err, ErrExhausted) {
		t.Fatal(err)
	}
	if b.Snapshot().Admitted != 100 {
		t.Fatal(b.Snapshot())
	}
}
func TestBudgetSmallLimitsCancellationAndLegacy(t *testing.T) {
	for _, limit := range []int{1, 2, 3, 10, 15} {
		b, _ := New(limit)
		ctx := WithRole(WithBudget(t.Context(), b), Coordinator, "")
		n := 0
		for Admit(ctx) == nil {
			n++
		}
		if n > limit {
			t.Fatalf("%d > %d", n, limit)
		}
	}
	if err := Admit(t.Context()); err != nil {
		t.Fatal(err)
	}
	b, _ := New(10)
	ctx, cancel := context.WithCancel(WithBudget(t.Context(), b))
	cancel()
	if !errors.Is(Admit(ctx), context.Canceled) || b.Snapshot().Admitted != 0 {
		t.Fatal("cancel consumed budget")
	}
	for _, n := range []int{-1, 0, 1000001} {
		if _, err := New(n); err == nil {
			t.Fatal("invalid limit accepted")
		}
	}
}

func TestUnusedWorkerReserveCanFinishSynthesisWithoutRaisingCeiling(t *testing.T) {
	b, _ := New(100)
	ctx := WithBudget(t.Context(), b)
	b.ReleaseHandoffs()
	if b.Snapshot().HandoffRemaining != 8 {
		t.Fatal("reserve released while investigation still possible")
	}
	for Admit(ctx) == nil {
	}
	b.ReleaseHandoffs()
	s := b.Snapshot()
	if s.CoordinatorRemaining != 12 || s.HandoffRemaining != 0 {
		t.Fatal(s)
	}
	for Admit(WithRole(ctx, Coordinator, "")) == nil {
	}
	if b.Snapshot().Admitted != 100 {
		t.Fatal("shared physical ceiling changed", b.Snapshot())
	}
	b.ReleaseHandoffs()
	if Admit(WithRole(ctx, Coordinator, "")) == nil {
		t.Fatal("repeated transfer created capacity")
	}
}

func TestParallelAttemptSizeIsStableWithinBatch(t *testing.T) {
	plain, _ := New(400)
	if got := ParallelStepLimit(WithParallelWorkers(WithBudget(t.Context(), plain), 13)); got != 0 {
		t.Fatalf("experimental ceiling enabled by default: %d", got)
	}
	b, _ := NewWithLimits(400, true, 0)
	ctx := WithBudget(t.Context(), b)
	batch := WithParallelWorkers(ctx, 13)
	want := b.Snapshot().WorkRemaining/14 - 1
	if err := Admit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := ParallelStepLimit(WithRole(batch, Work, "last-in-queue")); got != want {
		t.Fatalf("got %d, want %d", got, want)
	}
	if ParallelStepLimit(ctx) != 0 || ParallelStepLimit(WithParallelWorkers(ctx, 1)) != 0 || ParallelStepLimit(WithParallelWorkers(t.Context(), 13)) != 0 {
		t.Fatal("unexpected limit outside a budgeted batch")
	}
}

func TestCancellationDuringSettlementPreservesAdmission(t *testing.T) {
	b, _ := New(20)
	ctx := WithBudget(t.Context(), b)
	for range b.Snapshot().WorkRemaining {
		if err := Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(WithRole(ctx, Coordinator, ""))
	defer cancel()
	ctx = WithHandoffSettlement(ctx, func(*Budget) { cancel() })
	before := b.Snapshot()
	if err := Admit(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("admission returned %v", err)
	}
	if after := b.Snapshot(); after != before {
		t.Fatalf("cancelled admission changed budget: %+v -> %+v", before, after)
	}
}

func TestObservedTokensSaturate(t *testing.T) {
	b, _ := NewWithLimits(10, true, 1000)
	b.snapshot.ObservedTokens = math.MaxInt64 - 3
	for range 2 {
		b.ObserveTokens(8, true)
		if got := b.Snapshot().ObservedTokens; got != math.MaxInt64 {
			t.Fatalf("observed tokens = %d", got)
		}
	}
}

func TestLowTokenForecastIsAdvisory(t *testing.T) {
	b, _ := NewWithLimits(50, false, 1000)
	ctx := WithBudget(t.Context(), b)
	b.ObserveTokens(100, true)
	if strings.Contains(Notice(ctx), "last reported cost") {
		t.Fatal("early forecast")
	}
	b.ObserveTokens(300, true)
	b.ObserveTokens(10, false)
	if !strings.Contains(Notice(ctx), "about 2 more requests at the last reported cost (300 tokens each)") {
		t.Fatal(Notice(ctx))
	}
	b.ObserveTokens(700, true)
	if !strings.Contains(Notice(ctx), "about 0 more requests") || Admit(ctx) != nil || b.Snapshot().Admitted != 1 {
		t.Fatal("advisory cutoff changed admissions")
	}
}

func TestLastCoordinatorCallRespectsRoleAndReclaimsHandoffs(t *testing.T) {
	b, _ := New(6)
	ctx := WithRole(WithBudget(t.Context(), b), Coordinator, "")
	for b.Snapshot().WorkRemaining > 0 {
		if err := Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !LastCoordinatorCall(ctx) || LastCoordinatorCall(WithRole(ctx, Work, "worker")) || LastCoordinatorCall(WithRole(ctx, Handoff, "worker")) {
		t.Fatal(b.Snapshot())
	}
	ctx = WithHandoffSettlement(ctx, func(b *Budget) { b.ReleaseHandoffs() })
	if LastCoordinatorCall(ctx) {
		t.Fatalf("unused handoff was not returned: %+v", b.Snapshot())
	}
	if err := Admit(ctx); err != nil || !LastCoordinatorCall(ctx) {
		t.Fatal(b.Snapshot(), err)
	}
}

func TestCoordinatorSettlementConservesTwentyAdmissions(t *testing.T) {
	b, err := New(20)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithRole(WithBudget(t.Context(), b), Coordinator, "")
	ctx = WithHandoffSettlement(ctx, (*Budget).ReleaseHandoffs)
	check := func(work, handoff, coordinator, admitted int) {
		t.Helper()
		s := b.Snapshot()
		if s.WorkRemaining != work || s.HandoffRemaining != handoff || s.CoordinatorRemaining != coordinator || s.Admitted != admitted {
			t.Fatalf("unexpected budget %+v", s)
		}
	}
	check(15, 3, 2, 0)
	for range 15 {
		if err := Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check(0, 3, 2, 15)
	for left := 5; left > 0; left-- {
		if LastCoordinatorCall(ctx) != (left == 1) {
			t.Fatal(b.Snapshot())
		}
		check(0, 0, left, 20-left)
		if err := Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check(0, 0, 0, 20)
	if LastCoordinatorCall(ctx) || !errors.Is(Admit(ctx), ErrExhausted) {
		t.Fatal(b.Snapshot())
	}
}

func TestForecastBelowOneRequestDoesNotSpendOrDenySlots(t *testing.T) {
	b, err := NewWithLimits(20, false, 1000)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithBudget(t.Context(), b)
	b.ObserveTokens(600, true)
	b.ObserveTokens(300, true)
	before := b.Snapshot()
	for range 2 {
		n := Notice(ctx)
		if !strings.Contains(n, "about 0 more requests") || !strings.Contains(n, "not admission") || b.Snapshot() != before {
			t.Fatal(n, b.Snapshot())
		}
	}
	if err := Admit(ctx); err != nil || b.Snapshot().Admitted != before.Admitted+1 {
		t.Fatal(err, b.Snapshot())
	}
}

func TestForecastWarnsBeforeSharedDeliveryReserve(t *testing.T) {
	b, _ := NewWithLimits(160, false, 1000)
	ctx := WithBudget(t.Context(), b)
	for range 12 {
		if err := Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	b.ObserveTokens(100, true)
	before := b.Snapshot()
	if !strings.Contains(Notice(ctx), "about 9 more requests") || before != b.Snapshot() || Admit(ctx) != nil {
		t.Fatal("shared delivery warning missing or changed admission")
	}
}

func TestRunTokenLedger(t *testing.T) {
	cap := 10
	parent := BeginTokens(t.Context(), &cap)
	ChargeTokens(parent, 8, true, nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			child := BeginTokens(InheritTokens(parent)(t.Context()), nil)
			if Admit(child) != nil {
				t.Error("attempt inherited consumption")
			}
			ChargeTokens(child, 0, false, func() int { return 11 })
			if u := Tokens(child); u.Used != 11 || u.Overage != 1 || u.Estimated != 11 || u.Source != "inherited" || !errors.Is(Admit(child), ErrTokenLimit) {
				t.Errorf("usage %+v", u)
			}
		})
	}
	wg.Wait()
	if Tokens(parent).Used != 8 {
		t.Fatal("double debit")
	}
	zero := 0
	if Tokens(BeginTokens(parent, &zero)).Limit != 0 {
		t.Fatal("zero should override inherited role cap")
	}
	host := WithTokenCeiling(parent, 4)
	if Tokens(BeginTokens(host, &zero)).Limit != 4 {
		t.Fatal("host limit bypassed")
	}
	negative := -1
	if Tokens(BeginTokens(host, &negative)).Limit != 4 {
		t.Fatal("negative override bypassed host ceiling")
	}
	canceled, stop := context.WithCancel(parent)
	stop()
	if !errors.Is(Admit(canceled), context.Canceled) {
		t.Fatal("cancellation lost")
	}
}

func TestRunTokenPreflight(t *testing.T) {
	b, err := New(10)
	if err != nil {
		t.Fatal(err)
	}
	n := 100
	ctx := BeginTokens(WithBudget(t.Context(), b), &n)
	ChargeTokens(ctx, 80, true, nil)
	if !errors.Is(AdmitWithInput(ctx, 20), ErrTokenLimit) || b.Snapshot().Admitted != 0 || Tokens(ctx).Used != 80 {
		t.Fatal("rejected request debited")
	}
	if err := AdmitWithInput(ctx, 19); err != nil || b.Snapshot().Admitted != 1 {
		t.Fatalf("admission: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if !errors.Is(AdmitWithInput(canceled, 0), context.Canceled) || AdmitWithInput(t.Context(), 0) != nil {
		t.Fatal("unexpected preflight")
	}
}

func TestChargeTokensSeparatesReportedFromEstimatedUsage(t *testing.T) {
	b, err := NewWithLimits(10, false, 500)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithBudget(t.Context(), b)
	ChargeTokens(ctx, 7, true, nil)
	n := 100
	ctx = BeginTokens(ctx, &n)
	ChargeTokens(ctx, 12, true, nil)
	ChargeTokens(ctx, 0, false, func() int { return 9 })
	if got := b.Snapshot().ObservedTokens; got != 19 {
		t.Fatalf("connection observed %d, want 19 reported tokens", got)
	}
	if got := Tokens(ctx); got.Used != 21 || got.Estimated != 9 {
		t.Fatalf("run usage: %+v", got)
	}
}

func TestRejectedInputPreservesCoordinatorHandoffs(t *testing.T) {
	b, err := New(6)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithRole(WithBudget(t.Context(), b), Coordinator, "")
	for b.Snapshot().WorkRemaining > 0 {
		if err := Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ctx = WithHandoffSettlement(ctx, func(b *Budget) { b.ReleaseHandoffs() })
	limit := 100
	ctx = BeginTokens(ctx, &limit)
	before := b.Snapshot()
	if err := AdmitWithInput(ctx, limit); !errors.Is(err, ErrTokenLimit) || b.Snapshot() != before {
		t.Fatalf("oversized request changed budget: %v %+v", err, b.Snapshot())
	}
	for i := 0; i < before.CoordinatorRemaining+before.HandoffRemaining; i++ {
		if err := AdmitWithInput(ctx, 1); err != nil {
			t.Fatalf("lost coordinator slot %d after smaller retry: %v", i, err)
		}
	}
	if after := b.Snapshot(); before.HandoffRemaining == 0 || after.HandoffRemaining != 0 || after.CoordinatorRemaining != 0 {
		t.Fatalf("handoff settlement: before %+v after %+v", before, after)
	}
}

func TestUnreportedUsageWithoutEstimator(t *testing.T) {
	b, err := NewWithLimits(20, false, 1000)
	if err != nil {
		t.Fatal(err)
	}
	limit := 10
	ctx := BeginTokens(WithBudget(t.Context(), b), &limit)
	ChargeTokens(ctx, 0, false, nil)
	ChargeTokens(ctx, 4, false, nil)
	if got := Tokens(ctx); got.Used != 5 || got.Estimated != 5 || b.Snapshot().ObservedTokens != 0 {
		t.Fatalf("usage=%+v shared=%+v", got, b.Snapshot())
	}
	uncapped := BeginTokens(t.Context(), nil)
	ChargeTokens(uncapped, 4, false, nil)
	if got := Tokens(uncapped); got.Used != 0 || got.Estimated != 0 {
		t.Fatal(got)
	}
}

func TestResolveTokenBudget(t *testing.T) {
	parentLimit, zero, negative, small := 100, 0, -1, 40
	parent := BeginTokens(t.Context(), &parentLimit)
	ChargeTokens(parent, 75, false, nil)
	before := Tokens(parent)
	for _, tc := range []struct {
		name        string
		role        *int
		host, limit int64
		source      string
	}{
		{"fresh inherited", nil, 0, 100, "inherited"},
		{"negative inherits", &negative, 0, 100, "inherited"},
		{"zero clears", &zero, 0, 0, ""},
		{"host survives zero", &zero, 50, 50, "host"},
		{"host wins tie", &small, 40, 40, "host"},
		{"role tighter", &small, 60, 40, "role"},
		{"inherited tighter", nil, 120, 100, "inherited"},
		{"host tighter", nil, 60, 60, "host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithTokenCeiling(parent, tc.host)
			u := ResolveTokenBudget(ctx, tc.role)
			if u.Limit != tc.limit || u.Source != tc.source || u.Used != 0 || u.Estimated != 0 || u.Overage != 0 {
				t.Fatalf("planned %+v", u)
			}
			if got := Tokens(BeginTokens(ctx, tc.role)); got != u || Tokens(parent) != before {
				t.Fatalf("started %+v, parent %+v", got, Tokens(parent))
			}
		})
	}
}

func TestTokenCeilingCannotBeRelaxed(t *testing.T) {
	for _, tc := range []struct{ saved, current, want int64 }{
		{0, -1, 0}, {0, 60, 60}, {60, 0, 60}, {60, 80, 60}, {80, 60, 60}, {60, 60, 60},
	} {
		ctx := WithTokenCeiling(t.Context(), tc.current)
		resumed := TighterTokenCeiling(TokenCeiling(ctx), tc.saved)
		nested := TokenCeiling(WithTokenCeiling(ctx, tc.saved))
		if resumed != tc.want || nested != tc.want {
			t.Fatalf("saved=%d current=%d resumed=%d nested=%d want=%d", tc.saved, tc.current, resumed, nested, tc.want)
		}
	}
}

func TestBackgroundStepYieldReservesIntegrationShare(t *testing.T) {
	b, _ := NewWithLimits(110, true, 0)
	ctx := WithBudget(t.Context(), b)
	peers := 0
	yield := b.BackgroundYield(func() int { return peers })
	peers = 4
	limit := ParallelStepLimit(WithParallelWorkers(ctx, 5))
	if limit != 15 || yield(limit-1) || !yield(limit) {
		t.Fatal("expected five workers plus integration, with a report per worker")
	}
	for b.Snapshot().WorkRemaining > 5+16 {
		if err := Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !yield(7) || yield(0) {
		t.Fatal("late worker did not preserve calls for reports and integration")
	}
	peers = 0
	if yield(7) {
		t.Fatal("finished workers still reserved handoffs")
	}
	for b.Snapshot().WorkRemaining > 1+16 {
		if err := Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !yield(8) {
		t.Fatal("last worker spent the integration reserve")
	}
}

// Replay the call counts from a five-worker delivery. The coordinator uses
// the same ordinary pool for review and must still be able to start tests.
func TestBackgroundWorkersLeaveCapacityForVerification(t *testing.T) {
	b, _ := New(110)
	ctx := WithBudget(t.Context(), b)
	spend := func(n int) {
		t.Helper()
		for range n {
			if err := Admit(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	spend(16)
	workers := 5
	yield := b.BackgroundYield(func() int { return workers - 1 })
	if yield(0) || yield(1) {
		t.Fatal("first step was blocked")
	}
	// Four siblings finish in 8, 9, 11 and 12 calls.
	spend(8 + 9 + 11 + 12)
	workers = 1
	steps := 0
	for !yield(steps) {
		spend(1)
		steps++
	}
	spend(1)  // worker report
	spend(18) // coordinator review, merge and verification dispatch
	if steps != 12 || b.Snapshot().WorkRemaining != 11 {
		t.Fatalf("steps=%d budget=%+v", steps, b.Snapshot())
	}
	// A prior report still being delivered at startup must not cap a new
	// verification attempt that runs alone from its first step onward.
	workers = 2
	verify := b.BackgroundYield(func() int { return workers - 1 })
	for step := range 10 {
		if step == 1 {
			workers = 1
		}
		if verify(step) {
			t.Fatalf("verification inherited a previous batch limit at %d", step)
		}
		spend(1)
	}
	spend(1)
	if s := b.Snapshot(); s.HandoffRemaining != 8 || s.CoordinatorRemaining != 4 || s.WorkRemaining != 0 {
		t.Fatal(s)
	}
}
