package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"nekocode/agent/policy"
	"nekocode/internal/i18n"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
	"nekocode/tools/filesystem/read"
	"nekocode/tools/task"
	"nekocode/tools/taskbridge"
	"nekocode/tools/todo"
)

func TestAdvisoryTodoCloseout(t *testing.T) {
	const answer = `{"units":24,"signed":null}`
	for _, tc := range []struct {
		name    string
		blocked bool
		calls   int
	}{
		{"blocked", true, 3}, {"open", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAgent()
			update := &todo.UpdateTool{}
			update.SetApplyFn(a.updateTodos)
			a.deps.toolRegistry.Register(update)
			a.deps.toolRegistry.Register(&todo.CreateTool{UpdateTool: update})
			model := &evidenceSequenceLLM{}
			a.deps.llmClient = model
			call := func(name, args string) {
				model.scripts = append(model.scripts, []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: name, Name: name, Arguments: args}}})
			}
			call("todo_create", `{"titles":["stock","signature"],"sequential":false}`)
			if !tc.blocked {
				model.scripts = append(model.scripts, []types.StreamToken{{Content: answer}})
			}
			call("todo_update", `{"updates":[{"step":1,"status":"completed","result":"24"},{"step":2,"status":"blocked","reason":"missing"}]}`)
			model.scripts = append(model.scripts, []types.StreamToken{{Content: answer}})
			var summary protocol.RunSummary
			result := a.RunContext(t.Context(), "Return only JSON.", nil, func(e protocol.StepEvent) {
				if e.Summary != nil {
					summary = *e.Summary
				}
			})
			want := protocol.TodoSummary{Blocked: 1}
			if tc.calls == 2 {
				want = protocol.TodoSummary{Open: 2}
			}
			t.Logf("calls=%d todo=%+v", model.calls, summary.Todos)
			if result.Error != nil || result.FinalOutput != answer || model.calls != tc.calls || summary.Todos != want {
				t.Fatalf("result=%+v", result)
			}
			history := a.deps.ctxMgr.Snapshot().Messages
			if history[len(history)-1].Content != answer {
				t.Fatal("answer changed in transcript")
			}
		})
	}
}

func TestPreservesDeliveryContracts(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint == nil {
		t.Fatal("coordinator silently abandoned plan")
	}
	a.loopRunner.options.ReviewGoal = func(GoalDecision) string { return "" }
	a.run.todoTouched = true
	if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint == nil {
		t.Fatal("goal silently abandoned plan")
	}
}

func TestHintScope(t *testing.T) {
	a, c := newTestAgentWithLLM(types.StreamToken{Content: "ok"})
	a.deps.toolRegistry.Register(&read.ReadTool{})
	snap := a.deps.ctxMgr.Snapshot()
	snap.Archive = "historical export"
	a.deps.ctxMgr.Restore(snap)
	for _, input := range []string{"original line 3", "read sample.go"} {
		if _, err := a.modelRunner.callLLMForTool(t.Context(), input); err != nil {
			t.Fatal(err)
		}
		for _, m := range c.messages {
			if strings.Contains(m.Content, "For this historical lookup") || strings.Contains(m.Content, "User-supplied path:") {
				t.Fatal(m.Content)
			}
		}
	}
}

func TestKeepsFreshnessFacts(t *testing.T) {
	a, path, record := savedTotals(t, Config{}, true)
	updateTotal(t, path)
	got := a.recordSourceNotice(t.Context())
	if !strings.Contains(got, "source content changed") || !strings.Contains(got, record) || strings.Contains(got, "recompute from") {
		t.Fatal(got)
	}
}

func TestAgentReconcilesOnlyFailedTodoSync(t *testing.T) {
	a := newTestAgent()
	a.life.SetRunContext(t.Context())
	if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); !a.advisoryTodos() || hint != nil {
		t.Fatal("healthy run forced to continue")
	}
	a.run.todoUpdateError = "write failed"
	if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint == nil {
		t.Fatal("failed update ignored")
	}
	a.observeTodoProgress([]core.ToolCallResult{{Name: "todo_update"}})
	if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); hint != nil || !a.advisoryTodos() {
		t.Fatal("guidance persisted after recovery")
	}
}

type repeatedFailureTool struct{ evidenceCountingTool }

func (f *repeatedFailureTool) Execute(context.Context, map[string]any) (core.ToolOutput, error) {
	return core.ToolOutput{}, errors.New("input missing")
}

func TestForegroundRetryHint(t *testing.T) {
	a := newTestAgent()
	a.deps.toolRegistry.Register(&repeatedFailureTool{})
	model := &evidenceSequenceLLM{}
	a.deps.llmClient = model
	for _, id := range []string{"first", "second"} {
		model.scripts = append(model.scripts, []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: id, Name: "inspect", Arguments: "{}"}}})
	}
	model.scripts = append(model.scripts, []types.StreamToken{{Content: "blocked"}})
	result := a.RunContext(t.Context(), "inspect", nil, func(protocol.StepEvent) {})
	seen := false
	for _, m := range model.messages {
		seen = seen || strings.Contains(m.Content, "repeated_failure")
	}
	if result.Error != nil || !seen || model.calls != 3 {
		t.Fatalf("hint=%t calls=%d err=%v", seen, model.calls, result.Error)
	}
}

func TestPendingResumeYield(t *testing.T) {
	loop := [][]string{{"new"}}
	for range 10 {
		loop = append(loop, []string{"waiting"})
	}
	for _, tc := range []struct {
		name      string
		pending   int
		batches   [][]string
		wantCalls int
	}{
		{"loop", 1, loop, 3},
		{"stop correction", 1, [][]string{{"new"}, {"waiting"}, {"waiting"}, {"independent"}}, 5},
		{"notification", 1, [][]string{{"new"}, {"waiting"}, {"waiting"}, {"independent"}}, 5},
		{"open checklist", 1, [][]string{{"new"}, {"waiting"}, {"waiting"}, {"independent"}}, 5},
		{"foreign fork", 1, [][]string{{"fork"}, {"waiting"}, {"waiting"}, {"independent"}}, 5},
		{"no dispatch", 1, [][]string{{"waiting"}, {"waiting"}, {"independent"}}, 4},
		{"sibling only", 1, [][]string{{"new"}, {"waiting"}, {"waiting"}, {"independent"}}, 5},
		{"settled", 0, [][]string{{"new"}, {"waiting"}, {"waiting"}, {"independent"}}, 5},
		{"different owners", 1, [][]string{{"new"}, {"waiting"}, {"waiting-other"}, {"independent"}}, 5},
		{"both plans dispatched", 1, [][]string{{"new", "fork"}, {"waiting-other"}, {"waiting-other"}, {"independent"}}, 5},
		{"same foreign owner", 1, [][]string{{"new"}, {"waiting-other"}, {"waiting-other"}, {"independent"}}, 5},
		{"mixed", 1, [][]string{{"new"}, {"waiting"}, {"waiting", "independent"}}, 4},
		{"intervening work", 1, [][]string{{"new"}, {"waiting"}, {"independent"}, {"waiting"}}, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAgent()
			submit := task.NewSubmitTool()
			var ids []string
			submit.Wire(func(_ context.Context, spec taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
				ids = append(ids, spec.ResumeID)
				if strings.HasPrefix(spec.ResumeID, "waiting") {
					return nil, &protocol.PendingDelivery{TaskID: spec.ResumeID}
				}
				group := "demand"
				if spec.ForkID != "" {
					group = "other"
				}
				id := "waiting"
				if group == "other" && tc.name == "both plans dispatched" {
					id = "waiting-other"
				}
				a.BackgroundAccepted(protocol.BackgroundReceipt{ID: id, GroupID: group}, spec.ResumeID != "")
				return &taskbridge.TaskResult{ID: id, Status: taskbridge.TaskStatusAccepted}, nil
			})
			a.deps.toolRegistry.Register(submit)
			model := &evidenceSequenceLLM{}
			a.deps.llmClient = model
			for i, batch := range tc.batches {
				var tokens []types.StreamToken
				for j, id := range batch {
					args := fmt.Sprintf(`{"prompt":"continue step %d","resume_id":%q}`, i, id)
					switch id {
					case "new":
						args = `{"prompt":"start"}`
					case "fork":
						args = `{"prompt":"inspect","fork_from":"source","isolation":"shared"}`
					}
					tokens = append(tokens, types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: j, ID: fmt.Sprintf("%d-%d", i, j), Name: "task_submit", Arguments: args}})
				}
				model.scripts = append(model.scripts, tokens)
			}
			model.scripts = append(model.scripts, []types.StreamToken{{Content: "normal answer"}})
			host := &reviewReadyHost{todoActivityHost: todoActivityHost{pending: tc.pending}, ready: tc.name != "sibling only" && tc.pending > 0}
			ctx := protocol.WithBackgroundSubmitter(superAgentContext(t.Context()), host)
			ctx = i18n.WithLanguage(ctx, i18n.English)
			ctx = protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{RunID: "demand"})
			switch tc.name {
			case "stop correction":
				first := true
				err := a.deps.gov.Register(policy.Hook{Name: "check progress", Point: policy.Stop, Guard: true,
					Run: func(context.Context, policy.State) (*policy.Result, error) {
						if !first {
							return nil, nil
						}
						first = false
						return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "finish independent work"}}, nil
					}})
				if err != nil {
					t.Fatal(err)
				}
			case "notification":
				ctx = coordinatorContext(ctx, 1)
			case "open checklist", "running":
				a.deps.ctxMgr.SelectTodoGroup("demand")
				a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "independent work", Status: "pending"}})
			}
			result := a.RunContext(ctx, "continue", nil, func(protocol.StepEvent) {})
			if result.Error != nil || model.calls != tc.wantCalls || result.FinalOutput == "" {
				t.Fatalf("calls=%d ids=%v result=%+v", model.calls, ids, result)
			}
			if tc.name == "foreign fork" && (a.run.plans["other"] == nil || !a.run.plans["other"].dispatched["waiting"] || host.group != "") {
				t.Fatalf("fork attributed to the current request: ids=%v query=%q", ids, host.group)
			}
			if tc.name == "loop" {
				if host.group != "demand" || len(ids) != 3 || !strings.Contains(result.FinalOutput, "completion notice") {
					t.Fatal(result)
				}
			} else if !strings.Contains(strings.Join(ids, ","), "independent") || result.FinalOutput != "normal answer" {
				t.Fatalf("independent work lost: %v %+v", ids, result)
			}
		})
	}
}

func TestBatchResumeOnlyYieldsForAcceptedPlans(t *testing.T) {
	a := newTestAgent()
	// This host lacks a live activity query, so the checklist relies on dispatches.
	ctx := protocol.WithBackgroundSubmitter(superAgentContext(t.Context()), struct{ protocol.BackgroundSubmitter }{&todoActivityHost{}})
	a.life.SetRunContext(ctx)
	for _, group := range []string{"A", "B", "current"} {
		a.deps.ctxMgr.SelectTodoGroup(group)
		a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: group, Status: "pending"}})
	}
	a.run.todoTouched = true
	submit := task.NewSubmitTool()
	submit.Wire(func(_ context.Context, spec taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
		if spec.ResumeID == "rejected" {
			return nil, errors.New("admission failed")
		}
		group := map[string]string{"first": "A", "second": "B"}[spec.ResumeID]
		a.BackgroundAccepted(protocol.BackgroundReceipt{ID: spec.ResumeID, GroupID: group}, true)
		return &taskbridge.TaskResult{ID: spec.ResumeID, Status: taskbridge.TaskStatusAccepted}, nil
	})
	a.deps.toolRegistry.Register(submit)
	var calls []core.ToolCallItem
	for _, id := range []string{"first", "second", "rejected"} {
		calls = append(calls, core.ToolCallItem{ID: id, Name: "task_submit", Args: map[string]any{"resume_id": id, "prompt": "continue"}})
	}
	a.toolRunner.executeAndFeedback(calls, "", nil)
	if group := a.deps.ctxMgr.ActiveTodoPlanID(); group != "B" {
		t.Fatalf("last accepted owner=%q", group)
	}
	for _, group := range []string{"current", "A", "B"} {
		a.deps.ctxMgr.SelectTodoGroup(group)
		if _, hint := a.turnRunner.reviewChecklist(GoalDecision{}, false); (hint != nil) != (group == "current") {
			t.Errorf("plan %q needs correction=%v", group, hint != nil)
		}
	}
}

type reviewReadyHost struct {
	running bool
	todoActivityHost
	ready bool
}

func (h *reviewReadyHost) BackgroundWait(group, id string) protocol.BackgroundWait {
	h.group = group
	if group != "demand" {
		return protocol.BackgroundWait{}
	}
	pending := h.ready && (id == "worker" || id == "waiting")
	return protocol.BackgroundWait{Running: h.running && id == "worker", ReviewPending: pending, ReviewComplete: pending && id == "worker"}
}

type reviewOnlyHost struct{ todoActivityHost }

func (*reviewOnlyHost) PendingBackgroundReview(group, id string) (bool, bool) {
	ready := group == "demand" && id == "worker"
	return ready, ready
}

func TestDispatchReadLeavesFinalAnswerToReview(t *testing.T) {
	for _, name := range []string{"ready", "legacy review", "running", "follow-up", "other admission", "foreign", "pinned", "failed read", "not ready", "open checklist", "notification", "mixed", "stop correction"} {
		t.Run(name, func(t *testing.T) {
			a := newTestAgent()
			running := name == "running" || name == "follow-up"
			var host protocol.BackgroundSubmitter = &reviewReadyHost{todoActivityHost: todoActivityHost{pending: 1}, running: running, ready: name != "not ready" && !running}
			if name == "legacy review" {
				host = &reviewOnlyHost{todoActivityHost{pending: 1}}
			}
			ctx := protocol.WithBackgroundSubmitter(superAgentContext(t.Context()), host)
			ctx = protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{RunID: "demand"})
			submit := task.NewSubmitTool()
			submit.Wire(func(context.Context, taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
				id := "worker"
				if name == "other admission" {
					id = "sibling"
				}
				a.BackgroundAccepted(protocol.BackgroundReceipt{ID: id, GroupID: "demand"}, false)
				return &taskbridge.TaskResult{ID: id, Status: taskbridge.TaskStatusAccepted}, nil
			})
			read := task.NewResultTool()
			read.Wire(func(_ context.Context, q taskbridge.ResultQuery) (taskbridge.ResultPage, error) {
				if running {
					return taskbridge.ResultPage{}, &taskbridge.ResultNotReadyError{Status: "running"}
				}
				if name == "failed read" {
					return taskbridge.ResultPage{}, errors.New("read failed")
				}
				return taskbridge.ResultPage{ID: q.ID, Status: "completed", Content: "checked report"}, nil
			})
			a.deps.toolRegistry.Register(submit)
			a.deps.toolRegistry.Register(read)
			args := `{"id":"worker"}`
			switch name {
			case "foreign":
				args = `{"id":"other"}`
			case "pinned":
				args = `{"id":"worker","attempt_id":"old"}`
			case "follow-up":
				ctx = coordinatorContext(protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{RunID: "notice"}), 0)
				a.deps.ctxMgr.SelectTodoGroup("demand")
			case "notification":
				ctx = coordinatorContext(ctx, 0)
			case "open checklist", "running":
				a.deps.ctxMgr.SelectTodoGroup("demand")
				a.deps.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "remaining work", Status: "pending"}})
			case "stop correction":
				first := true
				if err := a.deps.gov.Register(policy.Hook{Name: "review", Point: policy.Stop, Guard: true, Run: func(context.Context, policy.State) (*policy.Result, error) {
					if first {
						first = false
						return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "continue"}}, nil
					}
					return nil, nil
				}}); err != nil {
					t.Fatal(err)
				}
			}
			reads := []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: "read", Name: "task_result", Arguments: args}}}
			if name == "mixed" {
				reads = append(reads, types.StreamToken{ToolCallDelta: &types.ToolCallDelta{Index: 1, ID: "other", Name: "task_result", Arguments: `{"id":"other"}`}})
			}
			m := &evidenceSequenceLLM{}
			m.scripts = [][]types.StreamToken{{{ToolCallDelta: &types.ToolCallDelta{ID: "submit", Name: "task_submit", Arguments: `{"prompt":"inspect"}`}}}, reads, {{Content: "final answer"}}}
			a.deps.llmClient = m
			result := a.RunContext(ctx, "inspect", nil, nil)
			if result.Error != nil {
				t.Fatal(result.Error)
			}
			if name == "ready" || name == "legacy review" || running {
				want := "checked report"
				if running {
					want = "running"
				}
				if m.calls != 2 || result.FinalOutput != "后台任务已派发，正在等待完成通知。" || !messagesContain(a.deps.ctxMgr.Snapshot().Messages, want) {
					t.Fatalf("calls=%d result=%+v", m.calls, result)
				}
			} else if m.calls != 3 || result.FinalOutput != "final answer" {
				t.Fatalf("calls=%d result=%+v", m.calls, result)
			}
		})
	}
}
