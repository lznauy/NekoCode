package agent

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/agent/internal/kernel"
	"nekocode/agent/policy"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session/checkpoint"
)

func TestMain(m *testing.M) {
	// Explicit live evaluations load the selected model from the user's config.
	if os.Getenv("NEKO_EVAL_MODEL") != "" {
		m.Run()
		return
	}
	testutil.RunWithTempHome(m)
}

func messagesContain(msgs []types.Message, substr string) bool {
	for _, msg := range msgs {
		if strings.Contains(msg.Content, substr) {
			return true
		}
	}
	return false
}

func TestRestoreSessionUsageClearsPreviousRunMetrics(t *testing.T) {
	a := newTestAgent()
	a.deps.ctxMgr.Add("user", "previous task")
	a.life.Start()
	a.AddCompletionTokens(50)
	a.RecordLLMUsage(types.StreamUsage{PromptTokens: 20, CompletionTokens: 50})
	a.RestoreSessionUsage(17)
	got := a.Metrics()
	if got.Duration != "" || got.CompletionTokens != 17 || got.TurnCompletion != 0 || got.TurnPrompt != 0 || got.TurnTotal != 0 || got.TurnOutput != 0 {
		t.Fatalf("previous run metrics leaked into restored session: %+v", got)
	}
	a.AddCompletionTokens(3)
	a.RecordLLMUsage(types.StreamUsage{PromptTokens: 8, CompletionTokens: 3})
	got = a.Metrics()
	if got.CompletionTokens != 20 || got.TurnCompletion != 3 || got.TurnTotal != 11 {
		t.Fatalf("new usage was not counted from the restored baseline: %+v", got)
	}
}

func TestDrainSteeringRotatesCheckpointMessage(t *testing.T) {
	cp := checkpoint.New(t.TempDir())
	testutil.Check(t, cp.Activate("session", nil, 0))
	if _, err := cp.BeginMessage("session", "Initial request"); err != nil {
		t.Fatal(err)
	}
	ctxManager := contextmgr.New(contextmgr.Config{})
	a := &Agent{
		life: kernel.NewLifecycle(context.Background(), steeringChBuffer),
		deps: agentDeps{ctxMgr: ctxManager, checkpoints: cp},
	}
	a.setSteeringRun("test-run")
	if err := a.TrySteer("Updated direction"); err != nil {
		t.Fatal(err)
	}
	if err := a.drainSteering(); err != nil {
		t.Fatal(err)
	}
	if err := cp.Finish("session"); err != nil {
		t.Fatal(err)
	}
	history, err := cp.History("session")
	if err != nil || len(history) != 2 || history[0].UserMessage != "Updated direction" || history[1].UserMessage != "Initial request" {
		t.Fatalf("steering checkpoint history = %+v err=%v", history, err)
	}
}

func TestSteerRejectsFullQueueWithoutCancelingCurrentContext(t *testing.T) {
	a := &Agent{life: kernel.NewLifecycle(context.Background(), steeringChBuffer)}
	a.setSteeringRun("test-run")
	for n := 0; n < steeringChBuffer; n++ {
		if err := a.TrySteer("queued"); err != nil {
			t.Fatalf("steer %d: %v", n, err)
		}
	}
	current := a.getCtx()
	if err := a.TrySteer("overflow"); err == nil {
		t.Fatal("full steering queue was accepted")
	}
	if err := current.Err(); err != nil {
		t.Fatalf("rejected steering canceled the current context: %v", err)
	}
}

func TestBindInteractionRestoresPreviousCallbacks(t *testing.T) {
	originalCalls := 0
	activeCalls := 0
	a := newTestAgent()
	a.interaction = Interaction{
		Confirm: func(protocol.ConfirmRequest) protocol.ConfirmReply {
			originalCalls++
			return protocol.AllowOnce()
		},
	}

	release := a.BindInteraction(Interaction{
		Confirm: func(protocol.ConfirmRequest) protocol.ConfirmReply {
			activeCalls++
			return protocol.Deny()
		},
	})
	if reply := a.confirm(protocol.ConfirmRequest{}); reply.Allowed {
		t.Fatal("bound interaction did not replace the original callback")
	}
	release()
	if reply := a.confirm(protocol.ConfirmRequest{}); !reply.Allowed {
		t.Fatal("release did not restore the original callback")
	}
	if activeCalls != 1 || originalCalls != 1 {
		t.Fatalf("callback counts = active %d, original %d", activeCalls, originalCalls)
	}
}

func TestBindOutputRestoresPreviousCallbacks(t *testing.T) {
	a := newTestAgent()
	originalCalls := 0
	activeCalls := 0
	a.setOutput(Output{Text: func(string) { originalCalls++ }})

	release := a.BindOutput(Output{Text: func(string) { activeCalls++ }})
	a.stream.emitText("active")
	release()
	a.stream.emitText("original")
	if activeCalls != 1 || originalCalls != 1 {
		t.Fatalf("callback counts = active %d, original %d", activeCalls, originalCalls)
	}
}

func TestInjectHintAppendsTaggedUserContext(t *testing.T) {
	a := newTestAgent()
	before := a.deps.ctxMgr.Len()

	a.injectHint(&policy.Hint{Type: "final_check", Severity: "critical", Content: "run verification"})
	if got := a.deps.ctxMgr.Len(); got != before {
		t.Fatalf("hint changed history length: got %d, want %d", got, before)
	}

	a.applyTurnHints()
	msgs := a.deps.ctxMgr.BuildRequest(contextmgr.ModelRequest{})
	if !messagesContain(msgs, `type="final_check"`) || !messagesContain(msgs, "run verification") {
		t.Fatalf("expected tagged final_check hint in build messages, got %+v", msgs)
	}
	if tail := msgs[len(msgs)-1]; tail.Role != "user" || tail.Source != types.MessageSourceHint {
		t.Fatalf("hint must be an internal user context message: %+v", tail)
	}

	a.deps.ctxMgr.SetHints("")
	a.deps.ctxMgr.BuildRequest(contextmgr.ModelRequest{})
	if got := a.deps.ctxMgr.Len(); got != before+1 {
		t.Fatalf("clearing hint appended context: history length = %d, want %d", got, before+1)
	}
}

func TestSteeringIsBoundToOneLiveRun(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: "done"})
	const late = "follow up in the first conversation"
	seenSummary := false
	ctx := protocol.WithExecutionIdentity(t.Context(), protocol.ExecutionIdentity{RunID: "first"})
	result := a.RunContext(ctx, "start", nil, func(event protocol.StepEvent) {
		if event.Action == protocol.StepActionChat {
			if err := a.TrySteerPrepared("stale", late, nil); err == nil {
				t.Fatal("accepted input intended for a different run")
			}
		}
		if event.Action == protocol.StepActionRunSummary {
			seenSummary = true
			if err := a.TrySteer(late); err == nil {
				t.Fatal("accepted steering after the final drain")
			}
		}
	})
	if result.Error != nil || !seenSummary {
		t.Fatalf("first turn: %+v", result)
	}
	if result := a.RunContext(t.Context(), "new turn", nil, nil); result.Error != nil {
		t.Fatal(result.Error)
	}
	for _, msg := range a.deps.ctxMgr.Snapshot().Transcript {
		if msg.Content == late {
			t.Fatal("stale input leaked to the next turn")
		}
	}
}

func TestRejectedRunDoesNotBindOrAbortOwner(t *testing.T) {
	a := newTestAgent()
	a.runMu.Lock()
	defer a.runMu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if result := a.RunWithOptions(ctx, "", nil, nil, RunOptions{Output: &Output{}, Interaction: &Interaction{}}); result.Error == nil {
		t.Fatal("concurrent callback scope accepted")
	}
	if result := a.Run("", nil, nil); result.Error == nil {
		t.Fatal("concurrent run accepted")
	}
	if err := a.getCtx().Err(); err != nil {
		t.Fatalf("rejected caller aborted owner: %v", err)
	}
}

func TestCanceledCallbackRunNeverStarts(t *testing.T) {
	a := newTestAgent()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := a.deps.ctxMgr.Len()
	result := a.RunWithOptions(ctx, "must not run", nil, nil, RunOptions{Output: &Output{}, Interaction: &Interaction{}})
	if !errors.Is(result.Error, context.Canceled) || !result.Interrupted {
		t.Fatalf("result=%+v", result)
	}
	if a.deps.ctxMgr.Len() != before {
		t.Fatal("canceled run changed conversation")
	}
}

func TestCanceledRunRestoresOutputAndInteraction(t *testing.T) {
	a := newTestAgent()
	var received string
	a.setOutput(Output{Text: func(text string) { received += text }})
	a.interaction = Interaction{Confirm: func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowOnce() }}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result := a.RunWithOptions(ctx, "cancel", nil, nil, RunOptions{Output: &Output{}, Interaction: &Interaction{}})
	if !errors.Is(result.Error, context.Canceled) {
		t.Fatal(result.Error)
	}
	a.stream.emitText("original")
	if received != "original" || !a.confirm(protocol.ConfirmRequest{}).Allowed {
		t.Fatal("canceled run retained callback bindings")
	}
}
