package agent

import (
	"context"
	"fmt"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/agent/policy/builtin"
	"nekocode/internal/testutil"
	"nekocode/tools"
)

func newTestAgent() *Agent {
	ctxMgr := ctxmgr.New(ctxmgr.Config{SystemPrompt: "test", ContextWindow: 128000})
	reg := tools.New()
	gov := policy.New()
	builtin.Register(gov)
	agent := New(context.Background(), Config{
		Context: ctxMgr,
		Tools:   reg,
		Policy:  gov,
	})
	return agent
}

func TestHandleText_GarbledToolCall_NotRecorded(t *testing.T) {
	a := newTestAgent()

	rr := &reasoningResult{
		Action:          actionChat,
		ActionInput:     "",
		GarbledToolCall: true,
	}

	msgCountBefore := a.deps.ctxMgr.Len()
	finished := a.turnRunner.handleText(rr, nil)

	// The built-in garbled_circuit_breaker turns a format error into a hint so
	// the model redoes the call with the native tool channel, so the turn must
	// keep going rather than end silently.
	if finished {
		t.Error("expected finished=false: the format-error hint should schedule a retry")
	}
	if a.deps.ctxMgr.Len() != msgCountBefore {
		t.Errorf("expected no messages added to context, got %d (was %d)",
			a.deps.ctxMgr.Len(), msgCountBefore)
	}
	pending := a.run.pendingHints
	if len(pending) != 1 {
		t.Fatalf("pending hints = %+v, want one format-correction hint", pending)
	}
	if pending[0].Type != "garbled_tool_call" {
		t.Errorf("hint type = %q", pending[0].Type)
	}
}

func TestHandleText_NormalChat_Recorded(t *testing.T) {
	a := newTestAgent()

	rr := &reasoningResult{
		Action:      actionChat,
		ActionInput: "Hello, world!",
	}

	msgCountBefore := a.deps.ctxMgr.Len()
	finished := a.turnRunner.handleText(rr, nil)

	if !finished {
		t.Error("expected finished=true for normal chat")
	}
	if a.deps.ctxMgr.Len() != msgCountBefore+1 {
		t.Errorf("expected 1 message added to context, got %d (was %d)",
			a.deps.ctxMgr.Len(), msgCountBefore)
	}
}

func TestStopHooksSetStructuredFinalIntent(t *testing.T) {
	a := newTestAgent()
	a.Reset()
	var intent policy.FinalIntent
	testutil.Check(t, a.deps.gov.Register(policy.Hook{
		Name:  "capture-intent",
		Point: policy.Stop,
		Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
			intent = s.Facts().Response.Intent
			return nil, nil
		},
	}))

	ok := &reasoningResult{
		Action:      actionChat,
		ActionInput: "done",
	}
	a.turnRunner.applyStopHooks(ok, isRecordableText(ok), nil)
	if intent != policy.FinalIntentFinal {
		t.Fatalf("final intent = %q, want final", intent)
	}

	garbled := &reasoningResult{
		Action:          actionChat,
		GarbledToolCall: true,
	}
	a.turnRunner.applyStopHooks(garbled, isRecordableText(garbled), nil)
	if intent != policy.FinalIntentFormatError {
		t.Fatalf("garbled intent = %q, want format_error", intent)
	}
}

func TestPostToolStopClearsStaleFinalText(t *testing.T) {
	ctxMgr := ctxmgr.New(ctxmgr.Config{SystemPrompt: "test", ContextWindow: 128000})
	reg := tools.New()
	a := New(context.Background(), Config{Context: ctxMgr, Tools: reg})

	a.run.lastText = "previous text"
	a.run.finalText = "stale final"
	stop := policy.StopCompleted
	a.toolRunner.applyPolicyResults([]policy.Result{{Decision: &policy.Decision{Action: policy.Terminate, StopReason: stop}}})

	if a.run.lastText != "" {
		t.Fatalf("lastText = %q, want cleared", a.run.lastText)
	}
	if a.run.finalText != "" {
		t.Fatalf("finalText = %q, want cleared", a.run.finalText)
	}
}

func TestTurnTreatsCanceledContextAsInterrupt(t *testing.T) {
	a := newTestAgent()
	a.Abort()
	if !a.loopRunner.runTurn("", nil) || a.run.err != nil || a.run.stopReason != policy.StopInterrupted {
		t.Fatalf("cancellation was not reported as interruption: %v %v", a.run.err, a.run.stopReason)
	}
}

func TestRejectedFinalNeverPassesAfterRetryExhaustion(t *testing.T) {
	a := newTestAgent()
	resets := 0
	a.stream.ResetText = func() { resets++ }
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "deny", Point: policy.Stop, Guard: true, Run: func(context.Context, policy.State) (*policy.Result, error) {
		return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "not allowed"}}, nil
	}}))
	rr := &reasoningResult{Action: actionChat, ActionInput: "blocked answer"}
	finished := false
	for i := 0; i < 10; i++ {
		if a.turnRunner.handleText(rr, nil) {
			finished = true
			break
		}
	}
	if resets == 0 {
		t.Fatal("rejected streamed text was not discarded")
	}
	if !finished || a.run.err == nil {
		t.Fatal("expected explicit failure when rejection retries exhaust")
	}
	result := a.loopRunner.finishRun(nil)
	if result.Error == nil || result.FinalOutput != "" || a.run.finalText != "" {
		t.Fatalf("blocked answer accepted: %+v", result)
	}
	for _, m := range a.deps.ctxMgr.Build() {
		if m.Role == "assistant" && m.Content == "blocked answer" {
			t.Fatal("blocked answer persisted")
		}
	}
}

func TestCompletedStopCannotApproveRejectedAnswer(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprint(reverse), func(t *testing.T) {
			a := newTestAgent()
			completed := policy.StopCompleted
			hooks := []policy.Hook{
				{Name: "deny", Point: policy.Stop, Guard: true, Run: func(context.Context, policy.State) (*policy.Result, error) {
					return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "must not publish"}}, nil
				}},
				{Name: "finish", Point: policy.Stop, Run: func(context.Context, policy.State) (*policy.Result, error) {
					return &policy.Result{Decision: &policy.Decision{Action: policy.Terminate, StopReason: completed}}, nil
				}},
			}
			if reverse {
				hooks[0], hooks[1] = hooks[1], hooks[0]
			}
			for _, h := range hooks {
				if err := a.deps.gov.Register(h); err != nil {
					t.Fatal(err)
				}
			}
			rr := &reasoningResult{Action: actionChat, ActionInput: "rejected content"}
			if !a.turnRunner.handleText(rr, nil) {
				t.Fatal("terminal decision did not finish")
			}
			result := a.loopRunner.finishRun(nil)
			if result.Error == nil || result.FinalOutput != "" {
				t.Fatalf("rejected output was accepted: %+v", result)
			}
			for _, m := range a.deps.ctxMgr.Build() {
				if m.Role == "assistant" && m.Content == rr.ActionInput {
					t.Fatal("rejected output persisted")
				}
			}
		})
	}
}

func TestStopHintsPreserveOrderWithinOneRetry(t *testing.T) {
	a := newTestAgent()
	out := policy.Outcome{Hints: []policy.Hint{{Content: "first"}, {Content: "second"}, {Content: "third"}}}
	handled, finished := a.turnRunner.applyStopOutcome(out, &reasoningResult{Action: actionChat, ActionInput: "draft"}, true, nil)
	if !handled || finished || a.run.step != 1 || len(a.run.pendingHints) != 3 {
		t.Fatalf("handled=%v finished=%v step=%d hints=%v", handled, finished, a.run.step, a.run.pendingHints)
	}
	for i, h := range out.Hints {
		if a.run.pendingHints[i].Content != h.Content {
			t.Fatalf("reordered hints: %v", a.run.pendingHints)
		}
	}
}
