package subagent

import (
	"context"
	"errors"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/prompt"
	"nekocode/internal/calllog"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/core"
)

func TestBuildTaskPromptKeepsHandoffOutOfSystemRole(t *testing.T) {
	cfg := RunConfig{
		Profile: Profile{
			Name:         "coder",
			SystemPrompt: "base prompt",
		},
		Prompt:              "current task",
		Handoff:             "prior findings",
		SkillContents:       []string{"<skill_content name=\"check\">review workflow</skill_content>"},
		ProjectInstructions: "\n\nProject instructions from NEKOCODE.md: use project conventions",
	}

	system := buildSystemPrompt(cfg)
	if !strings.Contains(system, cfg.ProjectInstructions) {
		t.Fatal("delegated agent lost project instructions")
	}
	if strings.Contains(system, "prior findings") || strings.Contains(system, "current task") {
		t.Fatalf("task evidence leaked into system prompt: %q", system)
	}
	if strings.Contains(system, "review workflow") {
		t.Fatalf("task skill was promoted to system authority: %q", system)
	}
	workflow := buildSkillWorkflow(cfg)
	for _, want := range []string{"Task-scoped skills", "review workflow"} {
		if !strings.Contains(workflow, want) {
			t.Fatalf("workflow = %q, want %q", workflow, want)
		}
	}
	got := buildTaskPrompt(cfg)
	for _, want := range []string{"unverified evidence", "prior findings", "[Current delegated task]", "current task"} {
		if !strings.Contains(got, want) {
			t.Fatalf("task prompt = %q, want %q", got, want)
		}
	}
	if strings.Contains(system, "<cwd>") {
		t.Fatalf("volatile cwd leaked into stable system prompt: %q", system)
	}
}

func TestContextManagerRefreshesSandboxAtBuildTime(t *testing.T) {
	root := "/repo"
	cfg := RunConfig{
		Profile: Profile{
			Name:         "coder",
			SystemPrompt: "base prompt",
		},
		Environment: func() prompt.Environment {
			return prompt.Environment{
				Cwd: root, Roots: []prompt.Root{{Path: root, Access: "read-write"}},
			}
		},
	}

	e := &Engine{}
	mgr := e.newContextManager(cfg)
	first := mgr.BuildRequest(ctxmgr.ModelRequest{})
	if !messagesContainText(first, "<environment_context>") || !messagesContainText(first, `<root access="read-write">/repo</root>`) {
		t.Fatalf("first context missing environment block: %+v", first)
	}
	root = "/approved"
	second := mgr.BuildRequest(ctxmgr.ModelRequest{})
	if !messagesContainText(second, `<root access="read-write">/repo</root>`) || !messagesContainText(second, `<root access="read-write">/approved</root>`) {
		t.Fatalf("environment block did not refresh: %+v", second)
	}
	for i := range first {
		if first[i].Role != second[i].Role || first[i].Content != second[i].Content {
			t.Fatalf("environment refresh rewrote request prefix at %d: first=%+v second=%+v", i, first[i], second[i])
		}
	}
	if strings.Contains(mgr.Snapshot().SystemPrompt, "<environment_context>") {
		t.Fatal("subagent environment leaked into snapshot")
	}
}

func TestBuildSystemPromptNilWorkspace(t *testing.T) {
	cfg := RunConfig{
		Profile: Profile{Name: "coder", SystemPrompt: "base prompt"},
	}
	got := buildSystemPrompt(cfg)
	if strings.Contains(got, "<environment_context>") {
		t.Fatalf("nil workspace should not inject environment block: %q", got)
	}
}

func messagesContainText(msgs []types.Message, text string) bool {
	for _, msg := range msgs {
		if strings.Contains(msg.Content, text) {
			return true
		}
	}
	return false
}

func TestReasonEmitsOnlyNonEmptyMessages(t *testing.T) {
	for _, tc := range []struct {
		name, text, reasoning string
	}{
		{name: "tool_only"},
		{name: "reasoning_and_tool", reasoning: "thinking"},
		{name: "text_and_tool", text: "progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			llm := &scriptedLLM{scripts: [][]types.StreamToken{{
				{Content: tc.text, ReasoningContent: tc.reasoning},
				{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "tool", Name: submitResultToolName, Arguments: "{}"}},
			}}}
			engine := New(Config{LLM: llm, Tools: tools.New()})
			var messages []string
			var reasoning string
			cfg := RunConfig{
				Profile:     Profile{Name: "test", SystemPrompt: "test"},
				OnMessage:   func(text string) { messages = append(messages, text) },
				OnReasoning: func(text string) { reasoning += text },
			}
			run := engineRun{engine: engine, cfg: cfg, ctxMgr: engine.newContextManager(cfg), state: newRunState()}
			result, err := run.reason(t.Context(), run.reportOptions())
			if err != nil {
				t.Fatal(err)
			}
			calls, text := result.ToolCalls, result.Text
			if len(calls) != 1 || text != tc.text || reasoning != tc.reasoning {
				t.Fatalf("calls=%v text=%q reasoning=%q", calls, text, reasoning)
			}
			if tc.text == "" {
				if len(messages) != 0 {
					t.Fatalf("empty response emitted messages: %#v", messages)
				}
			} else if len(messages) != 1 || messages[0] != tc.text {
				t.Fatalf("messages=%#v", messages)
			}
		})
	}
}

func TestSubagentWorkflowCannotBypassRequestBudget(t *testing.T) {
	llm := &scriptedLLM{}
	engine := New(Config{LLM: llm, Tools: tools.New()})
	cfg := RunConfig{ContextWindow: 10000, SkillContents: []string{strings.Repeat("x", 50000)}}
	run := engineRun{engine: engine, cfg: cfg, ctxMgr: engine.newContextManager(cfg), state: newRunState()}
	_, err := run.reason(t.Context(), run.reportOptions())
	var budget *ctxmgr.RequestBudgetError
	if !errors.As(err, &budget) || llm.calls != 0 {
		t.Fatalf("workflow bypassed budget: %v calls=%d", err, llm.calls)
	}
}

func TestSubagentPartialResultRetainsBudgetError(t *testing.T) {
	llm := &scriptedLLM{}
	engine := New(Config{LLM: llm, Tools: tools.New()})
	cfg := RunConfig{ContextWindow: 4000, SkillContents: []string{strings.Repeat("x", 50000)}}
	state := newRunState()
	state.lastText = "partial findings"
	run := &engineRun{
		engine: engine, ctx: context.Background(), cfg: cfg,
		ctxMgr: ctxmgr.New(ctxmgr.Config{ContextWindow: 4000}), state: state,
		log: func(string, ...any) {}, phase: func(string) {},
	}
	if !run.stepOnce() {
		t.Fatal("budget failure must stop the run")
	}
	result, err := run.finish()
	var budget *ctxmgr.RequestBudgetError
	if !errors.As(err, &budget) || llm.calls != 0 {
		t.Fatalf("budget failure was hidden: %v calls=%d", err, llm.calls)
	}
	if result == nil || result.Status != StatusPartial || result.Content != state.lastText {
		t.Fatalf("partial findings were lost: %+v", result)
	}
}

type limitedSummaryLLM struct{ scriptedLLM }

func (*limitedSummaryLLM) GetMaxTokens() int { return 3000 }

func TestSubagentKeepsCompactionModelWindow(t *testing.T) {
	summary := &limitedSummaryLLM{}
	engine := New(Config{LLM: &scriptedLLM{}, CompactionModel: summary, Tools: tools.New()})
	mgr := engine.newContextManager(RunConfig{ContextWindow: 128000, CompactionWindow: 2000})
	for range 5 {
		mgr.Add("user", strings.Repeat("earlier evidence ", 1000))
		mgr.Add("assistant", "Earlier analysis.")
	}
	mgr.Add("user", "Continue the task.")
	_, err := mgr.Summarize(t.Context())
	var budget *ctxmgr.RequestBudgetError
	if !errors.As(err, &budget) || budget.Output != 3000 || summary.calls != 0 {
		t.Fatalf("compaction used work-model window: calls=%d err=%v", summary.calls, err)
	}
}

type scopeObserverTool struct {
	testProxyTool
	session, call string
}

func (t *scopeObserverTool) Execute(ctx context.Context, _ map[string]any) (core.ToolOutput, error) {
	t.session = calllog.SessionFromContext(ctx)
	t.call = core.ToolCallIDFromContext(ctx)
	return core.ToolOutput{Text: "scope observed"}, nil
}

func TestTaskToolModelsKeepParentLogScopeWithDifferentWorkspaceIdentity(t *testing.T) {
	inspect := &scopeObserverTool{testProxyTool: testProxyTool{name: "inspect"}}
	registry := tools.New(inspect)
	registry.Workspace().SetSession("bare-task-workspace-id")
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "inspect-call", Name: "inspect", Arguments: `{}`}}}, completionScript(),
	}}
	_, err := New(Config{LLM: model, Tools: registry}).Run(t.Context(), RunConfig{
		SessionID: "parent-session", SubagentID: "bare-task-workspace-id", Profile: Profile{Name: "general", Tools: []string{"inspect"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if inspect.session != "parent-session" || inspect.call != "inspect-call" {
		t.Fatalf("scope=%q call=%q", inspect.session, inspect.call)
	}
}
