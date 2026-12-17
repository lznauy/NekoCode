package agent

import (
	"context"
	"testing"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/mode"
	"nekocode/provider/types"
	tasktool "nekocode/tools/task"
)

func TestCoordinatorRepairsInitialMalformedBatchOnce(t *testing.T) {
	bad := []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: "invalid", Name: "task_submit", Arguments: "null"}}}
	for _, tc := range []struct {
		name string
		next []types.StreamToken
		ok   bool
	}{
		{"corrected", []types.StreamToken{{Content: "corrected answer"}}, true},
		{"repeated", bad, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAgent()
			client := &evidenceSequenceLLM{scripts: [][]types.StreamToken{bad, tc.next}}
			a.deps.llmClient = client
			result := a.RunContext(coordinatorContext(t.Context(), 0), "review", nil, nil)
			if client.calls != 2 || (result.Error == nil) != tc.ok || (tc.ok && result.FinalOutput != "corrected answer") {
				t.Fatalf("calls=%d result=%+v", client.calls, result)
			}
			for _, m := range a.deps.ctxMgr.Snapshot().Transcript {
				if len(m.ToolCalls) > 0 || m.Role == "tool" {
					t.Fatalf("malformed call persisted: %+v", m)
				}
			}
		})
	}
}

func TestCoordinatorArgumentRepairPreservesDeliveryReserve(t *testing.T) {
	a, client := newTestAgentWithLLM(types.StreamToken{ToolCallDelta: &types.ToolCallDelta{ID: "bad", Name: "task_submit", Arguments: "null"}})
	budget, _ := modelbudget.New(2)
	ctx := modelbudget.WithRole(modelbudget.WithBudget(coordinatorContext(t.Context(), 0), budget), modelbudget.Coordinator, "")
	result := a.RunContext(ctx, "review", nil, nil)
	if client.calls != 1 || result.StopReason != "incomplete" || budget.Snapshot().CoordinatorRemaining != 1 {
		t.Fatalf("calls=%d result=%+v budget=%+v", client.calls, result, budget.Snapshot())
	}
}

func TestCoordinatorOffersSubmitOnlyWithWorkerCapacity(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "ok"})
	a.deps.toolRegistry.Register(tasktool.NewSubmitTool())
	a.deps.toolRegistry.Register(tasktool.NewTaskListTool())
	a.run.latestUserText = "inspect this change"
	b, _ := modelbudget.New(3) // Two ordinary calls and one coordinator reserve.
	ctx := modelbudget.WithRole(modelbudget.WithBudget(superAgentContext(t.Context()), b), modelbudget.Coordinator, "")
	// Independent first requests share a budget. A fresh budget restores the tool.
	for _, tc := range []struct {
		ctx    context.Context
		submit bool
	}{{ctx, true}, {ctx, false}, {ctx, false}, {superAgentContext(t.Context()), true}} {
		if _, err := a.modelRunner.callLLMForTool(tc.ctx, ""); err != nil {
			t.Fatal(err)
		}
		submit := offersTool(llm.tools, "task_submit")
		list := offersTool(llm.tools, "task_list")
		example := messagesContain(llm.messages, `"tool_scope":"inspect"`)
		if submit != tc.submit || example || !list {
			t.Fatalf("call %d: submit=%v example=%v list=%v", llm.calls, submit, example, list)
		}
	}
}

func TestCoordinatorInspectionForwarding(t *testing.T) {
	const inspection = `{"tool_scope":"inspect"}`
	for _, tc := range []struct {
		name     string
		step     int
		ctx      context.Context
		want     bool
		recovery RecoveryMode
		hidden   bool
	}{
		{"new request", 0, superAgentContext(t.Context()), true, "", false},
		{"role hides submit", 0, superAgentContext(t.Context()), false, "", true},
		{"resume work", 0, superAgentContext(t.Context()), false, ResumeWork, false},
		{"later step", 1, superAgentContext(t.Context()), false, "", false},
		{"task notice", 0, coordinatorContext(t.Context(), 0), false, "", false},
		{"standard", 0, t.Context(), false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, llm := newTestAgentWithLLM(types.StreamToken{ToolCallDelta: &types.ToolCallDelta{ID: "job", Name: "task_submit", Arguments: inspection}})
			a.deps.toolRegistry.Register(tasktool.NewSubmitTool())
			if tc.hidden {
				a.Executor().RestrictToRole([]string{"read"})
			}
			a.run.step = tc.step
			a.run.latestUserText = "inspect this change"
			if tc.recovery == ResumeWork {
				a.run.recovery = deliveryRecovery{mode: ResumeWork}
				a.run.latestUserText = "继续推进"
			}
			result, err := a.modelRunner.callLLMForTool(tc.ctx, "")
			if err != nil || len(result.ToolCalls) != 1 {
				t.Fatalf("result=%v err=%v", result, err)
			}
			if messagesContain(llm.messages, inspection) {
				t.Fatal("tool example leaked into the user messages")
			}
			prompt, sent := result.ToolCalls[0].Args["prompt"]
			if sent != tc.want || sent && prompt != a.run.latestUserText {
				t.Fatalf("prompt=%v", prompt)
			}
		})
	}
}

func TestHiddenSubmitLeavesExplicitRequestUntouched(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{ToolCallDelta: &types.ToolCallDelta{
		ID: "job", Name: "task_submit", Arguments: `{"prompt":"$request"}`,
	}})
	a.deps.toolRegistry.Register(tasktool.NewSubmitTool())
	a.Executor().RestrictToRole([]string{"read"})
	a.run.latestUserText = "inspect this change"
	result, err := a.modelRunner.callLLMForTool(superAgentContext(t.Context()), "")
	if err != nil || len(result.ToolCalls) != 1 || result.ToolCalls[0].Args["prompt"] != "$request" {
		t.Fatalf("unexpected forwarding for hidden tool: %+v, err=%v", result, err)
	}
}

func TestDirectModesDoNotSpendRepairCall(t *testing.T) {
	for _, id := range []mode.ID{mode.Standard, mode.Plan} {
		d, err := mode.Resolve(id)
		if err != nil {
			t.Fatal(err)
		}
		a, client := newTestAgentWithLLM(types.StreamToken{ToolCallDelta: &types.ToolCallDelta{ID: "bad", Name: "read", Arguments: "null"}})
		result := a.RunContext(mode.WithSnapshot(t.Context(), d.Snapshot), "inspect", nil, nil)
		if client.calls != 1 || result.Error == nil {
			t.Errorf("mode %s calls=%d err=%v", id, client.calls, result.Error)
		}
	}
}
