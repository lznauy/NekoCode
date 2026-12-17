package agent

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session"
	"nekocode/tools/core"
	"nekocode/tools/filesystem/write"
	"nekocode/tools/permission"
	tasktool "nekocode/tools/task"
)

func TestDeliveryRecoveryAfterReload(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "receipt.txt")
	agent := func() (*Agent, *deliveryModel) {
		a := preservedTestAgent(t, dir)
		a.deps.toolRegistry.Register(&write.WriteTool{})
		a.deps.toolExecutor.SetPermissionMode(permission.ModeFull)
		m := &deliveryModel{}
		a.deps.llmClient = m
		return a, m
	}
	a, m := agent()
	role := types.RoleIdentity{ID: "standard", Revision: "fixture"}
	a.deps.ctxMgr.SetRole(types.MessageActor{RoleIdentity: role, RunID: "original"}, nil)
	writeCall := types.StreamToken{ToolCallDelta: &types.ToolCallDelta{ID: "create", Name: "write", Arguments: `{"path":"receipt.txt","content":"READY 9007199254740993\n"}`}}
	m.scripts = [][]types.StreamToken{{writeCall}, {writeCall}}
	b, _ := modelbudget.New(2)
	ctx := modelbudget.WithRole(modelbudget.WithBudget(t.Context(), b), modelbudget.Coordinator, "")
	result := a.RunContext(ctx, "写入 receipt.txt。成功后只返回 JSON 对象。", nil, nil)
	if !errors.Is(result.Error, protocol.ErrIncompleteResponse) {
		t.Fatal(result)
	}
	original, err := os.ReadFile(path)
	if err != nil || string(original) != "READY 9007199254740993\n" {
		t.Fatal(err, string(original))
	}
	store := session.New(dir)
	saved := store.Current()
	saved.CaptureContext(a.deps.ctxMgr.Snapshot(), 0, 0, nil)
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}
	restore := func(t *testing.T) (*Agent, *deliveryModel) {
		t.Helper()
		next, model := agent()
		loaded, err := session.New(dir).LoadLazy(store.CurrentID())
		if err != nil {
			t.Fatal(err)
		}
		next.deps.ctxMgr.Restore(loaded.ContextSnapshot())
		next.deps.ctxMgr.SetRole(types.MessageActor{RoleIdentity: role, RunID: "retry"}, nil)
		return next, model
	}
	for input, mode := range map[string]RecoveryMode{"只补回执": ReceiptOnly, "continue": ResumeWork} {
		t.Run(input, func(t *testing.T) {
			next, model := restore(t)
			const answer = `{"id":9007199254740993}`
			model.scripts = [][]types.StreamToken{{{Content: "```json\n" + answer + "\n```"}}}
			ctx := t.Context()
			if mode == ResumeWork {
				b, _ := modelbudget.New(1)
				ctx = modelbudget.WithRole(modelbudget.WithBudget(ctx, b), modelbudget.Coordinator, "")
			}
			ctx = WithDeliveryOptions(ctx, DeliveryOptions{Recovery: mode, Format: JSONAnswer})
			var got protocol.DeliverySummary
			res := next.RunContext(ctx, input, nil, func(e protocol.StepEvent) {
				if e.Action == protocol.StepActionRunSummary {
					got = e.Summary.Delivery
				}
			})
			if res.Error != nil || res.FinalOutput != answer || model.calls != 1 || model.toolCounts[0] != 0 || !messagesContain(model.messages, recoveryPrompt) || !messagesContain(model.messages, "receipt.txt") {
				t.Fatalf("result=%+v tools=%v recovery=%+v", res, model.toolCounts, got)
			}
			if got != (protocol.DeliverySummary{Finalized: true, AnswerAvailable: true, Reserved: true, Recovery: true}) {
				t.Fatal(got)
			}
			snap := next.deps.ctxMgr.Snapshot()
			if messagesContain(snap.Messages, recoveryPrompt) || resolveDelivery(ctx, snap, nil, DeliveryOptions{}).active() {
				t.Fatal("recovery persisted after delivery")
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != string(original) {
				t.Fatal(err, string(data))
			}
		})
	}
	t.Run("changed file needs validation", func(t *testing.T) {
		if err := os.WriteFile(path, []byte("EXTERNALLY CHANGED\n"), 0600); err != nil {
			t.Fatal(err)
		}
		next, model := restore(t)
		model.scripts = [][]types.StreamToken{
			{{ToolCallDelta: &types.ToolCallDelta{ID: "check", Name: "read", Arguments: `{"path":"receipt.txt"}`}}},
			{{Content: `{"ready":false}`}},
		}
		res := next.RunContext(WithDeliveryOptions(t.Context(), DeliveryOptions{Recovery: ResumeWork}), "继续", nil, nil)
		if res.Error != nil || model.toolCounts[0] == 0 || model.calls != 2 || !messagesContain(model.messages, "EXTERNALLY CHANGED") || messagesContain(model.messages, recoveryPrompt) || next.run.delivery.ChangedToolCalls != 0 {
			t.Fatalf("result=%+v tools=%v", res, model.toolCounts)
		}
	})
	t.Run("receipt after another interrupted recovery", func(t *testing.T) {
		next, model := restore(t)
		read := types.StreamToken{ToolCallDelta: &types.ToolCallDelta{ID: "check", Name: "read", Arguments: `{"path":"receipt.txt"}`}}
		model.scripts = [][]types.StreamToken{{read}, {read}}
		b, _ := modelbudget.New(2)
		ctx := modelbudget.WithRole(modelbudget.WithBudget(t.Context(), b), modelbudget.Coordinator, "")
		result := next.RunContext(WithDeliveryOptions(ctx, DeliveryOptions{Recovery: ResumeWork}), "继续", nil, nil)
		if !errors.Is(result.Error, protocol.ErrIncompleteResponse) || model.calls != 2 {
			t.Fatal(result)
		}
		retryStore := session.New(dir)
		retry, err := retryStore.LoadLazy(store.CurrentID())
		if err != nil {
			t.Fatal(err)
		}
		retry.CaptureContext(next.deps.ctxMgr.Snapshot(), 0, 0, nil)
		if err := retryStore.Save(retry); err != nil {
			t.Fatal(err)
		}
		final, m := restore(t)
		final.deps.ctxMgr.SetRole(types.MessageActor{RoleIdentity: role, RunID: "receipt"}, nil)
		const answer = `{"id":9007199254740993}`
		m.scripts = [][]types.StreamToken{{{Content: "```json\n" + answer + "\n```"}}}
		res := final.RunContext(WithDeliveryOptions(t.Context(), DeliveryOptions{Recovery: ReceiptOnly, Format: JSONAnswer}), "只补回执", nil, nil)
		if res.Error != nil || res.FinalOutput != answer || m.calls != 1 || m.toolCounts[0] != 0 || !messagesContain(m.messages, recoveryPrompt) {
			t.Fatalf("result=%+v tools=%v", res, m.toolCounts)
		}
	})
}

func TestDeliveryRecoveryRequiresUnansweredPair(t *testing.T) {
	user := types.Message{Role: "user", Source: "user", Content: "return only JSON"}
	call := types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "one", Function: types.FunctionCall{Name: "write"}}}}
	result := types.Message{Role: "tool", ToolCallID: "one", Content: "saved"}
	marker := types.Message{Role: "user", Source: types.MessageSourceHint, Content: interruptedMarker}
	valid := contextmgr.ManagerSnapshot{Messages: []types.Message{user, call, result, marker}}
	for _, mode := range []RecoveryMode{"", FreshRequest, "unknown", ResumeWork, ReceiptOnly} {
		opts := DeliveryOptions{Recovery: mode}
		got := resolveDelivery(t.Context(), valid, nil, opts)
		if mode == ResumeWork || mode == ReceiptOnly {
			if got.mode != mode {
				t.Fatal(got)
			}
		} else if got.active() {
			t.Fatal(got)
		}
	}
	explicit := DeliveryOptions{Recovery: ReceiptOnly}
	otherRole := valid
	otherRole.ContextRole.ID = "other"
	ctx := protocol.WithCoordination(t.Context(), protocol.Coordination{Notification: true})
	if resolveDelivery(t.Context(), otherRole, nil, explicit).active() || resolveDelivery(ctx, valid, nil, explicit).active() || resolveDelivery(t.Context(), valid, []types.MessageImage{{}}, explicit).active() {
		t.Fatal("recovery crossed a role, notification or attachment boundary")
	}
	foreignMarker := marker
	foreignMarker.Actor.RunID = "other"
	for _, history := range [][]types.Message{
		{user, call, result, foreignMarker},
		{user, call}, {user, result}, {user, call, result, {Role: "assistant", Content: "done"}},
		{user, call, {Role: "tool", ToolCallID: "wrong"}}, {user, call, {Role: "tool", ToolCallID: "one", Source: core.DeferredOutputSource}},
		{user, call, result, {Role: "user", Source: types.MessageSourceRuntimeEvent, Content: "notice"}},
		{user, call, result, call, {Role: "tool", ToolCallID: "one", Actor: types.MessageActor{RunID: "wrong"}}},
	} {
		if _, ok := unansweredToolTurn(history, types.RoleIdentity{}); ok {
			t.Fatal("invalid history accepted")
		}
	}
}

func TestDeliveryDoesNotInterpretConversation(t *testing.T) {
	const fenced = "```json\n[1]\n```"
	for _, input := range []string{"继续推进。", "只补回执", "continue", "receipt only", "只返回 JSON", "Return only JSON"} {
		t.Run(input, func(t *testing.T) {
			a := newTestAgent()
			a.deps.toolRegistry.Register(&deliveryTool{})
			a.deps.ctxMgr.Restore(contextmgr.ManagerSnapshot{Messages: []types.Message{
				{Role: "user", Source: "user", Content: "Return only JSON"},
				{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "one", Function: types.FunctionCall{Name: "inspect", Arguments: "{}"}}}},
				{Role: "tool", ToolCallID: "one", Content: "result"},
			}})
			m := &deliveryModel{}
			m.scripts = [][]types.StreamToken{{{Content: fenced}}}
			a.deps.llmClient = m
			res := a.RunContext(t.Context(), input, nil, nil)
			if res.Error != nil || res.FinalOutput != fenced || m.calls != 1 || m.toolCounts[0] == 0 || messagesContain(m.messages, recoveryPrompt) {
				t.Fatalf("result=%+v tools=%v", res, m.toolCounts)
			}
		})
	}
}

func TestExplicitAnswerFormat(t *testing.T) {
	const raw = "```json\n[9007199254740993]\n```"
	for _, tc := range []struct {
		format             AnswerFormat
		input, reply, want string
	}{
		{JSONAnswer, "give the list", raw, "[9007199254740993]"},
		{JSONAnswer, "give the list", raw + " caveat", raw + " caveat"},
		{VerbatimAnswer, "return only json", raw, raw},
	} {
		a := newTestAgent()
		m := &deliveryModel{}
		m.scripts = [][]types.StreamToken{{{Content: tc.reply}}}
		a.deps.llmClient = m
		got := a.RunContext(WithDeliveryOptions(t.Context(), DeliveryOptions{Format: tc.format}), tc.input, nil, nil)
		if got.Error != nil || got.FinalOutput != tc.want {
			t.Fatalf("%+v: %+v", tc, got)
		}
	}
}

func TestExplicitRunOptionsAreScoped(t *testing.T) {
	const raw = "```json\n[1]\n```"
	a := newTestAgent()
	m := &deliveryModel{}
	m.scripts = [][]types.StreamToken{{{Content: raw}}, {{Content: raw}}}
	a.deps.llmClient = m
	reviews := 0
	opts := RunOptions{ReviewGoal: func(d GoalDecision) string { reviews++; return "" }, Delivery: DeliveryOptions{Format: JSONAnswer}}
	first := a.RunWithOptions(t.Context(), "list", nil, nil, opts)
	second := a.RunContext(t.Context(), "list", nil, nil)
	if first.Error != nil || second.Error != nil || first.FinalOutput != "[1]" || second.FinalOutput != raw || reviews != 1 {
		t.Fatal(first, second, reviews)
	}
}

func TestExplicitDeliveryInheritsOnlyUnsetPreferences(t *testing.T) {
	ctx := WithDeliveryOptions(t.Context(), DeliveryOptions{Format: VerbatimAnswer, Recovery: FreshRequest})
	before := contextmgr.ManagerSnapshot{Messages: []types.Message{
		{Role: "user", Source: "user", Content: "list"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "one", Function: types.FunctionCall{Name: "read"}}}},
		{Role: "tool", ToolCallID: "one", Content: "data"},
	}}
	for _, tc := range []struct {
		options DeliveryOptions
		format  AnswerFormat
		mode    RecoveryMode
	}{
		{DeliveryOptions{Format: JSONAnswer}, JSONAnswer, ""},
		{DeliveryOptions{Recovery: ReceiptOnly}, VerbatimAnswer, ReceiptOnly},
		{DeliveryOptions{}, VerbatimAnswer, ""},
	} {
		got := resolveDelivery(ctx, before, nil, tc.options)
		if got.format != tc.format || got.mode != tc.mode {
			t.Errorf("options %+v resolved to %+v", tc.options, got)
		}
	}
}

func TestRecoveryGuidanceFollowsAvailableTools(t *testing.T) {
	for _, tc := range []struct {
		name         string
		submit, last bool
		mode         RecoveryMode
	}{
		{"inspect only", false, false, ResumeWork},
		{"delegation available", true, false, ResumeWork},
		{"receipt", true, false, ReceiptOnly},
		{"reserved delivery", true, true, ResumeWork},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAgent()
			a.deps.toolRegistry.Register(&deliveryTool{})
			if tc.submit {
				a.deps.toolRegistry.Register(tasktool.NewSubmitTool())
			}
			a.deps.ctxMgr.Restore(contextmgr.ManagerSnapshot{Messages: []types.Message{
				{Role: "user", Source: "user", Content: "inspect"},
				{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "one", Function: types.FunctionCall{Name: "inspect", Arguments: "{}"}}}},
				{Role: "tool", ToolCallID: "one", Content: "saved"},
			}})
			ctx := superAgentContext(t.Context())
			if tc.last {
				b, _ := modelbudget.New(1)
				ctx = modelbudget.WithRole(modelbudget.WithBudget(ctx, b), modelbudget.Coordinator, "")
			}
			m := &deliveryModel{}
			m.scripts = [][]types.StreamToken{{{Content: "done"}}}
			a.deps.llmClient = m
			got := a.RunContext(WithDeliveryOptions(ctx, DeliveryOptions{Recovery: tc.mode}), "finish", nil, nil)
			final := tc.last || tc.mode == ReceiptOnly
			if got.Error != nil || m.calls != 1 || (m.toolCounts[0] == 0) != final || !messagesContain(m.messages, recoveryPrompt) {
				t.Fatalf("result=%+v tools=%v", got, m.toolCounts)
			}
			if messagesContain(m.messages, "Check existing tasks before delegating again") != (tc.submit && !final) {
				t.Fatal("delegation guidance does not match available tools")
			}
			if messagesContain(m.messages, deliveryPrompt) != final || messagesContain(m.messages, "Do not replay side effects") == final {
				t.Fatal("recovery instructions do not match delivery mode")
			}
		})
	}
}

func TestExplicitCallbackFormatSkipsOriginalRequest(t *testing.T) {
	ctx := protocol.WithCoordination(t.Context(), protocol.Coordination{Notification: true, GroupID: "plan"})
	snap := contextmgr.ManagerSnapshot{Transcript: []types.Message{
		{Role: "user", Source: "user", Actor: types.MessageActor{RunID: "plan"}, Content: "return only JSON"},
	}}
	const fenced = "```json\n[1]\n```"
	for _, format := range []AnswerFormat{VerbatimAnswer, JSONAnswer} {
		var a Agent
		a.run.recovery = resolveDelivery(ctx, snap, nil, DeliveryOptions{Format: format})
		want := fenced
		if format == JSONAnswer {
			want = "[1]"
		}
		if a.run.recovery.active() || a.deliveryText(fenced) != want {
			t.Fatalf("explicit callback format: %+v", a.run.recovery)
		}
	}
}
