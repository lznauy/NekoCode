package policy

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
)

func TestHookStatePersistsAndIsPrivate(t *testing.T) {
	engine := newHookEngine()
	var firstSeen, secondSeen int64
	testutil.Check(t, engine.register(Hook{
		Name:  "first",
		Point: PreModel,
		Run: func(_ context.Context, state State) (*Result, error) {
			firstSeen = state.Int("count")
			state.SetInt("count", firstSeen+1)
			return nil, nil
		},
	}))
	testutil.Check(t, engine.register(Hook{
		Name:  "second",
		Point: PreModel,
		Run: func(_ context.Context, state State) (*Result, error) {
			secondSeen = state.Int("count")
			return nil, nil
		},
	}))

	engine.evaluate(PreModel, Facts{})
	engine.evaluate(PreModel, Facts{})
	if firstSeen != 1 {
		t.Fatalf("first hook count = %d, want 1 on second evaluation", firstSeen)
	}
	if secondSeen != 0 {
		t.Fatalf("second hook observed first hook state: %d", secondSeen)
	}
}

func TestHookReceivesImmutableFactsValue(t *testing.T) {
	engine := newHookEngine()
	facts := Facts{
		Tool: ToolFacts{Args: map[string]any{"path": "main.go"}},
	}
	testutil.Check(t, engine.register(Hook{
		Name:  "capture",
		Point: PreModel,
		Run: func(_ context.Context, state State) (*Result, error) {
			got := state.Facts()
			got.Tool.Args["path"] = "changed.go"
			return nil, nil
		},
	}))

	engine.evaluate(PreModel, facts)
	if facts.Tool.Args["path"] != "main.go" {
		t.Fatalf("source args mutated: %+v", facts.Tool.Args)
	}
}

func TestHookAuditAndStats(t *testing.T) {
	engine := newHookEngine()
	engine.setSessionID("session-1")
	testutil.Check(t, engine.register(Hook{
		Name:  "block",
		Point: PreToolUse,
		Run: func(context.Context, State) (*Result, error) {
			return &Result{Decision: &Decision{Action: Reject, Reason: "read first"}}, nil
		},
	}))

	engine.evaluate(PreToolUse, Facts{Tool: ToolFacts{Name: "edit"}})
	stats := engine.summary()
	if !strings.Contains(stats, "reject=block") || !strings.Contains(stats, "block@pre_tool_use:reject") {
		t.Fatalf("stats = %q", stats)
	}
	if second := engine.summary(); second != stats {
		t.Fatalf("second summary = %q, want stable %q", second, stats)
	}
}

func TestUnregisterWhereRemovesHookAndState(t *testing.T) {
	engine := newHookEngine()
	testutil.Check(t, engine.register(Hook{
		Name:  "drop",
		Point: PreModel,
		Run: func(_ context.Context, state State) (*Result, error) {
			state.SetInt("count", 1)
			return nil, nil
		},
	}))
	engine.evaluate(PreModel, Facts{})
	entry := engine.hooks[0]
	engine.unregisterPrefix("drop")

	if len(engine.hooks) != 0 {
		t.Fatalf("hooks = %+v, want empty", engine.hooks)
	}
	if !entry.retired || entry.memory.ints != nil {
		t.Fatal("unregistered hook state was retained")
	}
}

func TestRegisterReplacesHookWithSameName(t *testing.T) {
	engine := newHookEngine()
	testutil.Check(t, engine.register(Hook{Name: "guard", Point: PreModel, Run: func(context.Context, State) (*Result, error) { return nil, nil }}))
	testutil.Check(t, engine.register(Hook{Name: "guard", Point: Stop, Run: func(context.Context, State) (*Result, error) { return nil, nil }}))

	hooks := engine.hooks
	if len(hooks) != 1 || hooks[0].Point != Stop {
		t.Fatalf("hooks = %+v, want replacement", hooks)
	}
}

func TestHookNestedFactsAreIsolated(t *testing.T) {
	e := newHookEngine()
	facts := Facts{Tool: ToolFacts{Args: map[string]any{"nested": map[string]any{"value": "original"}, "list": []any{"original"}}}}
	testutil.Check(t, e.register(Hook{Name: "mutate", Point: PreModel, Run: func(_ context.Context, s State) (*Result, error) {
		s.Facts().Tool.Args["nested"].(map[string]any)["value"] = "changed"
		s.Facts().Tool.Args["list"].([]any)[0] = "changed"
		return nil, nil
	}}))
	testutil.Check(t, e.register(Hook{Name: "observe", Point: PreModel, Run: func(_ context.Context, s State) (*Result, error) {
		if s.Facts().Tool.Args["nested"].(map[string]any)["value"] != "original" || s.Facts().Tool.Args["list"].([]any)[0] != "original" {
			t.Error("nested facts leaked between hooks")
		}
		return nil, nil
	}}))
	e.evaluate(PreModel, facts)
	if facts.Tool.Args["nested"].(map[string]any)["value"] != "original" {
		t.Error("source facts mutated")
	}
}

func TestReplacingInFlightHookDoesNotRestoreOldState(t *testing.T) {
	e := newHookEngine()
	entered, release := make(chan struct{}), make(chan struct{})
	testutil.Check(t, e.register(Hook{Name: "replace", Point: PreModel, Run: func(_ context.Context, s State) (*Result, error) {
		close(entered)
		<-release
		s.SetInt("old", 1)
		return nil, nil
	}}))
	done := make(chan struct{})
	go func() { defer close(done); e.evaluate(PreModel, Facts{}) }()
	<-entered
	testutil.Check(t, e.register(Hook{Name: "replace", Point: PreModel, Run: func(_ context.Context, s State) (*Result, error) {
		if s.Int("old") != 0 {
			t.Error("old callback restored state")
		}
		return nil, nil
	}}))
	close(release)
	<-done
	e.evaluate(PreModel, Facts{})
}

func TestResolvePrioritizesStopOverEarlierHint(t *testing.T) {
	e := newHookEngine()
	testutil.Check(t, e.register(Hook{Name: "hint", Point: Stop, Run: func(context.Context, State) (*Result, error) { return &Result{Hints: []Hint{{Content: "revise"}}}, nil }}))
	reason := StopFormatError
	testutil.Check(t, e.register(Hook{Name: "stop", Point: Stop, Run: func(context.Context, State) (*Result, error) {
		return &Result{Decision: &Decision{Action: Terminate, StopReason: reason}}, nil
	}}))
	got := e.evaluate(Stop, Facts{})
	if len(got) != 2 || Resolve(got).Action != Terminate {
		t.Fatalf("stop must precede hint: %+v", got)
	}
}

func TestUnsupportedActionsProduceDiagnostic(t *testing.T) {
	for _, point := range []HookPoint{UserSubmit, PreModel, PreToolUse, PostToolUse, PostToolBatch, Stop} {
		t.Run(string(point), func(t *testing.T) {
			e := newHookEngine()
			testutil.Check(t, e.register(Hook{Name: "invalid", Point: point, Run: func(context.Context, State) (*Result, error) {
				return &Result{Decision: &Decision{Action: "unknown"}}, nil
			}}))
			got := e.evaluate(point, Facts{})
			if len(got) != 1 || len(got[0].Hints) == 0 || got[0].Hints[0].Type != "hook_error" || got[0].Decision != nil {
				t.Fatalf("invalid action must be diagnosed: %+v", got)
			}
		})
	}
}

func TestDescribeTriggerMayReadRegistry(t *testing.T) {
	e := newHookEngine()
	testutil.Check(t, e.register(Hook{Name: "audit", Point: PreModel, Run: func(context.Context, State) (*Result, error) { return &Result{Hints: []Hint{{Content: "test"}}}, nil }, DescribeTrigger: func(State) string { return e.summary() }}))
	done := make(chan struct{})
	go func() { defer close(done); e.evaluate(PreModel, Facts{}) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("DescribeTrigger deadlocked on registry lock")
	}
}

func BenchmarkHookEvaluation(b *testing.B) {
	for _, point := range []HookPoint{PreToolUse, PreModel} {
		b.Run(string(point), func(b *testing.B) {
			e := newHookEngine()
			for i := range 32 {
				h := Hook{Name: fmt.Sprintf("hook-%d", i), Point: Stop, Run: func(context.Context, State) (*Result, error) { return nil, nil }}
				if i == 0 {
					h.Point = PreModel
				}
				if err := e.register(h); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				e.evaluate(point, Facts{})
			}
		})
	}
}

func TestUnregisterDuringEvaluationSkipsRetiredAndReplacementHooks(t *testing.T) {
	e := newHookEngine()
	calls := 0
	testutil.Check(t, e.register(Hook{Name: "plugin:first", Point: PreModel, Once: true, Run: func(_ context.Context, s State) (*Result, error) {
		s.SetInt("old", 1)
		e.unregisterPrefix("plugin:")
		if err := e.register(Hook{Name: "plugin:first", Point: PreModel, Once: true, Run: func(_ context.Context, s State) (*Result, error) {
			if s.Int("old") != 0 {
				t.Error("replacement inherited retired state")
			}
			calls++
			return nil, nil
		}}); err != nil {
			t.Fatal(err)
		}
		return &Result{Decision: &Decision{Action: Terminate}}, nil
	}}))
	testutil.Check(t, e.register(Hook{Name: "plugin:second", Point: PreModel, Run: func(context.Context, State) (*Result, error) {
		t.Error("unregistered callback executed")
		return nil, nil
	}}))
	if got := Resolve(e.evaluate(PreModel, Facts{})); got.Action != Continue || calls != 0 {
		t.Fatalf("registration changed the in-flight evaluation: %+v calls=%d", got, calls)
	}
	if len(e.audit) != 1 || e.audit[0].Action != "discarded" || e.audit[0].StateCommitted {
		t.Fatalf("audit=%+v", e.audit)
	}
	e.evaluate(PreModel, Facts{})
	e.evaluate(PreModel, Facts{})
	if calls != 1 {
		t.Fatalf("replacement ran %d times, want once", calls)
	}
}
