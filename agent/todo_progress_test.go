package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
	"nekocode/tools/todo"
)

type todoReminderTool struct{ evidenceCountingTool }

func (*todoReminderTool) Execute(context.Context, map[string]any) (core.ToolOutput, error) {
	return core.ToolOutput{Text: "executed"}, nil
}

func TestTodoReminderFollowsExecutedBatchesAndIsTransient(t *testing.T) {
	a := newTestAgent()
	a.life.SetRunContext(superAgentContext(t.Context()))
	a.deps.toolRegistry.Register(&todoReminderTool{})
	a.deps.toolRegistry.Register(&todo.UpdateTool{})
	model := &executionLLM{}
	a.deps.llmClient = model
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "inspect", Status: "in_progress"}})
	for batch := 1; batch <= 12; batch++ {
		// Several invocations in one model response still count as one round.
		calls := []core.ToolCallItem{{ID: fmt.Sprint(batch), Name: "inspect"}, {ID: fmt.Sprintf("%d-b", batch), Name: "inspect"}}
		if a.toolRunner.executeAndFeedback(calls, "", nil) {
			t.Fatal("reminder must not terminate the run")
		}
		if _, err := a.modelRunner.callLLMForTool(a.getCtx(), ""); err != nil {
			t.Fatal(err)
		}
		messages := model.messages[len(model.messages)-1]
		if got, want := messagesContain(messages, "[todo_progress]"), batch%6 == 0; got != want {
			t.Fatalf("batch %d: reminder=%t, want %t", batch, got, want)
		}
		snapshot := a.deps.ctxMgr.Snapshot()
		if messagesContain(snapshot.Messages, "[todo_progress]") || messagesContain(snapshot.Transcript, "[todo_progress]") {
			t.Fatal("request reminder entered history")
		}
	}
	if a.run.todoBatches != 0 {
		t.Fatal("reminder survived its request")
	}
	if a.deps.ctxMgr.Status().TasksDone {
		t.Fatal("reminder completed work automatically")
	}
}

func TestTodoReminderResetAndUnexecutedCalls(t *testing.T) {
	activity := core.ToolCallResult{Name: "inspect", Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{{ID: "executed"}}}}
	for _, tc := range []struct {
		name   string
		items  []protocol.TodoItem
		result core.ToolCallResult
		want   int
	}{
		{name: "no tasks", result: activity},
		{name: "done", items: []protocol.TodoItem{{Status: "completed"}}, result: activity},
		{name: "updated", items: []protocol.TodoItem{{Status: "pending"}}, result: core.ToolCallResult{Name: "todo_update"}},
		{name: "blocked", items: []protocol.TodoItem{{Status: "pending"}}, result: core.ToolCallResult{Name: "inspect", Error: "blocked"}, want: 4},
		{name: "failed update", items: []protocol.TodoItem{{Status: "pending"}}, result: core.ToolCallResult{Name: "todo_update", Error: "invalid", Evidence: activity.Evidence}, want: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAgent()
			a.run.todoBatches = 4
			a.deps.ctxMgr.SetTodos(tc.items)
			a.observeTodoProgress([]core.ToolCallResult{tc.result})
			if a.run.todoBatches != tc.want || len(a.run.pendingHints) != 0 {
				t.Fatalf("counter=%d hints=%v", a.run.todoBatches, a.run.pendingHints)
			}
			a.Reset()
			if a.run.todoBatches != 0 {
				t.Fatal("counter leaked into next run")
			}
		})
	}
}

func TestTodoReminderRequiresAvailableUpdateAndNoSyncError(t *testing.T) {
	a := newTestAgent()
	a.life.SetRunContext(superAgentContext(t.Context()))
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "inspect", Status: "in_progress"}})
	model := &executionLLM{}
	a.deps.llmClient = model
	a.run.todoBatches = todoReminderBatches
	checkSuppressed := func() {
		t.Helper()
		if _, err := a.modelRunner.callLLMForTool(a.getCtx(), ""); err != nil {
			t.Fatal(err)
		}
		if messagesContain(model.messages[len(model.messages)-1], "[todo_progress]") {
			t.Fatal("unexpected progress reminder")
		}
	}
	checkSuppressed()
	a.deps.toolRegistry.Register(&todo.UpdateTool{})
	a.run.todoUpdateError = "invalid step"
	checkSuppressed()
	if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint == nil || hint.Type != "todo_sync" {
		t.Fatalf("missing sync correction: %+v", hint)
	}
	if a.run.todoBatches != todoReminderBatches {
		t.Fatal("suppressed reminder consumed the counter")
	}
}

func TestTodoReminderNotConsumedByFailedModelRequest(t *testing.T) {
	a := newTestAgent()
	a.life.SetRunContext(superAgentContext(t.Context()))
	a.deps.toolRegistry.Register(&todo.UpdateTool{})
	a.run.todoBatches = 6
	a.deps.llmClient = &failingLLM{}
	if _, err := a.modelRunner.callLLMForTool(a.getCtx(), ""); err == nil {
		t.Fatal("expected model failure")
	}
	if a.run.todoBatches != 6 {
		t.Fatal("failed request consumed reminder")
	}
}

func TestTodoReminderDoesNotAskForToolsDuringSynthesis(t *testing.T) {
	a := newTestAgent()
	model := &executionLLM{}
	a.deps.llmClient = model
	a.run.todoBatches = 6
	a.modelRunner.synthesize()
	if len(model.messages) != 1 {
		t.Fatal("missing synthesis request")
	}
	if messagesContain(model.messages[0], "[todo_progress]") {
		t.Fatal("tool-free synthesis asks for todo_update")
	}
}

func TestTodoUpdateNotifiesHostAndResetsReminder(t *testing.T) {
	for _, status := range []string{"in_progress", "completed"} {
		t.Run(status, func(t *testing.T) {
			a := newTestAgent()
			var notified bool
			restore := a.BindInteraction(Interaction{Todos: func(items []protocol.TodoItem) {
				notified = len(items) == 1 && items[0].Status == status
				a.deps.ctxMgr.SetTodos(items)
			}})
			defer restore()
			tool := &todo.UpdateTool{}
			_, update := a.ToolInteraction()
			tool.SetApplyFn(update)
			a.deps.toolRegistry.Register(tool)
			a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{ID: "step", Content: "work", Status: "pending"}})
			a.run.todoBatches = 5
			a.toolRunner.executeAndFeedback([]core.ToolCallItem{{ID: "update", Name: "todo_update", Args: map[string]any{
				"updates": []any{map[string]any{"step": 1, "status": status, "result": "fixture completed"}},
			}}}, "", func(event protocol.StepEvent) {
				if event.Action == protocol.StepActionExecuteTool && (!notified || event.IsError) {
					t.Fatal("todo update was not delivered before tool completion")
				}
			})
			if !notified || a.run.todoBatches != 0 {
				t.Fatalf("notified=%t counter=%d", notified, a.run.todoBatches)
			}
			if a.deps.ctxMgr.Status().TasksDone != (status == "completed") {
				t.Fatal("context did not receive updated todo state")
			}
		})
	}
}

func TestMixedTodoBatchRetainsFailureAndCorrectionLimit(t *testing.T) {
	for _, failedFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("failed_first=%t", failedFirst), func(t *testing.T) {
			a := newTestAgent()
			tool := &todo.UpdateTool{}
			tool.SetApplyFn(a.updateTodos)
			a.deps.toolRegistry.Register(tool)
			a.deps.ctxMgr.SetTodos([]protocol.TodoItem{
				{ID: "one", Content: "one", Status: "pending"},
				{ID: "two", Content: "two", Status: "pending"},
			})
			call := func(batch, step int) core.ToolCallItem {
				return core.ToolCallItem{ID: fmt.Sprintf("%d-%d", batch, step), Name: "todo_update", Args: map[string]any{
					"updates": []any{map[string]any{"step": step, "status": "completed", "result": "verified"}},
				}}
			}
			for i := 0; i <= maxChecklistCorrections; i++ {
				calls := []core.ToolCallItem{call(i, 1), call(i, 99)}
				if failedFirst {
					calls[0], calls[1] = calls[1], calls[0]
				}
				a.toolRunner.executeAndFeedback(calls, "", nil)
				if got := a.todoSummary(); !got.SyncFailed || got.Open != 1 || !a.run.todoTouched {
					t.Fatalf("batch %d lost failure or committed progress: %+v", i, got)
				}
				if !strings.Contains(a.run.todoUpdateError, "99") {
					t.Fatalf("lost rejected step: %s", a.run.todoUpdateError)
				}
				_, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false)
				if (hint != nil) != (i < maxChecklistCorrections) || hint != nil && hint.Type != "todo_sync" {
					t.Fatalf("batch %d unexpected correction: %+v", i, hint)
				}
			}
			a.observeTodoProgress([]core.ToolCallResult{{Name: "read"}})
			if !a.todoSummary().SyncFailed || a.run.todoUpdateChecks != maxChecklistCorrections {
				t.Fatal("unrelated tool cleared the failure or reset its correction budget")
			}
			a.toolRunner.executeAndFeedback([]core.ToolCallItem{call(maxChecklistCorrections+1, 2)}, "", nil)
			if got := a.todoSummary(); got.SyncFailed || got.Open != 0 || a.run.todoUpdateChecks != 0 {
				t.Fatalf("clean retry did not reconcile: %+v", got)
			}
		})
	}
}

func TestTodoReviewCrossPlanDispatch(t *testing.T) {
	a := newTestAgent()
	a.life.SetRunContext(superAgentContext(t.Context()))
	a.deps.ctxMgr.SelectTodoGroup("A")
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "A work", Status: "pending"}})
	a.BackgroundAccepted(protocol.BackgroundReceipt{ID: "worker", GroupID: "A"}, false)
	a.deps.ctxMgr.SelectTodoGroup("B")
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "B work", Status: "pending"}})
	a.run.todoTouched = true
	finished := a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "B is complete"}, nil)
	if finished && a.run.finalText == "B is complete" {
		t.Fatal("BUG: dispatch for A permits unfinished B to close")
	}
}
func TestTodoReviewStopCompletedSkipsTodo(t *testing.T) {
	a := newTestAgent()
	a.life.SetRunContext(superAgentContext(t.Context()))
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "not delivered", Status: "pending"}})
	a.run.todoTouched = true
	_, finished := a.turnRunner.applyStopOutcome(policy.Outcome{Decision: policy.Decision{Action: policy.Terminate, StopReason: policy.StopCompleted}}, &reasoningResult{Action: actionChat, ActionInput: "All done"}, true, nil)
	if finished && a.run.finalText == "All done" {
		t.Fatal("BUG: StopCompleted commits full completion with actionable todo")
	}
}
func TestTodoReviewHintCapHidesBlocked(t *testing.T) {
	a := newTestAgent()
	a.life.SetRunContext(superAgentContext(t.Context()))
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "verify", Status: "blocked", Reason: "CI offline"}})
	a.run.todoTouched = true
	a.run.consecutiveHints = maxConsecutiveHints - 1
	done := a.turnRunner.applyStopHints(&reasoningResult{Action: actionChat, ActionInput: "All done"}, []policy.Hint{{Type: "advice", Content: "check"}}, true, nil)
	if done && a.run.finalText == "All done" {
		t.Fatal("BUG: hint-cap closeout omits blocked reason")
	}
}

func TestFinishedWorkerDoesNotPermitUnfinishedChecklistToClose(t *testing.T) {
	a := newTestAgent()
	a.life.SetRunContext(superAgentContext(t.Context()))
	a.deps.ctxMgr.SelectTodoGroup("A")
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "verification", Status: "pending"}})
	a.run.todoTouched = true
	a.BackgroundAccepted(protocol.BackgroundReceipt{ID: "worker", GroupID: "A"}, false)
	host := &todoActivityHost{pending: 0}
	a.life.SetRunContext(protocol.WithBackgroundSubmitter(superAgentContext(t.Context()), host))
	if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint == nil {
		t.Fatal("stale dispatch flag bypassed live idle status")
	}
}

func TestGoalHandoffWithOpenTodosReachesGoalReview(t *testing.T) {
	for _, marker := range []string{"GOAL NEXT", "GOAL REVIEW", "GOAL DONE"} {
		t.Run(marker, func(t *testing.T) {
			a := newTestAgent()
			a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "Next stage", Status: "pending"}})
			a.run.todoTouched = true
			reviewed := false
			a.loopRunner.options.ReviewGoal = func(GoalDecision) string { reviewed = true; return "" }
			a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "Phase result\n" + marker}, nil)
			if reviewed != (marker != "GOAL DONE") {
				t.Fatalf("goal reviewed=%v", reviewed)
			}
		})
	}
}

func TestSwitchingPlansPreservesCorrectionBudget(t *testing.T) {
	a := newTestAgent()
	a.life.SetRunContext(superAgentContext(t.Context()))
	a.run.todoTouched = true
	for i, id := range []string{"A", "B", "A", "B", "A"} {
		a.deps.ctxMgr.SelectTodoGroup(id)
		a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: id, Status: "pending"}})
		if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); (hint != nil) != (i < 4) {
			t.Fatalf("plan %s at turn %d continued=%v", id, i, hint != nil)
		}
	}
}

func TestDeliveryOnlyStillAuditsGoalWithUnfinishedPlan(t *testing.T) {
	a := newTestAgent()
	reviewed := 0
	a.loopRunner.options.ReviewGoal = func(GoalDecision) string { reviewed++; return "verify" }
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "check", Status: "pending"}})
	a.run.todoTouched = true
	a.run.deliveryOnly = true
	if a.turnRunner.reviewAnswer(&reasoningResult{Action: actionChat, ActionInput: "report"}) || reviewed != 1 || !a.run.partialCloseout || a.run.step != 0 {
		t.Fatalf("reviews=%d partial=%v steps=%d", reviewed, a.run.partialCloseout, a.run.step)
	}
}

func TestGoalRetryRequiresAnAvailableWorkStep(t *testing.T) {
	for _, tc := range []struct {
		name, marker           string
		deliveryOnly, lastStep bool
		reviews, retries       int
	}{
		{"handoff", GoalNext, false, false, 1, 1},
		{"delivery", GoalNext, true, false, 1, 0},
		{"last step", GoalNext, false, true, 1, 0},
		{"checklist first", GoalDone, false, false, 0, 0},
		{"audit only", GoalDone, true, false, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAgent()
			a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "verify", Status: "pending"}})
			a.run.todoTouched = true
			a.run.deliveryOnly = tc.deliveryOnly
			if tc.lastStep {
				a.run.step = a.maxSteps - 1
			}
			reviews, retries := 0, 0
			a.loopRunner.options = RunOptions{
				ReviewGoal:  func(GoalDecision) string { reviews++; return "verify" },
				OnGoalRetry: func() { retries++ },
			}
			a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "report\n" + tc.marker}, nil)
			if reviews != tc.reviews || retries != tc.retries || tc.deliveryOnly && !a.run.partialCloseout {
				t.Fatalf("reviews=%d retries=%d partial=%v", reviews, retries, a.run.partialCloseout)
			}
		})
	}
}

func TestForcedCloseoutReportsUnfinishedChecklist(t *testing.T) {
	const answer = `{"verified":false}`
	for _, path := range []string{"reserved", "stop", "hint cap", "synthesis", "step limit", "sync exhausted", "waiting"} {
		t.Run(path, func(t *testing.T) {
			a := coordinatorWithTodos(t, 0)
			candidate := &reasoningResult{Action: actionChat, ActionInput: answer}
			want := "incomplete"
			switch path {
			case "reserved":
				a.run.deliveryOnly = true
				a.turnRunner.handleText(candidate, nil)
			case "stop", "waiting":
				if path == "waiting" {
					a.life.SetRunContext(coordinatorContext(t.Context(), 1))
					want = "completed"
				}
				out := policy.Outcome{Decision: policy.Decision{Action: policy.Terminate, StopReason: policy.StopCompleted}}
				a.turnRunner.applyStopOutcome(out, candidate, true, nil)
			case "hint cap":
				a.run.consecutiveHints = maxConsecutiveHints - 1
				a.turnRunner.applyStopHints(candidate, []policy.Hint{{Content: "clarify"}}, true, nil)
			case "synthesis", "step limit":
				if path == "step limit" {
					a.loopRunner.stepLimitHit = true
					want = "step_limit"
				}
				model := &fakeLLM{tokens: []types.StreamToken{{Content: answer}}}
				a.deps.llmClient = model
				if got := a.modelRunner.synthesize(); got != answer || model.calls != 1 {
					t.Fatalf("synthesis returned %q in %d calls", got, model.calls)
				}
			case "sync exhausted":
				a.run.todoUpdateError = "write failed"
				a.run.todoUpdateChecks = maxChecklistCorrections
				a.turnRunner.handleText(candidate, nil)
			}
			result := &RunResult{}
			a.loopRunner.publishSummary(result, nil)
			if result.StopReason != want || a.run.finalText != answer || len(a.run.pendingHints) != 0 || a.run.plan("demand").checks != 0 {
				t.Fatalf("reason=%q want=%q answer=%q hints=%v checks=%d", result.StopReason, want, a.run.finalText, a.run.pendingHints, a.run.plan("demand").checks)
			}
		})
	}
}

func TestGoalCorrectionDiscardsPartialDraftStatus(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	a.run.todoUpdateError = "save failed"
	a.run.todoUpdateChecks = maxChecklistCorrections
	a.loopRunner.options = RunOptions{ReviewGoal: func(GoalDecision) string { return "verify" }}
	if a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "draft"}, nil) {
		t.Fatal("expected goal correction")
	}
	a.run.todoUpdateError = ""
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "verified", Status: "completed"}})
	a.loopRunner.options.ReviewGoal = func(GoalDecision) string { return "" }
	if !a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "verified"}, nil) || a.run.partialCloseout {
		t.Fatal("discarded draft made the corrected answer incomplete")
	}
}

func TestGoalCloseReportsThePlanItReviewed(t *testing.T) {
	a := newTestAgent()
	a.run.todoTouched = true
	a.deps.ctxMgr.SelectTodoGroup("first")
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "reviewed", Status: "blocked", Reason: "needs input"}})
	a.loopRunner.options.ReviewGoal = func(GoalDecision) string {
		a.deps.ctxMgr.SelectTodoGroup("second")
		a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "unrelated", Status: "cancelled"}})
		return ""
	}
	a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "report"}, nil)
	if got := a.run.finalText; !strings.Contains(got, "reviewed") || strings.Contains(got, "unrelated") {
		t.Fatalf("mixed plans in final answer: %q", got)
	}
}

func TestForcedGoalCloseOnlyUsesFinalMarker(t *testing.T) {
	const report = "findings\nGOAL PROPOSE: first\nGOAL PROPOSE: second\n"
	for _, marker := range []string{GoalNext, GoalReview, GoalDone, "no marker"} {
		answer := report + marker + " \r\n\n"
		a := newTestAgent()
		a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "remaining work", Status: "pending"}})
		a.run.todoTouched = true
		a.loopRunner.options.ReviewGoal = func(GoalDecision) string { t.Fatal("forced close invoked review"); return "" }
		a.turnRunner.closeAnswer(answer)
		decision := ParseGoalDecision(answer)
		if a.run.partialCloseout == decision.Handoff() || (decision.Proposal == "first\nsecond") != (marker == GoalReview) {
			t.Errorf("%q: partial=%v decision=%+v", marker, a.run.partialCloseout, decision)
		}
	}
}
