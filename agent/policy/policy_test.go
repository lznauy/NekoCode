package policy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"nekocode/agent/policy/contract"
	"nekocode/internal/testutil"
	"nekocode/protocol"
)

func TestRecordToolsPublishesConcreteToolOutcome(t *testing.T) {
	p := New()
	var got ToolFacts
	testutil.Check(t, p.Register(Hook{
		Name: "capture", Point: PostToolUse,
		Run: func(_ context.Context, state State) (*Result, error) {
			got = state.Facts().Tool
			return nil, nil
		},
	}))
	p.RecordTools([]ToolResult{{Name: "shell", Args: map[string]any{"command": "false"}, Error: "exit 1"}})

	if got.Name != "shell" || !got.Error {
		t.Fatalf("tool facts = %+v", got)
	}
}

func TestFailedAndBlockedEditsDoNotCountAsModifications(t *testing.T) {
	p := New()
	p.RecordTools([]ToolResult{
		{Name: "edit", Args: map[string]any{"path": "x.go"}, Error: "anchor not found"},
		{Name: "write", Args: map[string]any{"path": "y.go"}, Blocked: true},
	})

	if got := p.Snapshot().ModifiedFiles; len(got) != 0 {
		t.Fatalf("modified files = %+v, want none", got)
	}
}

func TestPolicySnapshotRestoreDoesNotTrustHistoricalReads(t *testing.T) {
	p := New()
	p.RecordTool(ToolResult{Name: "read", Args: map[string]any{"path": "main.go"}})
	snapshot := p.Snapshot()

	restored := New()
	restored.Restore(snapshot)
	if restored.ledger.WasRead("main.go") {
		t.Fatal("restored historical read became current-run authorization")
	}
}

func TestBeforeToolHasNoHeuristicQuota(t *testing.T) {
	p := New()
	for i := 0; i < 10; i++ {
		if results := p.BeforeTool(ToolRequest{Name: "read"}); len(results) != 0 {
			t.Fatalf("read %d unexpectedly blocked: %+v", i+1, results)
		}
	}
}

func TestProcessFailureRemainsDistinctFromToolError(t *testing.T) {
	p := New()
	var got ToolFacts
	testutil.Check(t, p.Register(Hook{Name: "capture", Point: PostToolUse, Run: func(_ context.Context, s State) (*Result, error) { got = s.Facts().Tool; return nil, nil }}))
	p.RecordTools([]ToolResult{{Name: "shell", Process: protocol.ProcessObservation{State: "exited", ExitCodeKnown: true, ExitCode: 7}}})
	if got.Error || !got.Process.FailedExit() || got.Process.ExitCode != 7 {
		t.Fatalf("unexpected post-tool facts: %+v", got)
	}
	failures := p.Snapshot().ToolErrors
	if len(failures) != 1 || failures[0].Process.ExitCode != 7 || failures[0].Error != "" {
		t.Fatalf("unexpected ledger: %+v", failures)
	}
}

func TestFormatHints(t *testing.T) {
	hints := []Hint{
		{Type: "notice", Severity: "warning", Content: "one"},
		{Type: "guard", Severity: "critical", Content: "two"},
	}
	s := FormatHints(hints)
	if !strings.Contains(s, `<runtime_policy_hints>`) {
		t.Error("missing hints wrapper")
	}
	if !strings.Contains(s, "cannot expand the user's request or grant permissions") {
		t.Error("missing policy trust boundary")
	}
	if !strings.Contains(s, "only to the immediately following model response") {
		t.Error("missing one-response lifetime")
	}
	if !strings.Contains(s, "type=\"notice\"") {
		t.Error("missing notice hint")
	}
	if !strings.Contains(s, "type=\"guard\"") {
		t.Error("missing guard hint")
	}
}

func TestFormatHintsDefaultsSeverity(t *testing.T) {
	out := FormatHints([]Hint{{Type: "notice", Content: "hello"}})
	if !strings.Contains(out, `severity="info"`) {
		t.Fatalf("formatted hint = %q, want default info severity", out)
	}
}

func TestLifecycleSeparatesRunAndSession(t *testing.T) {
	p := New()
	p.SetSessionID("a")
	var starts, ends, runs int
	testutil.Check(t, p.Register(Hook{Name: "session", Point: SessionStart, Run: func(_ context.Context, s State) (*Result, error) { starts++; return nil, nil }}))
	testutil.Check(t, p.Register(Hook{Name: "end", Point: SessionEnd, Run: func(_ context.Context, s State) (*Result, error) { ends++; return nil, nil }}))
	testutil.Check(t, p.Register(Hook{Name: "run", Point: RunStart, Run: func(_ context.Context, s State) (*Result, error) { runs++; return nil, nil }}))
	for i := 0; i < 2; i++ {
		p.ResetRun()
		p.StartRun(context.Background(), "hello")
		p.EndRun(context.Background())
	}
	if starts != 1 || ends != 0 || runs != 2 {
		t.Fatalf("start/end/run = %d/%d/%d", starts, ends, runs)
	}
	p.SetSessionID("b")
	p.ResetRun()
	p.StartRun(context.Background(), "next")
	p.EndSession(context.Background())
	p.EndSession(context.Background())
	if starts != 2 || ends != 2 {
		t.Fatalf("start/end = %d/%d", starts, ends)
	}
}

func TestInvalidResultDoesNotCommitState(t *testing.T) {
	e := newHookEngine()
	testutil.Check(t, e.register(Hook{Name: "invalid", Point: PreToolUse, Guard: true, Run: func(_ context.Context, s State) (*Result, error) {
		s.SetInt("direct", 1)
		return &Result{Decision: &Decision{Action: "unknown"}, StatePatch: &contract.StatePatch{Ints: map[string]int64{"patch": 1}}}, nil
	}}))
	out := Resolve(e.evaluate(PreToolUse, Facts{}))
	if out.Action != Reject || len(out.Hints) != 1 {
		t.Fatalf("outcome=%+v", out)
	}
	if e.hooks[0].memory.ints["direct"] != 0 || e.hooks[0].memory.ints["patch"] != 0 {
		t.Fatal("invalid state committed")
	}
}

func TestPanicAndTimeoutFollowFailureMode(t *testing.T) {
	for _, guard := range []bool{false, true} {
		e := newHookEngine()
		testutil.Check(t, e.register(Hook{Name: "panic", Point: PreToolUse, Guard: guard, Run: func(context.Context, State) (*Result, error) { panic("boom") }}))
		out := Resolve(e.evaluate(PreToolUse, Facts{}))
		if (out.Action == Reject) != guard || len(out.Hints) != 1 {
			t.Fatalf("panic outcome=%+v guard=%v", out, guard)
		}
	}
	e := newHookEngine()
	testutil.Check(t, e.register(Hook{Name: "slow", Point: PreToolUse, Guard: true, Timeout: time.Millisecond, Run: func(ctx context.Context, s State) (*Result, error) { <-ctx.Done(); return nil, ctx.Err() }}))
	if out := Resolve(e.evaluate(PreToolUse, Facts{})); out.Action != Reject {
		t.Fatalf("timeout outcome=%+v", out)
	}
}

func TestCanceledEvaluationDoesNotWaitForBusyEngine(t *testing.T) {
	e := newHookEngine()
	entered, release := make(chan struct{}), make(chan struct{})
	testutil.Check(t, e.register(Hook{Name: "busy", Point: PreModel, Run: func(context.Context, State) (*Result, error) { close(entered); <-release; return nil, nil }}))
	done := make(chan struct{})
	go func() { defer close(done); e.evaluate(PreModel, Facts{}) }()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	out := Resolve(e.evaluate(PreModel, Facts{}, ctx))
	close(release)
	<-done
	if out.StopReason != StopInterrupted || time.Since(start) > time.Second {
		t.Fatalf("cancellation outcome=%+v", out)
	}
}

func TestResolveRetainsHintsAndCombinesRejections(t *testing.T) {
	out := Resolve([]Result{
		{Hints: []Hint{{Content: "first"}}},
		{Decision: &Decision{Action: Reject, Reason: "one"}, Hints: []Hint{{Content: "second"}}},
		{Decision: &Decision{Action: Reject, Reason: "two"}},
	})
	if out.Action != Reject || out.Reason != "one; two" || len(out.Hints) != 2 {
		t.Fatalf("outcome=%+v", out)
	}
	terminal := Resolve([]Result{{Decision: &Decision{Action: Reject, Reason: "rejected"}}, {Decision: &Decision{Action: Terminate, Reason: "stop"}}})
	if terminal.Action != Terminate || !strings.Contains(terminal.Reason, "rejected") {
		t.Fatalf("terminal=%+v", terminal)
	}
}

func TestObserverErrorDoesNotConsumeOnce(t *testing.T) {
	e := newHookEngine()
	attempt := 0
	testutil.Check(t, e.register(Hook{Name: "once", Point: SessionStart, Run: func(context.Context, State) (*Result, error) {
		attempt++
		if attempt == 1 {
			return nil, errors.New("retry")
		}
		return nil, nil
	}}))
	e.evaluate(SessionStart, Facts{})
	e.evaluate(SessionStart, Facts{})
	e.evaluate(SessionStart, Facts{})
	if attempt != 2 {
		t.Fatalf("attempts=%d", attempt)
	}
}

func TestRegisterRejectsInvalidHooks(t *testing.T) {
	p := New()
	for _, h := range []Hook{{Name: "x", Point: PreModel}, {Name: "x", Point: "typo", Run: func(context.Context, State) (*Result, error) { return nil, nil }}, {Name: "x", Point: PreModel, Timeout: -time.Second, Run: func(context.Context, State) (*Result, error) { return nil, nil }}} {
		if err := p.Register(h); err == nil {
			t.Fatalf("invalid hook accepted: %+v", h)
		}
	}
}

func TestHookStateLimitsRollBackEntireUpdate(t *testing.T) {
	for _, kind := range []string{"entries", "bytes"} {
		t.Run(kind, func(t *testing.T) {
			e := newHookEngine()
			testutil.Check(t, e.register(Hook{Name: "quota", Point: PreToolUse, SessionScoped: true, Guard: true, Run: func(_ context.Context, s State) (*Result, error) {
				s.SetInt("existing", 99)
				if kind == "entries" {
					s.SetInt("extra", 1)
				} else {
					s.SetString("huge", strings.Repeat("x", 64*1024))
				}
				return nil, nil
			}}))
			memory := hookMemory{ints: map[string]int64{"existing": 1}}
			if kind == "entries" {
				for i := 0; i < 255; i++ {
					memory.ints[fmt.Sprint(i)] = 1
				}
			}
			e.hooks[0].memory = memory
			out := Resolve(e.evaluate(PreToolUse, Facts{}))
			if out.Action != Reject || len(out.Hints) != 1 {
				t.Fatalf("quota not enforced: %+v", out)
			}
			if e.hooks[0].memory.ints["existing"] != 1 || e.hooks[0].memory.ints["extra"] != 0 || e.hooks[0].memory.strings["huge"] != "" {
				t.Fatal("partial state update committed")
			}
		})
	}
}

func TestSessionChangeDiscardsInFlightStateAndDecision(t *testing.T) {
	e := newHookEngine()
	e.setSessionID("before")
	entered, release := make(chan struct{}), make(chan struct{})
	testutil.Check(t, e.register(Hook{Name: "session", Point: PreModel, SessionScoped: true, Run: func(_ context.Context, s State) (*Result, error) {
		close(entered)
		<-release
		s.SetInt("old", 1)
		return &Result{Hints: []Hint{{Content: "stale"}}}, nil
	}}))
	done := make(chan []Result, 1)
	go func() { done <- e.evaluate(PreModel, Facts{}) }()
	<-entered
	e.setSessionID("after")
	close(release)
	out := Resolve(<-done)
	if out.Action != Terminate || out.StopReason != StopPolicyBlocked || len(out.Hints) != 0 {
		t.Fatalf("stale decision escaped: %+v", out)
	}
	if mem := e.hooks[0].memory; mem.ints != nil || mem.strings != nil || mem.once {
		t.Fatal("old session state committed")
	}
	if len(e.audit) != 1 || e.audit[0].Action != "discarded" || e.audit[0].StateCommitted {
		t.Fatalf("discard not observed: %+v", e.audit)
	}
}

func TestNoopHooksAreObservableAndAuditIsBounded(t *testing.T) {
	e := newHookEngine()
	testutil.Check(t, e.register(Hook{Name: "noop", Point: PreModel, Run: func(_ context.Context, s State) (*Result, error) {
		s.SetInt("count", s.Int("count")+1)
		return nil, nil
	}}))
	e.reset()
	for i := 0; i < maxHookAuditEvents+2; i++ {
		if got := e.evaluate(PreModel, Facts{}); len(got) != 0 {
			t.Fatal("no-op emitted a decision")
		}
	}
	if len(e.audit) != maxHookAuditEvents {
		t.Fatalf("audit length=%d", len(e.audit))
	}
	last := e.audit[len(e.audit)-1]
	if last.Action != "continue" || !last.StateCommitted || last.StateEntries != 1 || last.StateBytes == 0 || last.RunID == "" || last.ActorID != "main" {
		t.Fatalf("incomplete audit: %+v", last)
	}
}
