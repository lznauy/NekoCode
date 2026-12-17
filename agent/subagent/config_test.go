package subagent

import (
	"encoding/json"
	"nekocode/extension/roles"
	"nekocode/provider/types"
	"nekocode/tools"

	"strings"
	"testing"
)

func TestCoreContractIncludedForEveryProfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	profiles := append(roles.Discover(t.TempDir()).Profiles, Profile{Name: "plugin/review", SystemPrompt: "Review carefully."})
	for _, p := range profiles {
		got := buildSystemPrompt(RunConfig{Profile: p})
		for _, want := range []string{"通用子 Agent", "实际可见工具是权限边界", "最终消息", "Completion protocol", p.SystemPrompt} {
			if !strings.Contains(got, want) {
				t.Fatalf("%s missing %q", p.Name, want)
			}
		}
		if strings.Count(got, workerPrompt) != 1 {
			t.Fatalf("duplicate core contract: %s", p.Name)
		}
	}
}

func TestProfileStepLimit(t *testing.T) {
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "one", Name: "inspect", Arguments: `{}`}}},
		{{Content: "still investigating"}},
		{{Content: "not submitted"}},
		{{Content: "still incomplete"}},
	}}
	inspect := &countingTool{name: "inspect"}
	engine := New(Config{LLM: llm, Tools: tools.New(inspect)})
	result, err := engine.Run(t.Context(), RunConfig{Prompt: "Inspect", Profile: Profile{Name: "bounded", Tools: []string{"inspect"}, MaxSteps: 1}})
	if err != nil || result.Status != StatusPartial || llm.calls != 2+maxCompletionProtocolRetries || inspect.calls != 1 || !strings.Contains(result.Content, "still incomplete") {
		t.Fatalf("step limit result=%+v err=%v calls=%d", result, err, llm.calls)
	}
	for _, limit := range []int{-1, roles.MaxSteps + 1} {
		if _, err := (&Engine{}).Run(t.Context(), RunConfig{Profile: Profile{MaxSteps: limit}}); err == nil {
			t.Fatalf("accepted %d", limit)
		}
	}
}

func TestProfileAcceptsRaisedStepLimit(t *testing.T) {
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "result", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"done"}`}}},
	}}
	engine := New(Config{LLM: llm, Tools: tools.New()})
	result, err := engine.Run(t.Context(), RunConfig{Prompt: "Inspect", Profile: Profile{Name: "extended", MaxSteps: roles.DefaultMaxSteps + 1}})
	if err != nil || result.Status != StatusCompleted {
		t.Fatalf("raised step limit result=%+v err=%v", result, err)
	}
}

func TestStepLimitAllowsFinalStructuredResult(t *testing.T) {
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "one", Name: "inspect", Arguments: `{}`}}},
		{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "result", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"completed evidence","verification_checks":[{"name":"test","status":"not_run","evidence":"inspection output"}]}`}}},
	}}
	inspect := &countingTool{name: "inspect"}
	engine := New(Config{LLM: llm, Tools: tools.New(inspect)})
	result, err := engine.Run(t.Context(), RunConfig{Prompt: "Inspect", Profile: Profile{Name: "bounded", Tools: []string{"inspect"}, MaxSteps: 1}})
	if err != nil || result.Status != StatusCompleted || result.Handoff == nil || result.Handoff.Summary != "completed evidence" {
		t.Fatalf("step limit result=%+v err=%v", result, err)
	}
	if llm.calls != 2 || inspect.calls != 1 {
		t.Fatalf("LLM calls=%d tool calls=%d", llm.calls, inspect.calls)
	}
	if len(llm.tools[1]) != 1 || !toolDefsContain(llm.tools[1], submitResultToolName) {
		t.Fatalf("finalization tools = %+v, want only submit_result", llm.tools[1])
	}
}

func TestNavigationToolsReachBuiltinModelsWithoutExpandingCustomProfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	profiles := append(roles.Discover(t.TempDir()).Profiles, Profile{Name: "custom/narrow", Tools: []string{"read"}})
	for _, profile := range profiles {
		if profile.Name == roles.ExecutorID {
			continue
		} // The Super host supplies its runtime tools.
		t.Run(profile.Name, func(t *testing.T) {
			navigation := []string{"index", "tree", "diff", "lsp_definition", "lsp_references", "lsp_hover", "lsp_diagnostics"}
			registry := tools.New()
			root := t.TempDir()
			registry.Workspace().Configure(root, nil)
			treeArgs, _ := json.Marshal(map[string]any{"path": root})
			counters := make(map[string]*countingTool)
			for _, name := range append(navigation, "read", "write", "shell") {
				counters[name] = &countingTool{name: name}
				registry.Register(counters[name])
			}
			llm := &scriptedLLM{scripts: [][]types.StreamToken{
				{
					{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "navigate", Name: "index", Arguments: `{"query":"symbol:Target"}`}},
					{ToolCallDelta: &types.ToolCallDelta{Index: 1, ID: "inspect-tree", Name: "tree", Arguments: string(treeArgs)}},
					{ToolCallDelta: &types.ToolCallDelta{Index: 2, ID: "compare", Name: "diff", Arguments: `{"old":"before","new":"after"}`}},
				},
				{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "done", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"done"}`}}},
			}}
			result, err := New(Config{LLM: llm, Tools: registry}).Run(t.Context(), RunConfig{Profile: profile, Prompt: "Locate the target symbol."})
			if err != nil || result.Status != StatusCompleted {
				t.Fatalf("navigation run failed: %+v %v", result, err)
			}
			custom := profile.Name == "custom/narrow"
			for _, name := range navigation {
				if got := toolDefsContain(llm.tools[0], name); got == custom {
					t.Errorf("profile %s exposes %s=%v", profile.Name, name, got)
				}
			}
			wantCalls := 1
			if custom {
				wantCalls = 0
			}
			for _, name := range []string{"index", "tree", "diff"} {
				if counters[name].calls != wantCalls {
					t.Fatalf("profile executed %s %d times, want %d", name, counters[name].calls, wantCalls)
				}
			}
			if profile.Name == "builtin/explore" && (toolDefsContain(llm.tools[0], "write") || toolDefsContain(llm.tools[0], "shell")) {
				t.Fatal("read-only exploration gained mutation tools")
			}
		})
	}
}

func TestTokenLimitStopsBeforeFinalHandoff(t *testing.T) {
	n := 100000
	llm := &scriptedLLM{scripts: [][]types.StreamToken{{{ToolCallDelta: &types.ToolCallDelta{ID: "one", Name: "inspect", Arguments: "{}"}, Usage: &types.StreamUsage{PromptTokens: 100001, CompletionTokens: 1}}}}}
	inspect := &countingTool{name: "inspect"}
	e := New(Config{LLM: llm, Tools: tools.New(inspect)})
	r, err := e.Run(t.Context(), RunConfig{Prompt: "Inspect", Profile: Profile{Name: "bounded", Tools: []string{"inspect"}, MaxSteps: 1, MaxTokens: &n}})
	if err != nil || r.Status != StatusPartial || r.Summary.StopReason != "token_limit" || r.Summary.TokenBudget.Overage != 2 || llm.calls != 1 || !strings.Contains(r.Content, "step_limit handoff") {
		t.Fatalf("result=%+v err=%v calls=%d", r, err, llm.calls)
	}
}

func TestLeanWorkerPromptKeepsAuthorityAndCompletion(t *testing.T) {
	cfg := RunConfig{Profile: Profile{SystemPrompt: "role rule"}, ProjectInstructions: "project rule", Prompt: "private task"}
	lean := buildSystemPrompt(cfg)
	if strings.Contains(lean, cfg.Prompt) {
		t.Fatal("lean worker prefix was duplicated or included task data")
	}
	for _, required := range []string{"实际可见工具是权限边界", "workspace_base", "verification_checks", cfg.ProjectInstructions, cfg.Profile.SystemPrompt, submitResultToolName} {
		if strings.Count(lean, required) != 1 {
			t.Fatalf("missing or duplicated %q", required)
		}
	}
}

func TestReviewPreservesAssignmentWithoutSearchOrReasoningHints(t *testing.T) {
	cfg := RunConfig{Prompt: "解释 QueueSlot 的调度逻辑", Profile: Profile{Tools: []string{"glob"}}}
	system, assignment := buildSystemPrompt(cfg), buildTaskPrompt(cfg)
	cfg.ReviewOnly = true
	if buildSystemPrompt(cfg) != system || buildTaskPrompt(cfg) != assignment || !strings.HasSuffix(assignment, "[Current delegated task]\n"+cfg.Prompt) {
		t.Fatalf("unexpected review prompt %q", buildTaskPrompt(cfg))
	}
}
