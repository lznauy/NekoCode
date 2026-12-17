package agent

import (
	"context"
	"errors"
	"testing"

	"nekocode/agent/policy"
	"nekocode/internal/testutil"
	"nekocode/provider/types"
)

func TestInterruptedTurnKeepsPreviouslyDrainedSteering(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: "continued"})
	a.setSteeringRun("test-run")
	if err := a.TrySteer("preserve the original"); err != nil {
		t.Fatal(err)
	}
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "second-steer", Point: policy.PreModel, Run: func(ctx context.Context, _ policy.State) (*policy.Result, error) {
		if err := a.TrySteer("use the smaller dataset"); err != nil {
			t.Fatal(err)
		}
		return nil, ctx.Err()
	}}))
	if a.loopRunner.runTurn("initial", nil) {
		t.Fatal("expected retry")
	}
	snap := a.deps.ctxMgr.Snapshot()
	for _, messages := range [][]types.Message{snap.Messages, snap.Transcript} {
		if len(messages) < 2 || messages[len(messages)-2].Content != "preserve the original" || messages[len(messages)-1].Content != "use the smaller dataset" {
			t.Fatalf("lost steering: %+v", messages)
		}
	}
}

type detachedCancellationLLM struct{ fakeLLM }

func (f *detachedCancellationLLM) ChatStream(context.Context, []types.Message, []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	f.calls++
	tokens := make(chan types.StreamToken)
	close(tokens)
	errs := make(chan error, 1)
	errs <- context.Canceled
	close(errs)
	return tokens, errs
}

func TestDetachedProviderCancellationEndsRun(t *testing.T) {
	a := newTestAgent()
	llm := new(detachedCancellationLLM)
	a.deps.llmClient = llm
	result := a.Run("inspect", nil, nil)
	if llm.calls != 1 || result.Interrupted || !errors.Is(result.Error, context.Canceled) || result.StopReason != "execution_error" {
		t.Fatalf("calls=%d result=%+v", llm.calls, result)
	}
}

func TestReasoningWithoutDeliveryEndsIncomplete(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{ReasoningContent: "considering"}, types.StreamToken{Content: "  "}, types.StreamToken{FinishReason: "stop"})
	result := a.Run("inspect", nil, nil)
	if llm.calls != 1 || result.StopReason != "incomplete" || result.FinalOutput != "" || len(a.deps.ctxMgr.Snapshot().Messages) != 0 {
		t.Fatalf("calls=%d result=%+v", llm.calls, result)
	}
}

func TestExplicitPreModelInterruptStopsWithoutProvider(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "unused"})
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "explicit-interrupt", Point: policy.PreModel, Run: func(context.Context, policy.State) (*policy.Result, error) {
		reason := policy.StopInterrupted
		return &policy.Result{Decision: &policy.Decision{Action: policy.Terminate, StopReason: reason}}, nil
	}}))
	r := a.Run("request", nil, nil)
	if llm.calls != 0 || r.StopReason != "cancelled" || !r.Interrupted {
		t.Fatalf("calls=%d result=%+v", llm.calls, r)
	}
}

func TestAbortFlagBeforeContextCancellationEndsInterrupted(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "unused"})
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "abort-window", Point: policy.PreModel, Run: func(context.Context, policy.State) (*policy.Result, error) {
		// Hold Abort between publishing Finished and cancelling the context.
		a.life.Finished().Store(true)
		return nil, nil
	}}))
	result := a.Run("inspect", nil, nil)
	if llm.calls != 1 || !result.Interrupted || result.Error != nil || result.StopReason != "cancelled" {
		t.Fatalf("calls=%d result=%+v", llm.calls, result)
	}
}

func TestCancellationDuringPartialSynthesis(t *testing.T) {
	for _, tc := range []struct {
		name   string
		abort  bool
		reason string
	}{{"provider", false, "execution_error"}, {"abort", true, "cancelled"}} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAgent()
			a.deps.llmClient = new(detachedCancellationLLM)
			// Normal loop completion also sets Finished before requesting a summary.
			a.life.Finished().Store(true)
			a.run.partialCloseout = true
			if tc.abort {
				testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "abort-summary", Point: policy.PreModel, Run: func(context.Context, policy.State) (*policy.Result, error) {
					a.Abort()
					return nil, nil
				}}))
			}
			result := a.loopRunner.finishRun(nil)
			a.loopRunner.publishSummary(result, nil)
			var wantErr error
			if !tc.abort {
				wantErr = context.Canceled
			}
			if result.StopReason != tc.reason || result.Interrupted != tc.abort || !errors.Is(result.Error, wantErr) {
				t.Fatalf("unexpected synthesis result: %+v", result)
			}
		})
	}
}

func TestInterruptedFinalHookDiscardsCandidateBeforeRunEnd(t *testing.T) {
	a, model := newTestAgentWithLLM(types.StreamToken{Content: "candidate"})
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "interrupt", Point: policy.Stop, Run: func(context.Context, policy.State) (*policy.Result, error) {
		return &policy.Result{Decision: &policy.Decision{Action: policy.Terminate, StopReason: policy.StopInterrupted}}, nil
	}}))
	var intent policy.FinalIntent
	var answer string
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "observe-end", Point: policy.RunEnd, Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
		response := s.Facts().Response
		intent, answer = response.Intent, response.Text
		return nil, nil
	}}))
	result := a.Run("request", nil, nil)
	if !result.Interrupted || model.calls != 1 || a.run.finalText != "" || a.run.lastText != "" || intent != policy.FinalIntentError || answer != "" || a.deps.ctxMgr.Len() != 0 {
		t.Fatalf("interrupted=%v calls=%d persisted=%v messages=%d intent=%q answer=%q", result.Interrupted, model.calls, (a.run.finalText != ""), a.deps.ctxMgr.Len(), intent, answer)
	}
}

func TestUserSubmitInterruptionStopsBeforeModel(t *testing.T) {
	a, model := newTestAgentWithLLM(types.StreamToken{Content: "unused"})
	testutil.Check(t, a.deps.gov.Register(policy.Hook{Name: "interrupt", Point: policy.UserSubmit, Run: func(context.Context, policy.State) (*policy.Result, error) {
		return &policy.Result{Decision: &policy.Decision{Action: policy.Terminate, StopReason: policy.StopInterrupted}}, nil
	}}))
	result := a.Run("request", nil, nil)
	if !result.Interrupted || result.StopReason != "cancelled" || result.Error != nil || model.calls != 0 {
		t.Fatalf("result=%+v calls=%d", result, model.calls)
	}
}
