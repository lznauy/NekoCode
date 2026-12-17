package policy

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"nekocode/internal/testutil"
)

func TestInspectIsDetachedAndAvailableDuringExecution(t *testing.T) {
	p := New()
	p.SetSessionID("session")
	p.ResetRun()
	entered, release := make(chan struct{}), make(chan struct{})
	testutil.Check(t, p.Register(Hook{Name: "waiting", Point: PreModel, Run: func(_ context.Context, s State) (*Result, error) {
		close(entered)
		<-release
		s.SetString("secret", "private-state-value")
		return nil, nil
	}}))
	done := make(chan struct{})
	go func() { defer close(done); p.BeforeModel() }()
	<-entered
	inspection := p.Inspect()
	if inspection.Active == nil || inspection.Active.Hook != "waiting" || inspection.Active.EvaluationID != inspection.LastEvaluationID || inspection.RunID == "" {
		close(release)
		<-done
		t.Fatalf("incomplete active view: %+v", inspection)
	}
	inspection.Active.Hook = "changed"
	inspection.Hooks[0].Name = "changed"
	if got := p.Inspect(); got.Active.Hook != "waiting" || got.Hooks[0].Name != "waiting" {
		t.Error("caller mutated inspection state")
	}
	close(release)
	<-done
	final := p.Inspect()
	if final.Active != nil || len(final.Recent) != 1 || !final.Recent[0].StateCommitted || final.Recent[0].EvaluationID != inspection.LastEvaluationID || final.Hooks[0].StateEntries != 1 {
		t.Fatalf("incomplete final view: %+v", final)
	}
	final.Recent[0].Hook = "changed"
	if p.Inspect().Recent[0].Hook != "waiting" {
		t.Fatal("caller mutated audit ring")
	}
	raw, err := json.Marshal(final)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private-state-value") {
		t.Fatal("inspection exposed private state")
	}
}

func TestInspectCountersClassifyRejectedActions(t *testing.T) {
	p := New()
	p.ResetRun()
	for _, point := range []HookPoint{PreModel, PreToolUse, Stop} {
		if err := p.Register(Hook{Name: string(point), Point: point, Run: func(context.Context, State) (*Result, error) {
			return &Result{Decision: &Decision{Action: Reject, Reason: "denied"}}, nil
		}}); err != nil {
			t.Fatal(err)
		}
	}
	p.BeforeModel()
	p.BeforeTool(ToolRequest{Name: "read"})
	p.BeforeStop(TurnResult{})
	got := p.Inspect()
	if got.Counters.Evaluations != 3 || got.Counters.Rejections != 3 || got.Counters.BlockTools != 1 || got.Counters.BlockFinals != 1 {
		t.Fatalf("misclassified counters: %+v", got.Counters)
	}
	if got.LastEvaluationID != 3 || got.Recent[0].EvaluationID != 1 || got.Recent[2].EvaluationID != 3 {
		t.Fatalf("uncorrelated events: %+v", got.Recent)
	}
	p.ResetRun()
	if reset := p.Inspect(); reset.Counters.Evaluations != 0 || len(reset.Recent) != 0 || reset.LastEvaluationID != 0 || reset.RunID == got.RunID {
		t.Fatalf("run counters not reset: %+v", reset)
	}
}

func TestInspectConcurrentReadersAndEvaluations(t *testing.T) {
	p := New()
	p.ResetRun()
	testutil.Check(t, p.Register(Hook{Name: "counter", Point: PreModel, Run: func(_ context.Context, s State) (*Result, error) {
		s.SetInt("count", s.Int("count")+1)
		return nil, nil
	}}))
	var workers sync.WaitGroup
	for i := 0; i < 4; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := 0; j < 20; j++ {
				p.Inspect()
			}
		}()
	}
	for i := 0; i < 20; i++ {
		p.BeforeModel()
	}
	workers.Wait()
	if got := p.Inspect(); got.Counters.Evaluations != 20 || len(got.Recent) != 20 {
		t.Fatalf("missing observations: %+v", got)
	}
}

func diagnosticHook(name, version string) Hook {
	return Hook{Name: name, Point: PreModel, BehaviorVersion: version, Run: func(context.Context, State) (*Result, error) { return nil, nil }}
}

func TestConfigurationIsStableOrderedAndExplicit(t *testing.T) {
	a, b := New(), New()
	for _, p := range []*Policy{a, b} {
		testutil.Check(t, p.Register(diagnosticHook("first", "1")))
		testutil.Check(t, p.Register(diagnosticHook("second", "1")))
	}
	original := a.Configuration()
	if original != b.Configuration() || original.Incomplete || len(original.Hash) != 64 {
		t.Fatal("same declarations differ or are incomplete")
	}
	a.ResetRun()
	a.SetSessionID("private-session")
	if got := a.Configuration(); got != original {
		t.Fatal("run/session state changed configuration")
	}
	testutil.Check(t, a.Register(diagnosticHook("first", "1")))
	replaced := a.Configuration()
	if replaced.Hash != original.Hash || replaced.Revision <= original.Revision {
		t.Fatal("same declaration replacement lost stable hash/local revision")
	}
	testutil.Check(t, a.Register(diagnosticHook("first", "2")))
	if a.Configuration().Hash == original.Hash {
		t.Fatal("behavior version change was invisible")
	}
	reversed := New()
	testutil.Check(t, reversed.Register(diagnosticHook("second", "1")))
	testutil.Check(t, reversed.Register(diagnosticHook("first", "1")))
	if reversed.Configuration().Hash == original.Hash {
		t.Fatal("hook execution order ignored")
	}
	b.UnregisterPrefix("first")
	if b.Configuration().Revision <= original.Revision || b.Configuration().Hash == original.Hash {
		t.Fatal("removal not observed")
	}
	revision := b.Configuration().Revision
	b.UnregisterPrefix("missing")
	if b.Configuration().Revision != revision {
		t.Fatal("no-op removal advanced revision")
	}
}

func TestConfigurationDoesNotExecuteOrExposeHookState(t *testing.T) {
	p := New()
	secret := "credential-sentinel"
	invoked := false
	testutil.Check(t, p.Register(Hook{Name: "custom-" + secret, Point: PreModel, Run: func(context.Context, State) (*Result, error) { invoked = true; return nil, nil }}))
	configuration := p.Configuration()
	if invoked || !configuration.Incomplete {
		t.Fatal("custom callback executed or claimed complete")
	}
	raw, err := json.Marshal(configuration)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatal("declaration values leaked into diagnostic")
	}
	var absent *Policy
	if absent.Configuration().Incomplete {
		t.Fatal("empty policy has unknown callbacks")
	}
}

func TestConfigurationPreservesEffectiveTimeoutPrecision(t *testing.T) {
	a, b := New(), New()
	first, second := diagnosticHook("timeout", "1"), diagnosticHook("timeout", "1")
	first.Timeout = time.Millisecond
	second.Timeout = 1900 * time.Microsecond
	testutil.Check(t, a.Register(first))
	testutil.Check(t, b.Register(second))
	if a.Configuration().Hash == b.Configuration().Hash {
		t.Fatal("distinct effective timeouts have the same configuration hash")
	}
}
