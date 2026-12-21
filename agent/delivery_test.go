package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
	"nekocode/tools/filesystem/write"
	"nekocode/tools/permission"
)

type deliveryModel struct {
	evidenceSequenceLLM
	toolCounts []int
}

func (m *deliveryModel) ChatStream(ctx context.Context, messages []types.Message, defs []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	m.toolCounts = append(m.toolCounts, len(defs))
	return m.evidenceSequenceLLM.ChatStream(ctx, messages, defs)
}

type deliveryTool struct{ evidenceCountingTool }

func (*deliveryTool) Description() string { return strings.Repeat("detailed inspection schema ", 500) }

func TestDeliveryReservePreservesToolResultAndJSON(t *testing.T) {
	for _, kind := range []string{"last_call", "token_limit", "external_limit", "ample"} {
		t.Run(kind, func(t *testing.T) {
			a := newTestAgent()
			tool := &deliveryTool{}
			a.deps.toolRegistry.Register(tool)
			model := &deliveryModel{}
			a.deps.llmClient = model
			const want = `{"id":9007199254740993,"verified":true}`
			model.scripts = [][]types.StreamToken{
				{{ToolCallDelta: &types.ToolCallDelta{ID: "once", Name: "inspect", Arguments: "{}"}, Usage: &types.StreamUsage{PromptTokens: 49000, CompletionTokens: 10}}},
				{{Content: "```json\n" + want + "\n```", Usage: &types.StreamUsage{PromptTokens: 320, CompletionTokens: 30}}},
			}
			ctx := t.Context()
			if kind == "last_call" {
				b, _ := modelbudget.New(2)
				ctx = modelbudget.WithRole(modelbudget.WithBudget(ctx, b), modelbudget.Coordinator, "")
			} else if kind == "external_limit" {
				b, _ := modelbudget.NewWithLimits(100, false, 130000)
				ctx = modelbudget.WithRole(modelbudget.WithBudget(ctx, b), modelbudget.Coordinator, "")
			} else {
				limit := 50000
				if kind == "ample" {
					limit = 100000
				}
				a.maxTokens = &limit
			}
			result := a.RunContext(WithDeliveryOptions(ctx, DeliveryOptions{Format: JSONAnswer}), "Inspect once. Return only JSON.", nil, nil)
			if result.Error != nil || result.FinalOutput != want || model.calls != 2 || tool.calls != 1 || model.toolCounts[0] == 0 {
				t.Fatalf("result=%+v calls=%v executions=%d", result, model.toolCounts, tool.calls)
			}
			if (model.toolCounts[1] == 0) != (kind != "ample") || messagesContain(model.messages, deliveryPrompt) != (kind != "ample") || !messagesContain(model.messages, "executed") {
				t.Fatal(model.toolCounts)
			}
			snapshot := a.deps.ctxMgr.Snapshot()
			if messagesContain(snapshot.Messages, deliveryPrompt) || snapshot.Transcript[len(snapshot.Transcript)-1].Content != want {
				t.Fatal("transient instruction persisted or answer lost")
			}
		})
	}
}

func TestSharedDeliveryWaitsForPlanAndUsesCoordinatorCost(t *testing.T) {
	a := newTestAgent()
	a.deps.llmClient = &deliveryModel{}
	a.deps.ctxMgr.SelectTodoGroup("active")
	host := &todoActivityHost{}
	b, _ := modelbudget.NewWithLimits(100, false, 30000)
	ctx := modelbudget.WithRole(modelbudget.WithBudget(t.Context(), b), modelbudget.Coordinator, "")
	ctx = protocol.WithBackgroundSubmitter(ctx, host)
	a.life.SetRunContext(ctx)
	a.run.hasToolResults = true
	a.modelRunner.streamCallbacks().OnUsage(types.StreamUsage{PromptTokens: 9900, CompletionTokens: 100})
	b.ObserveTokens(10000, true)
	check := func(ctx context.Context, want bool) {
		t.Helper()
		before := b.Snapshot()
		_, err := a.modelRunner.prepareWorkingRequest(ctx, contextmgr.ModelRequest{})
		if err != nil || a.run.deliveryOnly != want || b.Snapshot() != before {
			t.Fatalf("delivery=%v want=%v err=%v budget=%+v", a.run.deliveryOnly, want, err, b.Snapshot())
		}
	}
	check(ctx, false) // Exactly two calls still fit.
	host.pending = 1
	b.ObserveTokens(1, true) // A worker's last call contributes only to the shared total.
	check(ctx, false)
	if host.group != "active" {
		t.Fatalf("checked plan %q", host.group)
	}
	host.pending = 0
	check(protocol.WithCoordination(ctx, protocol.Coordination{GroupID: "active", PendingReviews: 1}), false)
	check(modelbudget.WithRole(ctx, modelbudget.Work, "worker"), false)
	check(modelbudget.WithRole(ctx, modelbudget.Handoff, "worker"), false)
	uncapped, _ := modelbudget.New(100)
	check(modelbudget.WithBudget(ctx, uncapped), false)
	check(ctx, true)
	a.run.hasToolResults = false
	check(ctx, false)
	a.run.reset()
	a.run.hasToolResults = true
	check(ctx, false)
}

func TestDeliveryRejectsUnexpectedToolWithoutReplayingWork(t *testing.T) {
	a := newTestAgent()
	tool := &deliveryTool{}
	a.deps.toolRegistry.Register(tool)
	model := &deliveryModel{}
	a.deps.llmClient = model
	for _, id := range []string{"one", "two"} {
		model.scripts = append(model.scripts, []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: id, Name: "inspect", Arguments: "{}"}}})
	}
	b, _ := modelbudget.New(2)
	ctx := modelbudget.WithRole(modelbudget.WithBudget(t.Context(), b), modelbudget.Coordinator, "")
	result := a.RunContext(ctx, "inspect", nil, nil)
	if !errors.Is(result.Error, protocol.ErrIncompleteResponse) || tool.calls != 1 || model.calls != 2 {
		t.Fatalf("%+v tool=%d calls=%d", result, tool.calls, model.calls)
	}
}

func TestDeliveryWithOpenPlanKeepsJSONAndSignalsIncomplete(t *testing.T) {
	a := coordinatorWithTodos(t, 0)
	a.run.deliveryOnly = true
	answer := `{"verified":false}`
	if !a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: answer}, nil) || a.run.finalText != answer || !a.run.partialCloseout || a.todoSummary().Open != 2 {
		t.Fatalf("answer=%q partial=%v summary=%+v", a.run.finalText, a.run.partialCloseout, a.todoSummary())
	}
}

func TestBareJSONRequiresSingleValidPayload(t *testing.T) {
	const valid = "```json\n[1,2]\n```"
	for _, raw := range []string{valid, ".\n[1,2]"} {
		if got := unwrapJSON(raw); got != "[1,2]" {
			t.Fatal(got)
		}
	}
	for _, raw := range []string{".\n[1]\nwarning", ".\n5", "...\n[]", "Note\n" + valid, valid + "\nwarning", "```json\n{bad}\n```", valid + "\n" + valid} {
		if got := unwrapJSON(raw); got != raw {
			t.Fatal(raw, got)
		}
	}
}

func TestDeliveryRealWriteAndReceipt(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{true: "missing", false: "received"}[fail], func(t *testing.T) {
			dir := t.TempDir()
			a := preservedTestAgent(t, dir)
			a.deps.toolRegistry.Register(&write.WriteTool{})
			a.deps.toolExecutor.SetPermissionMode(permission.ModeFull)
			model := &deliveryModel{}
			a.deps.llmClient = model
			const receipt = `{"file":"receipt.txt","id":9007199254740993,"ready":true}`
			model.scripts = [][]types.StreamToken{
				{{ToolCallDelta: &types.ToolCallDelta{ID: "create", Name: "write", Arguments: `{"path":"receipt.txt","content":"READY 9007199254740993\n"}`}}},
				{{Content: "```json\n" + receipt + "\n```"}},
			}
			if fail {
				model.scripts[1] = []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: "again", Name: "write", Arguments: `{"path":"receipt.txt","content":"bad"}`}}}
			}
			b, _ := modelbudget.New(2)
			ctx := modelbudget.WithRole(modelbudget.WithBudget(t.Context(), b), modelbudget.Coordinator, "")
			var got protocol.DeliverySummary
			result := a.RunContext(WithDeliveryOptions(ctx, DeliveryOptions{Format: JSONAnswer}), "写入 receipt.txt。成功后只返回 JSON 对象。", nil, func(e protocol.StepEvent) {
				if e.Action == protocol.StepActionRunSummary {
					got = e.Summary.Delivery
				}
			})
			if got != (protocol.DeliverySummary{Finalized: true, Reserved: true, AnswerAvailable: !fail, Partial: fail, ChangedToolCalls: 1}) {
				t.Errorf("delivery=%+v", got)
			}
			data, err := os.ReadFile(filepath.Join(dir, "receipt.txt"))
			if err != nil || string(data) != "READY 9007199254740993\n" || model.calls != 2 || model.toolCounts[1] != 0 {
				t.Fatalf("file=%q err=%v result=%+v tools=%v", data, err, result, model.toolCounts)
			}
			if fail {
				if !errors.Is(result.Error, protocol.ErrIncompleteResponse) || result.FinalOutput != "" {
					t.Fatal(result)
				}
			} else if result.Error != nil || result.FinalOutput != receipt {
				t.Fatal(result)
			}
		})
	}
}

func registerDeliveryAdvice(t *testing.T, a *Agent) {
	t.Helper()
	if err := a.deps.gov.Register(policy.Hook{Name: "advice", Point: policy.Stop, Run: func(context.Context, policy.State) (*policy.Result, error) {
		return &policy.Result{Hints: []policy.Hint{{Content: "clarify"}}}, nil
	}}); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryAdvisoryHintKeepsFinalAnswer(t *testing.T) {
	a := newTestAgent()
	a.run.deliveryOnly = true
	answer := `{"ready":true}`
	registerDeliveryAdvice(t, a)
	if !a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: answer}, nil) || a.run.finalText != answer || a.run.partialCloseout || len(a.run.pendingHints) != 0 {
		t.Fatalf("answer=%q", a.run.finalText)
	}
}

func TestDeliveryDropsOversizedToolSchemaOnlyAfterEvidence(t *testing.T) {
	a := newTestAgent()
	a.deps.llmClient = &deliveryModel{}
	req := contextmgr.ModelRequest{Tools: []types.ToolDef{{Type: "function", Function: types.FunctionDef{Name: "inspect", Description: strings.Repeat("inspect ", 150000)}}}}
	if _, err := a.modelRunner.prepareWorkingRequest(t.Context(), req); err == nil || a.run.deliveryOnly {
		t.Fatalf("initial request err=%v delivery=%v", err, a.run.deliveryOnly)
	}
	a.run.hasToolResults = true
	call, err := a.modelRunner.prepareWorkingRequest(t.Context(), req)
	if err != nil || !a.run.deliveryOnly || len(call.ToolDefs) != 0 || len(req.Tools) != 1 || !messagesContain(call.Messages, deliveryPrompt) {
		t.Fatalf("err=%v delivery=%v tools=%d", err, a.run.deliveryOnly, len(call.ToolDefs))
	}
}

func TestDeliveryReserveTracksRecentOutputsAndResets(t *testing.T) {
	var s runState
	s.reserve.Observe(0, 80)
	s.reserve.Observe(0, 400)
	s.reserve.Observe(0, 0)
	if s.reserve.Reserve(0) != 720 || s.reserve.Reserve(50) != 150 {
		t.Fatal(s.reserve)
	}
	s.reserve.Observe(0, 900000)
	if s.reserve.Reserve(0) > 3072 {
		t.Fatal(s.reserve)
	}
	s.reset()
	if s.reserve.Reserve(0) != 192 {
		t.Fatal(s.reserve)
	}
}

func TestDeliveryEvidenceInvalidatedByConcurrentOrLaterEdit(t *testing.T) {
	var s runState
	shell := func(outcome string, code int) core.ToolCallResult {
		return core.ToolCallResult{Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{{Tool: "shell", Status: "success", RawComplete: true, Process: protocol.ProcessObservation{State: "exited", ExitCodeKnown: true, ExitCode: code, TestOutcome: outcome}}}}}
	}
	for _, state := range []string{"pending", "unreadable"} {
		unconfirmed := shell("pass", 0)
		unconfirmed.Evidence.Executions[0].Process.TestReportState = state
		s.observeDelivery([]core.ToolCallResult{unconfirmed})
		if s.delivery.PassedTests != 0 {
			t.Errorf("counted %s report as passing", state)
		}
	}
	s.reset()
	pass := shell("pass", 0)
	edit := core.ToolCallResult{Evidence: protocol.ToolEvidence{FileChanged: true}}
	s.observeDelivery([]core.ToolCallResult{pass, shell("fail", 1), shell("pass", 1), shell("skip", 0)})
	if s.delivery.PassedTests != 1 || s.delivery.FailedTests != 1 {
		t.Fatal(s.delivery)
	}
	s.observeDelivery([]core.ToolCallResult{edit, pass})
	if s.delivery != (protocol.DeliverySummary{ChangedToolCalls: 1}) {
		t.Fatal(s.delivery)
	}
	s.observeDelivery([]core.ToolCallResult{pass})
	if s.delivery.PassedTests != 1 {
		t.Fatal(s.delivery)
	}
	s.reset()
	if s.delivery != (protocol.DeliverySummary{}) {
		t.Fatal(s.delivery)
	}
}

func TestGoalReviewCannotReopenReservedDelivery(t *testing.T) {
	a := newTestAgent()
	a.run.deliveryOnly = true
	a.loopRunner.options.ReviewGoal = func(GoalDecision) string { return "more work" }
	response := &reasoningResult{Action: actionChat, ActionInput: "partial answer"}
	if !a.turnRunner.handleText(response, nil) || !a.run.partialCloseout || len(a.run.pendingHints) != 0 || a.run.finalText != "partial answer" {
		t.Fatal(a.run.finalText, a.run.pendingHints)
	}
}

func TestReservedDeliveryCannotReopenWork(t *testing.T) {
	for _, tc := range []struct{ name, text string }{
		{"empty", " "},
		{"garbled", `<DSML calls> <DSML invoke name="edit">`},
		{"rejected", "blocked draft"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAgent()
			tool := &deliveryTool{}
			a.deps.toolRegistry.Register(tool)
			model := &deliveryModel{}
			a.deps.llmClient = model
			limit := 50000
			a.maxTokens = &limit
			model.scripts = [][]types.StreamToken{
				{{ToolCallDelta: &types.ToolCallDelta{ID: "once", Name: "inspect", Arguments: "{}"}, Usage: &types.StreamUsage{PromptTokens: 49000, CompletionTokens: 10}}},
				{{Content: tc.text, Usage: &types.StreamUsage{PromptTokens: 320, CompletionTokens: 30}}},
				{{Content: "unexpected retry"}},
			}
			if tc.name == "rejected" {
				if err := a.deps.gov.Register(policy.Hook{Name: "deny", Point: policy.Stop, Guard: true, Run: func(context.Context, policy.State) (*policy.Result, error) {
					return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "denied"}}, nil
				}}); err != nil {
					t.Fatal(err)
				}
			}
			result := a.RunContext(t.Context(), "inspect", nil, nil)
			if result.Error == nil || result.FinalOutput != "" || model.calls != 2 || tool.calls != 1 || model.toolCounts[1] != 0 {
				t.Fatalf("result=%+v model=%v tool=%d", result, model.toolCounts, tool.calls)
			}
			if tc.name == "rejected" {
				if !strings.Contains(result.Error.Error(), "denied") || messagesContain(a.deps.ctxMgr.Snapshot().Messages, tc.text) {
					t.Fatal(result)
				}
			} else if !errors.Is(result.Error, protocol.ErrIncompleteResponse) {
				t.Fatal(result)
			}
		})
	}
}

func TestRejectedDraftRetryDependsOnDeliveryMode(t *testing.T) {
	for _, mode := range []RecoveryMode{ResumeWork, ReceiptOnly} {
		t.Run(string(mode), func(t *testing.T) {
			a := newTestAgent()
			a.deps.ctxMgr.Restore(contextmgr.ManagerSnapshot{Messages: []types.Message{
				{Role: "user", Source: "user", Content: "inspect"},
				{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "one", Function: types.FunctionCall{Name: "inspect", Arguments: "{}"}}}},
				{Role: "tool", ToolCallID: "one", Content: "saved"},
			}})
			m := &deliveryModel{}
			a.deps.llmClient = m
			m.scripts = [][]types.StreamToken{{{Content: "draft"}}, {{Content: "corrected"}}}
			reviews := 0
			if err := a.deps.gov.Register(policy.Hook{Name: "reject first draft", Point: policy.Stop, Guard: true, Run: func(context.Context, policy.State) (*policy.Result, error) {
				reviews++
				if reviews == 1 {
					return &policy.Result{Decision: &policy.Decision{Action: policy.Reject, Reason: "revise"}}, nil
				}
				return nil, nil
			}}); err != nil {
				t.Fatal(err)
			}
			ctx := WithDeliveryOptions(t.Context(), DeliveryOptions{Recovery: mode})
			result := a.RunContext(ctx, "finish", nil, nil)
			if !messagesContain(m.messages, recoveryPrompt) || messagesContain(a.deps.ctxMgr.Snapshot().Messages, "draft") {
				t.Fatal("missing recovery prompt or persisted rejected draft")
			}
			if mode == ReceiptOnly {
				if result.Error == nil || result.FinalOutput != "" || m.calls != 1 || reviews != 1 {
					t.Fatalf("receipt result=%+v calls=%d reviews=%d", result, m.calls, reviews)
				}
			} else if result.Error != nil || result.FinalOutput != "corrected" || m.calls != 2 || reviews != 2 {
				t.Fatalf("resume result=%+v calls=%d reviews=%d", result, m.calls, reviews)
			}
		})
	}
}

func TestReceiptAdvisoryHintStillReviewsGoal(t *testing.T) {
	a := newTestAgent()
	a.deps.ctxMgr.Restore(contextmgr.ManagerSnapshot{Messages: []types.Message{
		{Role: "user", Source: "user", Content: "inspect and return only JSON"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "one", Function: types.FunctionCall{Name: "inspect", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "one", Content: "saved"},
	}})
	const answer = `{"verified":false}`
	m := &deliveryModel{}
	m.scripts = [][]types.StreamToken{{{Content: answer}}}
	a.deps.llmClient = m
	registerDeliveryAdvice(t, a)
	reviews, chats := 0, 0
	result := a.RunWithOptions(t.Context(), "finish", nil, func(ev protocol.StepEvent) {
		if ev.Action == protocol.StepActionChat && ev.Output == answer {
			chats++
		}
	}, RunOptions{
		Delivery:    DeliveryOptions{Recovery: ReceiptOnly},
		ReviewGoal:  func(GoalDecision) string { reviews++; return "verify" },
		OnGoalRetry: func() { t.Error("unexpected goal retry") },
	})
	if result.Error != nil || result.FinalOutput != answer || result.StopReason != "incomplete" || reviews != 1 || chats != 1 || m.calls != 1 || m.toolCounts[0] != 0 || len(a.run.pendingHints) != 0 {
		t.Fatalf("result=%+v reviews=%d chats=%d tools=%v hints=%v", result, reviews, chats, m.toolCounts, a.run.pendingHints)
	}
}
