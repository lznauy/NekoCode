package agent

import (
	"errors"
	"testing"

	modelbudget "nekocode/agent/budget"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func TestSharedBudgetExhaustion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		summary bool
	}{
		{"before inference", false},
		{"during final summary", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, llm := newTestAgentWithLLM()
			budget, err := modelbudget.New(1)
			if err != nil {
				t.Fatal(err)
			}
			ctx := modelbudget.WithRole(modelbudget.WithBudget(t.Context(), budget), modelbudget.Coordinator, "")
			if err := modelbudget.Admit(ctx); err != nil {
				t.Fatal(err)
			}

			var result *RunResult
			if tc.summary {
				a.life.SetRunContext(ctx)
				a.loopRunner.stepLimitHit = true
				result = a.loopRunner.finishRun(nil)
				a.loopRunner.publishSummary(result, nil)
			} else {
				result = a.RunContext(ctx, "review evidence", nil, nil)
			}
			if !errors.Is(result.Error, modelbudget.ErrExhausted) || result.StopReason != "call_budget" || llm.calls != 0 || result.FinalOutput != "" {
				t.Fatalf("budget error became normal answer: %+v calls=%d", result, llm.calls)
			}
		})
	}
}

func TestRunTokenLimitAndReset(t *testing.T) {
	a, client := newTestAgentWithLLM(types.StreamToken{ToolCallDelta: &types.ToolCallDelta{ID: "one", Name: "unknown", Arguments: "{}"}, Usage: &types.StreamUsage{PromptTokens: 100001, CompletionTokens: 3}})
	n := 100000
	a.maxTokens = &n
	for i := 1; i <= 2; i++ {
		var summary protocol.RunSummary
		r := a.RunContext(t.Context(), "inspect", nil, func(e protocol.StepEvent) {
			if e.Summary != nil {
				summary = *e.Summary
			}
		})
		if !errors.Is(r.Error, modelbudget.ErrTokenLimit) || r.StopReason != "token_limit" || summary.TokenBudget.Used != 100004 || summary.TokenBudget.Overage != 4 || client.calls != i {
			t.Fatalf("run=%+v summary=%+v calls=%d", r, summary, client.calls)
		}
		if !messagesContain(client.messages, "[Token budget]") || messagesContain(a.deps.ctxMgr.Snapshot().Messages, "[Token budget]") {
			t.Fatal("budget reminder missing or persisted")
		}
	}
}

func TestRunTokenLimitBeforeFirstCall(t *testing.T) {
	a, client := newTestAgentWithLLM(types.StreamToken{Content: "unexpected"})
	n := 1
	a.maxTokens = &n
	r := a.RunContext(t.Context(), "inspect", nil, func(protocol.StepEvent) {})
	if !errors.Is(r.Error, modelbudget.ErrTokenLimit) || r.StopReason != "token_limit" || client.calls != 0 {
		t.Fatalf("run=%+v calls=%d", r, client.calls)
	}
}

func TestTokenLimitDoesNotMaskEvidenceFailure(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{})
	result := &RunResult{Error: errors.Join(modelbudget.ErrTokenLimit, protocol.MarkEvidenceIncomplete(errors.New("save failed")))}
	newLoopRunner(a).publishSummary(result, nil)
	if result.StopReason != "execution_error" {
		t.Fatalf("combined failure reported as %q", result.StopReason)
	}
}
