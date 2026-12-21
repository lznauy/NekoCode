package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"nekocode/agent/mode"
	"nekocode/protocol"
	"nekocode/provider/types"
	tools "nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/todo"
)

func superAgentContext(ctx context.Context) context.Context {
	definition, _ := mode.Resolve(mode.SuperAgent)
	return mode.WithSnapshot(ctx, definition.Snapshot)
}
func coordinatorContext(ctx context.Context, pendingWorkers int) context.Context {
	definition, _ := mode.Resolve(mode.SuperAgent)
	return protocol.WithCoordination(mode.WithSnapshot(ctx, definition.Snapshot), protocol.Coordination{
		GroupID: "demand", Notification: true, PendingTasks: pendingWorkers,
	})
}

func coordinatorWithTodos(t *testing.T, pendingWorkers int) *Agent {
	t.Helper()
	a := newTestAgent()
	a.life.SetRunContext(coordinatorContext(t.Context(), pendingWorkers))
	t.Cleanup(func() { a.life.ClearRunContext() })
	a.deps.ctxMgr.SelectTodoGroup("demand")
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{
		{ID: "inspect", Content: "inspect", Status: "completed"},
		{ID: "fix", Content: "fix", Status: "pending"},
		{ID: "verify", Content: "verify", Status: "pending"},
	})
	return a
}

func TestCoordinatorCannotFinishAfterOnlyFirstPlanStep(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	finished := a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "Inspection complete, here is the summary."}, nil)
	if finished || a.run.finalText != "" || len(a.run.pendingHints) != 1 || !strings.Contains(a.run.pendingHints[0].Content, "verify") {
		t.Fatalf("unfinished plan accepted: finished=%t final=%q hints=%+v", finished, a.run.finalText, a.run.pendingHints)
	}
	for _, msg := range a.deps.ctxMgr.Snapshot().Messages {
		if msg.Content == "Inspection complete, here is the summary." {
			t.Fatal("premature answer was committed")
		}
	}
}
func TestCoordinatorMayYieldForWorkersOrFinishCompletedPlan(t *testing.T) {
	for _, tc := range []string{"running", "pending review", "dispatched", "complete", "standard", "unrelated"} {
		t.Run(tc, func(t *testing.T) {
			a := coordinatorWithTodos(t, 0)
			switch tc {
			case "running":
				a = coordinatorWithTodos(t, 1)
			case "pending review":
				a.life.SetRunContext(protocol.WithCoordination(superAgentContext(t.Context()), protocol.Coordination{
					GroupID: "demand", Notification: true, PendingReviews: 1,
				}))
			case "dispatched":
				a.BackgroundAccepted(protocol.BackgroundReceipt{ID: "worker", GroupID: a.deps.ctxMgr.ActiveTodoPlanID()}, false)
			case "complete":
				a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "done", Status: "completed"}})
			case "standard":
				a.life.SetRunContext(context.Background())
			case "unrelated":
				definition, _ := mode.Resolve(mode.SuperAgent)
				a.life.SetRunContext(mode.WithSnapshot(context.Background(), definition.Snapshot))
			}
			if !a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "Progress or answer."}, nil) || a.run.err != nil {
				t.Fatal("legitimate yield/answer blocked")
			}
		})
	}
}
func TestCoordinatorUnfinishedPlanCorrectionIsBounded(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	for i := 0; i < 2; i++ {
		if a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "done"}, nil) {
			t.Fatal("correction stopped early")
		}
	}
	if !a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "Partial review report."}, nil) || a.run.err != nil || !a.run.partialCloseout {
		t.Fatal("stuck coordinator did not produce a partial closeout")
	}
	if !strings.Contains(a.run.finalText, "Partial review report.") || !strings.Contains(a.run.finalText, "verify") || !strings.Contains(a.run.finalText, "未完成") {
		t.Fatalf("partial report or unfinished items missing: %q", a.run.finalText)
	}
}
func TestCoordinatorPlanProgressAllowsFurtherCorrection(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	progress := a.run.plan(a.deps.ctxMgr.ActiveTodoPlanID())
	progress.checks = 3
	if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint == nil || a.run.err != nil || progress.checks != 1 {
		t.Fatal("real plan progress did not reset correction budget")
	}
}

func TestCoordinatorLoopContinuesAfterPrematureSummary(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	model := &evidenceSequenceLLM{scripts: [][]types.StreamToken{
		{{Content: "Only inspection is done."}},
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "update", Name: "todo_update", Arguments: `{"updates":[{"step":2,"status":"completed","result":"fix verified"},{"step":3,"status":"completed","result":"tests passed"}]}`}}},
		{{Content: "All planned work and validation are complete."}},
	}}
	a.deps.llmClient = model
	todoTool := &todo.UpdateTool{}
	todoTool.SetApplyFn(a.updateTodos)
	a.deps.toolRegistry.Register(todoTool)
	result := a.RunContext(coordinatorContext(t.Context(), 0), "Review the completed worker evidence and continue the plan.", nil, nil)
	if result.Error != nil || model.calls != 3 || result.FinalOutput != "All planned work and validation are complete." || !a.deps.ctxMgr.Status().TasksDone {
		t.Fatalf("coordinator stopped before reconciling plan: calls=%d result=%+v", model.calls, result)
	}
}

func TestCoordinatorNotificationSelectsOwnPlanAtRealRunEntry(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	a.deps.ctxMgr.SelectTodoGroup("other-demand")
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "unrelated", Status: "completed"}})
	model := &evidenceSequenceLLM{scripts: [][]types.StreamToken{
		{{Content: "Only inspection is done."}},
		{{Content: "Still only inspection is done."}},
		{{Content: "Inspection summary."}},
		{{Content: "Stopping prematurely."}},
	}}
	a.deps.llmClient = model
	result := a.RunContext(coordinatorContext(t.Context(), 0), "Review demand completion.", nil, nil)
	if result.Error != nil || result.StopReason != "incomplete" || !strings.Contains(result.FinalOutput, "verify") || model.calls != 3 || strings.Contains(result.FinalOutput, "unrelated") {
		t.Fatalf("notification used another demand plan: calls=%d result=%+v", model.calls, result)
	}
	history := a.deps.ctxMgr.Snapshot().Messages
	if len(history) == 0 || history[0].ReviewPlanID != "demand" {
		t.Fatalf("missing review origin: %+v", history)
	}

}

func TestChecklistCloseoutByInteractionMode(t *testing.T) {
	for _, id := range []mode.ID{mode.Standard, mode.Plan, mode.SuperAgent} {
		t.Run(string(id), func(t *testing.T) {
			a := newTestAgent()
			definition, _ := mode.Resolve(id)
			if _, err := a.deps.toolExecutor.BindInteractionMode(definition.Snapshot); err != nil {
				t.Fatal(err)
			}
			model := &evidenceSequenceLLM{scripts: [][]types.StreamToken{
				{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "plan", Name: "todo_create", Arguments: `{"titles":["compare alternatives","deliver recommendation"],"sequential":false}`}}},
				{{Content: "Only the first step is done."}},
				{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "finish", Name: "todo_update", Arguments: `{"updates":[{"step":1,"status":"completed","result":"compared reliability and implementation cost"},{"step":2,"status":"completed","result":"recommend the minimal shared checklist"}]}`}}},
				{{Content: "Here is the comparison and recommendation."}},
			}}
			a.deps.llmClient = model
			tool := &todo.UpdateTool{}
			tool.SetApplyFn(a.updateTodos)
			opts := tools.RegistrationOptions{CoordinatorAllowed: true, PlanAllowed: true}
			a.deps.toolRegistry.RegisterWithOptions(tool, opts)
			a.deps.toolRegistry.RegisterWithOptions(&todo.CreateTool{UpdateTool: tool}, opts)
			result := a.RunContext(mode.WithSnapshot(t.Context(), definition.Snapshot), "Compare the approaches and recommend one.", nil, nil)
			wantCalls, wantAnswer := 2, "Only the first step is done."
			if id == mode.SuperAgent {
				wantCalls, wantAnswer = 4, "Here is the comparison and recommendation."
			}
			if result.Error != nil || model.calls != wantCalls || result.FinalOutput != wantAnswer {
				t.Fatalf("checklist ignored in %s: calls=%d result=%+v", id, model.calls, result)
			}
			snapshot := a.deps.ctxMgr.Snapshot()
			if snapshot.TodoGroup == "" || len(snapshot.TodoPlans[snapshot.TodoGroup]) != 2 {
				t.Fatal("mode did not persist its plan")
			}
		})
	}
}
func TestBlockedChecklistCanCloseWithVisibleReasons(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	a.run.todoTouched = true
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{
		{Content: "run tests", Status: "blocked", Reason: "test service unavailable"},
		{Content: "publish", Status: "cancelled", Reason: "user cancelled publishing"},
	})
	reasoning := &reasoningResult{Action: actionChat, ActionInput: "Implementation is ready."}
	if !a.turnRunner.handleText(reasoning, nil) || a.run.err != nil {
		t.Fatal("blocked plan caused a continuation loop")
	}
	if !strings.Contains(a.run.finalText, "test service unavailable") || !strings.Contains(a.run.finalText, "user cancelled publishing") {
		t.Fatal("closeout hid unfinished steps")
	}
	if a.deps.ctxMgr.Status().TasksDone {
		t.Fatal("blocked/cancelled plan reported fully complete")
	}
}
func TestTodoSaveFailureIsNotPublishedAsSuccess(t *testing.T) {
	a := newTestAgent()
	calls := 0
	a.interaction.Todos = func([]protocol.TodoItem) { calls++ }
	a.deps.persistTodos = func() error { return fmt.Errorf("storage unavailable") }
	_, err := a.updateTodos(protocol.TodoUpdate{Items: []protocol.TodoItem{{Content: "work", Status: "pending"}}})
	if err == nil || calls != 0 || a.deps.ctxMgr.Status().HasTasks {
		t.Fatal("failed persistence was acknowledged")
	}
}
func TestCompletionCannotResumeAnotherDemandPlan(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	a.deps.ctxMgr.SelectTodoGroup("other")
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "other work", Status: "pending"}})
	a.deps.ctxMgr.SelectTodoGroup("demand")
	if _, err := a.updateTodos(protocol.TodoUpdate{PlanID: "other", SelectOnly: true}); err == nil {
		t.Fatal("completion switched into an unrelated demand")
	}
}

type todoActivityHost struct {
	pending int
	group   string
}

func (*todoActivityHost) SubmitBackground(context.Context, protocol.BackgroundWork) (protocol.BackgroundReceipt, error) {
	return protocol.BackgroundReceipt{}, nil
}
func (*todoActivityHost) CancelBackground(context.Context, string) error { return nil }
func (h *todoActivityHost) PendingBackgroundPlan(group string) int       { h.group = group; return h.pending }

func TestResumedPlanUsesCurrentBackgroundActivity(t *testing.T) {
	a := newTestAgent()
	a.deps.ctxMgr.SelectTodoGroup("saved")
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "work", Status: "pending"}})
	host := &todoActivityHost{pending: 1}
	a.life.SetRunContext(protocol.WithBackgroundSubmitter(superAgentContext(t.Context()), host))
	a.run.todoTouched = true
	if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint != nil || host.group != "saved" {
		t.Fatal("active saved workers were ignored")
	}
	host.pending = 0
	if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint == nil {
		t.Fatal("idle unfinished plan was allowed to close")
	}
}
func TestResumingSavedPlanCannotEndAfterTextOnlyResponse(t *testing.T) {
	a := newTestAgent()
	a.deps.ctxMgr.SelectTodoGroup("saved")
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{ID: "verify", Content: "verify", Status: "pending"}})
	a.deps.llmClient = &evidenceSequenceLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "resume", Name: "todo_update", Arguments: `{"plan_id":"saved"}`}}},
		{{Content: "I will continue."}},
		{{Content: "I will continue."}},
		{{Content: "I will continue."}},
		{{Content: "I will continue."}},
	}}
	tool := &todo.UpdateTool{}
	tool.SetApplyFn(a.updateTodos)
	a.deps.toolRegistry.RegisterWithOptions(tool, tools.RegistrationOptions{CoordinatorAllowed: true})
	result := a.RunContext(superAgentContext(t.Context()), "Continue the saved plan.", nil, nil)
	if result.Error != nil || result.StopReason != "incomplete" || !strings.Contains(result.FinalOutput, "verify") || !strings.Contains(result.FinalOutput, "I will continue.") {
		t.Fatalf("resumed plan silently ended: %+v", result)
	}
}

func TestTodoUpdateFailureCannotSilentlyCloseEmptyPlan(t *testing.T) {
	a := newTestAgent()
	a.deps.persistTodos = func() error { return fmt.Errorf("storage unavailable") }
	tool := &todo.UpdateTool{}
	tool.SetApplyFn(a.updateTodos)
	a.deps.toolRegistry.Register(&todo.CreateTool{UpdateTool: tool})
	a.toolRunner.executeAndFeedback([]core.ToolCallItem{{ID: "create", Name: "todo_create", Args: map[string]any{
		"titles": []any{"work"}, "sequential": false,
	}}}, "", nil)
	if a.deps.ctxMgr.Status().HasTasks || !a.todoSummary().SyncFailed {
		t.Fatal("failed create was not recorded")
	}
	for i := 0; i < 2; i++ {
		if a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "Report ready."}, nil) {
			t.Fatal("failed checklist update was ignored")
		}
	}
	if !a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "Report ready."}, nil) {
		t.Fatal("correction did not terminate")
	}
	if !strings.Contains(a.run.finalText, "清单同步失败") || !strings.Contains(a.run.finalText, "storage unavailable") || !strings.Contains(a.run.finalText, "Report ready.") {
		t.Fatalf("lost report or failure diagnostic: %q", a.run.finalText)
	}
}

func TestSuccessfulTodoUpdateClearsSyncFailure(t *testing.T) {
	a := newTestAgent()
	a.run.todoUpdateError = "previous error"
	a.run.todoUpdateChecks = 2
	tool := &todo.UpdateTool{}
	tool.SetApplyFn(a.updateTodos)
	a.deps.toolRegistry.Register(tool)
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{ID: "work", Content: "work", Status: "pending"}})
	a.toolRunner.executeAndFeedback([]core.ToolCallItem{{ID: "update", Name: "todo_update", Args: map[string]any{
		"updates": []any{map[string]any{"step": 1, "status": "completed", "result": "verified"}},
	}}}, "", nil)
	if a.run.todoUpdateError != "" || a.run.todoUpdateChecks != 0 || !a.run.todoTouched {
		t.Fatal("successful reconciliation retained error")
	}
	if !a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "Done."}, nil) || strings.Contains(a.run.finalText, "同步失败") {
		t.Fatal("successful plan blocked")
	}
}

func TestStandardRunRepairsFailedTodoTransactionBeforeClosing(t *testing.T) {
	a := newTestAgent()
	a.deps.ctxMgr.SelectTodoGroup("verify-plan")
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{ID: "v", Content: "verify", Status: "pending"}})
	saves := 0
	a.deps.persistTodos = func() error {
		saves++
		if saves == 1 {
			return fmt.Errorf("temporary save failure")
		}
		return nil
	}
	model := &evidenceSequenceLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "first", Name: "todo_update", Arguments: `{"plan_id":"verify-plan","updates":[{"step":1,"status":"completed","result":"verified"}]}`}}},
		{{Content: "Done."}},
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "retry", Name: "todo_update", Arguments: `{"plan_id":"verify-plan","updates":[{"step":1,"status":"completed","result":"verified"}]}`}}},
		{{Content: "Verified and saved."}},
	}}
	a.deps.llmClient = model
	tool := &todo.UpdateTool{}
	tool.SetApplyFn(a.updateTodos)
	a.deps.toolRegistry.Register(tool)
	result := a.RunContext(t.Context(), "Verify the work.", nil, nil)
	if result.Error != nil || model.calls != 4 || saves != 2 || result.FinalOutput != "Verified and saved." || !a.deps.ctxMgr.Status().TasksDone {
		t.Fatalf("failed update was not reconciled: calls=%d saves=%d result=%+v", model.calls, saves, result)
	}
}

func TestTodoSyncFailureRetainsUnfinishedItemsInPartialReport(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	a.run.todoUpdateError = "disk unavailable"
	a.run.todoUpdateChecks = 2
	if !a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "Inspection report."}, nil) {
		t.Fatal("partial closeout blocked indefinitely")
	}
	for _, want := range []string{"Inspection report.", "清单同步失败", "fix", "verify", "未完成"} {
		if !strings.Contains(a.run.finalText, want) {
			t.Fatalf("missing %q in %q", want, a.run.finalText)
		}
	}
}

func TestCompletionTodoErrorIdentifiesAllowedPlanAndRecovery(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	tool := &todo.UpdateTool{}
	tool.SetApplyFn(a.updateTodos)
	a.deps.toolRegistry.Register(tool)
	selectPlan := func(id string) {
		a.toolRunner.executeAndFeedback([]core.ToolCallItem{{ID: id, Name: "todo_update", Args: map[string]any{"plan_id": id}}}, "", nil)
	}
	selectPlan("other")
	for _, hint := range []string{`"other"`, `"demand"`, "omit plan_id", "no changes"} {
		if !strings.Contains(a.run.todoUpdateError, hint) {
			t.Fatalf("missing recovery hint %q: %s", hint, a.run.todoUpdateError)
		}
	}
	if plan, err := a.updateTodos(protocol.TodoUpdate{SelectOnly: true}); err != nil || plan.ID != "demand" {
		t.Fatalf("implicit plan selection failed: %+v %v", plan, err)
	}
	selectPlan("demand")
	if a.run.todoUpdateError != "" || !a.run.todoTouched {
		t.Fatalf("recovery failed: %s", a.run.todoUpdateError)
	}
}

func TestCompletionTodoWithoutPlanIDUsesNotificationPlan(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	a.deps.ctxMgr.SelectTodoGroup("other")
	a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "unrelated", Status: "pending"}})
	plan, err := a.updateTodos(protocol.TodoUpdate{Patch: true, Items: []protocol.TodoItem{{Content: "notification work", Status: "pending"}}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.ID != "demand" {
		t.Fatalf("updated unrelated active plan: %s", plan.ID)
	}
	a.deps.ctxMgr.SelectTodoGroup("other")
	if got := a.deps.ctxMgr.Snapshot().Todos; len(got) != 1 || got[0].Content != "unrelated" {
		t.Fatalf("foreign checklist modified: %+v", got)
	}
}

func TestReopenedTodoDoesNotRenewCorrectionBudget(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	for i := 0; i < 4; i++ {
		items := a.deps.ctxMgr.Todos()
		if i%2 == 0 {
			items[0].Status = "completed"
		} else {
			items[0].Status = "pending"
		}
		a.deps.ctxMgr.SetTodos(items)
		if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); (hint != nil) != (i < 2) {
			t.Fatalf("attempt %d continued=%v", i+1, hint != nil)
		}
	}
}

func TestEmptyResponseAfterToolResultsReportsUnfinishedWork(t *testing.T) {
	for _, summary := range []string{"The checklist was saved.", ""} {
		a := newTestAgent()
		tool := &todo.UpdateTool{}
		tool.SetApplyFn(a.updateTodos)
		a.deps.toolRegistry.Register(&todo.CreateTool{UpdateTool: tool})
		model := &evidenceSequenceLLM{scripts: [][]types.StreamToken{
			{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "plan", Name: "todo_create", Arguments: `{"titles":["verify changes"],"sequential":false}`}}},
			{{ReasoningContent: "thinking"}, {Content: "  "}},
			{{Content: summary}},
		}}
		a.deps.llmClient = model
		result := a.Run("Plan and verify changes.", nil, nil)
		wantText := summary
		if wantText == "" {
			wantText = fallbackSynthesize
		}
		if result.Error != nil || result.StopReason != "incomplete" || model.calls != 3 ||
			!strings.Contains(result.FinalOutput, wantText) || !strings.Contains(result.FinalOutput, "verify changes（未完成）") {
			t.Fatalf("calls=%d result=%+v", model.calls, result)
		}
		persisted := lastAssistantContent(a.deps.ctxMgr.Snapshot().Messages) == result.FinalOutput
		if !containsMessage(model.messages, synthesizePrompt) || persisted != (summary != "") {
			t.Fatalf("summary=%q persisted=%t messages=%+v", summary, persisted, model.messages)
		}
	}
}

func TestSequentialChecklistRejectsGapAndRecoversInAgentLoop(t *testing.T) {
	a := newTestAgent()
	update := &todo.UpdateTool{}
	update.SetApplyFn(a.updateTodos)
	a.deps.toolRegistry.Register(update)
	a.deps.toolRegistry.Register(&todo.CreateTool{UpdateTool: update})
	model := &evidenceSequenceLLM{}
	call := func(name, args string) {
		model.scripts = append(model.scripts, []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: fmt.Sprintf("call-%d", len(model.scripts)), Name: name, Arguments: args}}})
	}
	call("todo_create", `{"titles":["A","B","C","D","E","F","G","H"],"sequential":true}`)
	var rows []string
	for i := 1; i <= 8; i++ {
		rows = append(rows, fmt.Sprintf(`{"step":%d,"status":"completed","result":"verified %d"}`, i, i))
	}
	call("todo_update", `{"updates":[`+strings.Join(rows[1:], ",")+`]}`)
	for _, row := range rows {
		call("todo_update", `{"updates":[`+row+`]}`)
	}
	model.scripts = append(model.scripts, []types.StreamToken{{Content: "Eight steps complete."}})
	a.deps.llmClient = model
	var progress []int
	restore := a.BindInteraction(Interaction{Todos: func(items []protocol.TodoItem) { progress = append(progress, protocol.CountCompleted(items)) }})
	defer restore()
	result := a.Run("测试下待办，建8个，然后依次完成", nil, nil)
	if result.Error != nil || fmt.Sprint(progress) != "[0 1 2 3 4 5 6 7 8]" || !messagesContain(a.deps.ctxMgr.Snapshot().Transcript, "current step 1 first") {
		t.Fatalf("progress=%v error=%v; expected rejected gap followed by separate updates", progress, result.Error)
	}
}

func TestCoordinatorSyncFailureKeepsDeliverySeparateFromProgress(t *testing.T) {
	for _, tc := range []struct {
		name            string
		pending         int
		closed, partial bool
	}{
		{"waiting", 1, false, false}, {"closed", 0, true, false}, {"unfinished", 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := coordinatorWithTodos(t, tc.pending)
			if tc.closed {
				a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "done", Status: "completed", Result: "verified"}})
			}
			a.run.todoUpdateError = "sync unavailable"
			a.run.deliveryOnly = true
			answer := `{"result":"available"}`
			if !a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: answer}, nil) || a.run.finalText != answer || !a.todoSummary().SyncFailed || a.run.partialCloseout != tc.partial {
				t.Fatalf("answer=%q summary=%+v partial=%v", a.run.finalText, a.todoSummary(), a.run.partialCloseout)
			}
		})
	}
}

func TestOverlappingNotificationsUpdateOnlyTheirOwnStep(t *testing.T) {
	a := newTestAgent()
	tool := &todo.UpdateTool{}
	tool.SetApplyFn(a.updateTodos)
	a.deps.toolRegistry.RegisterWithOptions(tool, tools.RegistrationOptions{CoordinatorAllowed: true})
	for _, id := range []string{"A", "B"} {
		a.deps.ctxMgr.SelectTodoGroup(id)
		a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{ID: "verify-" + id, Step: 1, Content: "verify " + id, Status: "pending"}})
	}
	for _, id := range []string{"A", "B"} {
		model := &evidenceSequenceLLM{scripts: [][]types.StreamToken{
			{{ToolCallDelta: &types.ToolCallDelta{ID: "finish-" + id, Name: "todo_update", Arguments: fmt.Sprintf(`{"updates":[{"step":1,"status":"completed","result":"checked %s"}]}`, id)}}},
			{{Content: "Delivered " + id}}, {{Content: "extra"}}, {{Content: "extra"}},
		}}
		a.deps.llmClient = model
		ctx := protocol.WithCoordination(superAgentContext(t.Context()), protocol.Coordination{GroupID: id, Notification: true})
		result := a.RunContext(ctx, "Review "+id, nil, nil)
		if result.Error != nil || model.calls != 2 || result.FinalOutput != "Delivered "+id {
			t.Fatalf("group %s calls=%d result=%+v", id, model.calls, result)
		}
	}
	for _, id := range []string{"A", "B"} {
		a.deps.ctxMgr.SelectTodoGroup(id)
		if got := a.deps.ctxMgr.Todos(); len(got) != 1 || got[0].Status != "completed" || got[0].Result != "checked "+id {
			t.Fatalf("group %s has %+v", id, got)
		}
	}
}

func TestNotificationWaitsForNewWorkBeforeTodoCorrection(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("sync_failed=%t", failed), func(t *testing.T) {
			a := coordinatorWithTodos(t, 0)
			host := &todoActivityHost{pending: 1}
			a.life.SetRunContext(protocol.WithBackgroundSubmitter(coordinatorContext(t.Context(), 0), host))
			// The notification was settled at dispatch, but this turn resumed a worker.
			a.BackgroundAccepted(protocol.BackgroundReceipt{ID: "worker", GroupID: "demand"}, false)
			want := "todo_completion"
			if failed {
				want = "todo_sync"
				a.run.todoUpdateError = "storage unavailable"
			}
			if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint != nil || host.group != "demand" {
				t.Fatalf("new work ignored: hint=%+v group=%q", hint, host.group)
			}
			if a.run.todoUpdateChecks != 0 || a.run.plan("demand").checks != 0 || a.run.partialCloseout {
				t.Fatal("yield consumed a correction or closed the plan")
			}
			if got := a.todoSummary(); got.SyncFailed != failed || got.Open != 2 {
				t.Fatalf("lost outstanding work: %+v", got)
			}
			// Live state takes precedence over the earlier submission flag.
			host.pending = 0
			if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint == nil || hint.Type != want {
				t.Fatalf("idle plan expected %s, got %+v", want, hint)
			}
		})
	}
}

func TestNotificationSyncWaitIsScopedToPlan(t *testing.T) {
	for _, tc := range []struct {
		name       string
		group      string
		goal, wait bool
	}{
		{"same plan", "demand", false, true},
		{"different plan", "other", false, false},
		{"goal", "demand", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := coordinatorWithTodos(t, 0)
			ctx := protocol.WithCoordination(superAgentContext(t.Context()), protocol.Coordination{
				GroupID: tc.group, Notification: true, PendingReviews: 1,
			})
			if tc.goal {
				ctx = protocol.WithGoalContinuation(ctx)
			}
			a.life.SetRunContext(ctx)
			a.run.todoUpdateError = "save failed"
			_, got := a.turnRunner.reviewChecklist(GoalDecision{}, false)
			if (got == nil) != tc.wait || got != nil && got.Type != "todo_sync" {
				t.Fatalf("wait=%t hint=%+v", tc.wait, got)
			}
		})
	}
}

func TestNotificationYieldStillReportsFailedTodoWrite(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	// Hosts without live activity rely on this run's successful submission.
	a.BackgroundAccepted(protocol.BackgroundReceipt{ID: "worker", GroupID: "demand"}, false)
	a.run.todoUpdateError = "storage unavailable"
	if !a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: "Verification dispatched."}, nil) {
		t.Fatal("sync failure reopened a waiting notification")
	}
	if !strings.Contains(a.run.finalText, "storage unavailable") || !strings.Contains(a.run.finalText, "verify") || !a.todoSummary().SyncFailed {
		t.Fatalf("failed update disappeared from progress: %q", a.run.finalText)
	}
}

func TestNotificationCannotRequestWorkFromAnotherChecklist(t *testing.T) {
	for _, group := range []string{"demand", ""} {
		t.Run("group="+group, func(t *testing.T) {
			a := newTestAgent()
			a.life.SetRunContext(protocol.WithCoordination(superAgentContext(t.Context()), protocol.Coordination{GroupID: group, Notification: true}))
			a.deps.ctxMgr.SelectTodoGroup("other")
			a.deps.ctxMgr.SetTodos([]protocol.TodoItem{
				{Content: "unrelated work", Status: "pending"},
				{Content: "unrelated blocker", Status: "blocked", Reason: "other plan"},
			})
			if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint != nil {
				t.Fatalf("notification prompted work on another plan: %+v", hint)
			}
			a.run.todoBatches = todoReminderBatches
			if reminder := a.todoProgressReminder([]types.ToolDef{{Function: types.FunctionDef{Name: protocol.TodoUpdateTool}}}); len(reminder) != 0 {
				t.Error("unexpected progress reminder")
			}
			if got := a.todoSummary(); got != (protocol.TodoSummary{}) {
				t.Errorf("counted another plan: %+v", got)
			}
			if got := a.turnRunner.closeAnswer("answer"); got != "answer" {
				t.Errorf("reported another plan: %q", got)
			}
			a.run.todoUpdateError = "save failed"
			if got := a.turnRunner.closeAnswer("answer"); !strings.Contains(got, "save failed") || strings.Contains(got, "unrelated") {
				t.Errorf("forced closeout: %q", got)
			}
			if got := a.todoSummary(); got != (protocol.TodoSummary{SyncFailed: true}) {
				t.Errorf("sync failure summary: %+v", got)
			}
		})
	}
}

func TestDispatchCannotPatchAnotherPendingPlanImplicitly(t *testing.T) {
	for _, name := range []string{"overlap", "after selecting C", "after resuming C", "explicit reopen", "idle target", "before dispatch"} {
		t.Run(name, func(t *testing.T) {
			a := newTestAgent()
			host := &todoActivityHost{pending: 1}
			a.life.SetRunContext(protocol.WithBackgroundSubmitter(superAgentContext(t.Context()), host))
			a.run.identity.RunID = "B"
			for _, id := range []string{"A", "C", "B"} {
				a.deps.ctxMgr.SelectTodoGroup(id)
				a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{ID: id, Content: "work " + id, Status: "in_progress"}})
			}
			if name != "before dispatch" {
				a.BackgroundAccepted(protocol.BackgroundReceipt{ID: "worker", GroupID: "B"}, false)
			}
			if name == "idle target" {
				host.pending = 0
			}
			active := "B"
			switch name {
			case "after resuming C":
				active = "C"
				a.BackgroundAccepted(protocol.BackgroundReceipt{ID: "resumed", GroupID: active}, true)
			case "after selecting C", "explicit reopen":
				active = "C"
				if name == "explicit reopen" {
					active = "A"
				}
				if _, err := a.updateTodos(protocol.TodoUpdate{PlanID: active, SelectOnly: true}); err != nil {
					t.Fatal(err)
				}
			}
			saves := 0
			a.deps.persistTodos = func() error { saves++; return nil }
			patch := protocol.TodoUpdate{PlanID: "A", Patch: true, Items: []protocol.TodoItem{{Step: 1, Status: "completed", Result: "verified"}}}
			_, err := a.updateTodos(patch)
			if name == "overlap" || active == "C" {
				if err == nil || host.group != "A" || saves != 0 || a.deps.ctxMgr.ActiveTodoPlanID() != active || a.deps.ctxMgr.Snapshot().TodoPlans["A"][0].Status != "in_progress" {
					t.Fatalf("foreign update err=%v query=%q saves=%d active=%q", err, host.group, saves, a.deps.ctxMgr.ActiveTodoPlanID())
				}
				patch.PlanID = ""
				_, err = a.updateTodos(patch)
			}
			if err != nil || saves != 1 || !a.deps.ctxMgr.Status().TasksDone {
				t.Fatalf("valid update err=%v saves=%d", err, saves)
			}
		})
	}
}

func TestTodoCompletionResultPolicyByMode(t *testing.T) {
	newAgent := func(ctx context.Context) *Agent {
		a := newTestAgent()
		a.life.SetRunContext(ctx)
		if _, err := a.deps.ctxMgr.ApplyTodos(protocol.TodoUpdate{
			Items: []protocol.TodoItem{{Content: "finish work", Status: "pending"}},
		}, nil); err != nil {
			t.Fatal(err)
		}
		return a
	}

	ordinary := newAgent(t.Context())
	if _, err := ordinary.updateTodos(protocol.TodoUpdate{
		Patch: true,
		Items: []protocol.TodoItem{{Step: 1, Status: "completed"}},
	}); err != nil {
		t.Fatalf("ordinary chat should allow completed without result: %v", err)
	}

	goalCtx := protocol.WithGoalContinuation(t.Context())
	goalAgent := newAgent(goalCtx)
	if _, err := goalAgent.updateTodos(protocol.TodoUpdate{
		Patch: true,
		Items: []protocol.TodoItem{{Step: 1, Status: "completed"}},
	}); err == nil || !strings.Contains(err.Error(), "requires a brief result") {
		t.Fatalf("goal run must still require result, got err=%v", err)
	}
}
