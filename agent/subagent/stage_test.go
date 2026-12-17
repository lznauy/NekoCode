package subagent

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	modelbudget "nekocode/agent/budget"
	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/internal/llmstream"
	"nekocode/protocol"
	"nekocode/provider/types"
	tools "nekocode/tools"
)

func stageHandoff() []types.StreamToken {
	args := handoffArgs()
	args["outcome"], args["next_action"] = "continue", "validate the remaining call site"
	args["unfinished"] = []any{"continue call-site validation; stop after one reachable reproduction or report blocked"}
	raw, _ := json.Marshal(args)
	return []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "handoff", Name: submitResultToolName, Arguments: string(raw)}}}
}
func TestStagePersistsPartialThenResumesOriginalContext(t *testing.T) {
	var snapshot ctxmgr.ManagerSnapshot
	var saved string
	worker := New(Config{LLM: &scriptedLLM{scripts: [][]types.StreamToken{{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "inspect", Name: "inspect", Arguments: `{}`}}}, stageHandoff()}}, Tools: tools.New(&countingTool{name: "inspect"})})
	cfg := RunConfig{SubagentID: "same-task", AttemptID: "attempt-1", Prompt: "review full scope", Profile: Profile{Name: "executor", Tools: []string{"inspect"}, MaxSteps: 1}, SaveContext: func(s ctxmgr.ManagerSnapshot, status, _ string, _ AttemptUsage) error {
		snapshot = s
		saved = status
		return nil
	}}
	result, err := worker.Run(t.Context(), cfg)
	if err != nil || result.Status != StatusPartial || result.Summary.StopReason != "step_limit" || saved != "partial" || result.Handoff == nil {
		t.Fatalf("%+v %v saved=%s", result, err, saved)
	}
	cfg.ResumeContext = &snapshot
	cfg.AttemptID = "attempt-2"
	cfg.Prompt = "validate only remaining call site"
	args := handoffArgs()
	raw, _ := json.Marshal(args)
	resumed := New(Config{LLM: &scriptedLLM{scripts: [][]types.StreamToken{{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "final", Name: submitResultToolName, Arguments: string(raw)}}}}}, Tools: tools.New(&countingTool{name: "inspect"})})
	result, err = resumed.Run(t.Context(), cfg)
	if err != nil || result.Status != StatusCompleted || saved != "completed" {
		t.Fatalf("resume: %+v %v", result, err)
	}
	data, _ := json.Marshal(snapshot)
	if !strings.Contains(string(data), "inspect") || !strings.Contains(string(data), "call-site") {
		t.Fatal("original tool/evidence context was lost")
	}
}
func TestStepLimitAllowsRejectedStageHandoffToBeCorrected(t *testing.T) {
	inspect := &countingTool{name: "inspect"}
	args := handoffArgs()
	args["evidence_ids"] = []string{"3053608461"}
	invalid, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "inspect", Name: "inspect", Arguments: "{}"}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "rejected", Name: submitResultToolName, Arguments: string(invalid)}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "corrected", Name: submitResultToolName, Arguments: `{"evidence_ids":[]}`}}},
	}}
	worker := New(Config{LLM: llm, Tools: tools.New(inspect)})
	result, err := worker.Run(t.Context(), RunConfig{ForegroundInterval: DefaultForegroundInterval, Prompt: "review", Profile: Profile{Name: "executor", Tools: []string{"inspect"}, MaxSteps: 1}})
	if err != nil || result.Handoff == nil || result.Summary.StopReason != "step_limit" || llm.calls != 3 || inspect.calls != 1 {
		t.Fatalf("correction after step limit: %+v calls=%d inspections=%d err=%v", result, llm.calls, inspect.calls, err)
	}
}

func TestRejectedAdmissionOnlyRetriesAsHandoff(t *testing.T) {
	for reason, cause := range map[string]error{
		"shared_budget": modelbudget.ErrExhausted,
		"token_limit":   modelbudget.ErrTokenLimit,
		"context_limit": &ctxmgr.RequestBudgetError{Window: 10, Tools: 11},
	} {
		t.Run(reason, func(t *testing.T) {
			model := &scriptedLLM{scripts: [][]types.StreamToken{stageHandoff()}}
			engine := New(Config{LLM: model, Tools: tools.New(&countingTool{name: "inspect"})})
			cfg := RunConfig{Profile: Profile{Tools: []string{"inspect"}}, guard: newRunGuard()}
			r := newTestRun(t, engine, cfg)
			r.step = 2
			if r.handleReasonError(r.ctx, cause) || r.step != 1 || r.handoffPhase != handoffFinalizing {
				t.Fatalf("rejected admission reopened work: step=%d phase=%d err=%v", r.step, r.handoffPhase, r.err)
			}
			if !r.stepOnce() || model.calls != 1 || len(model.tools[0]) != 1 || !toolDefsContain(model.tools[0], submitResultToolName) {
				t.Fatalf("expected only submit_result, calls=%d tools=%v", model.calls, model.tools)
			}
			result, err := r.finish()
			if err != nil || result.Handoff == nil || result.Summary.StepCount != 2 || result.Summary.StopReason != reason {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}

func TestRecoveryCannotHideEvidenceFailure(t *testing.T) {
	for _, cause := range []error{modelbudget.ErrExhausted, modelbudget.ErrTokenLimit, &ctxmgr.RequestBudgetError{}, llmstream.ErrToolArguments} {
		r := engineRun{ctx: t.Context(), step: 2, state: newRunState(), ctxMgr: ctxmgr.New(ctxmgr.Config{}),
			handoffPhase: handoffCorrecting, log: func(string, ...any) {}}
		r.state.lastText = "findings"
		failure := protocol.MarkEvidenceIncomplete(errors.New("save failed"))
		if !r.handleReasonError(r.ctx, errors.Join(cause, failure)) {
			t.Fatalf("retried %v despite persistence failure", cause)
		}
		result, err := r.finish()
		if !errors.Is(err, failure) || result.Summary.StopReason != "execution_error" || result.Content != "findings" {
			t.Fatalf("cause=%v result=%+v err=%v", cause, result, err)
		}
	}
}

func TestSharedExhaustionAllowsWorkerHandoff(t *testing.T) {
	b, _ := modelbudget.New(20)
	ctx := modelbudget.WithBudget(t.Context(), b)
	for b.Snapshot().WorkRemaining > 0 {
		if err := modelbudget.Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	worker := New(Config{LLM: &scriptedLLM{scripts: [][]types.StreamToken{stageHandoff()}}, Tools: tools.New()})
	result, err := worker.Run(ctx, RunConfig{SubagentID: "task", AttemptID: "attempt", Profile: Profile{Name: "executor"}, Prompt: "review"})
	if err != nil || result.Status != StatusPartial || result.Summary.StopReason != "shared_budget" || result.Handoff == nil {
		t.Fatalf("%+v %v", result, err)
	}
	if b.Snapshot().Admitted != 16 {
		t.Fatal(b.Snapshot())
	}
}

type largeSchemaTool struct{ *countingTool }

func (*largeSchemaTool) Description() string { return strings.Repeat("input description ", 2400) }

func TestTokenLimitCanStillFitHandoffWithoutOrdinarySchemas(t *testing.T) {
	limit := 30000
	tool := &largeSchemaTool{&countingTool{name: "inspect"}}
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "inspect", Name: "inspect", Arguments: "{}"}, Usage: &types.StreamUsage{PromptTokens: 23999, CompletionTokens: 1}}},
		stageHandoff(),
	}}
	worker := New(Config{LLM: llm, Tools: tools.New(tool)})
	budget, _ := modelbudget.New(20)
	result, err := worker.Run(modelbudget.WithBudget(t.Context(), budget), RunConfig{Prompt: "review", Profile: Profile{Name: "executor", Tools: []string{"inspect"}, MaxTokens: &limit}})
	if err != nil || result.Handoff == nil || result.Summary.StopReason != "token_limit" || result.Status != StatusPartial ||
		llm.calls != 2 || budget.Snapshot().Admitted != 2 || tool.calls != 1 || len(llm.tools[1]) != 1 || !toolDefsContain(llm.tools[1], submitResultToolName) {
		t.Fatalf("result=%+v err=%v calls=%d budget=%+v", result, err, llm.calls, budget.Snapshot())
	}
}

func TestMissingHandoffEscalatesOnlyAfterRepeatedMisses(t *testing.T) {
	progress := []types.StreamToken{{Content: "checking"}}
	inspect := []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: "inspect", Name: "inspect", Arguments: "{}"}}}
	for _, tc := range []struct {
		name              string
		steps, executions int
		scripts           [][]types.StreamToken
		ordinary          []bool
	}{
		{"repeated", 10, 0, [][]types.StreamToken{progress, progress, completionScript()}, []bool{true, true, false}},
		{"reset after work", 10, 1, [][]types.StreamToken{progress, inspect, progress, completionScript()}, []bool{true, true, true, true}},
		{"stage", 1, 1, [][]types.StreamToken{inspect, progress, completionScript()}, []bool{true, false, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &scriptedLLM{scripts: tc.scripts}
			tool := &countingTool{name: "inspect"}
			result, err := New(Config{LLM: model, Tools: tools.New(tool)}).Run(t.Context(), RunConfig{Prompt: "check", Profile: Profile{Name: "worker", Tools: []string{"inspect"}, MaxSteps: tc.steps}})
			if err != nil || result.Status != StatusCompleted || model.calls != len(tc.scripts) || tool.calls != tc.executions {
				t.Fatalf("result=%+v calls=%d err=%v", result, model.calls, err)
			}
			for i, ordinary := range tc.ordinary {
				if toolDefsContain(model.tools[i], "inspect") != ordinary || !toolDefsContain(model.tools[i], submitResultToolName) {
					t.Fatalf("turn %d tools=%v", i, model.tools[i])
				}
			}
			last := model.messages[model.calls-1]
			if strings.Contains(last[len(last)-1].Content, "next_action") == tc.ordinary[model.calls-1] {
				t.Fatal("unexpected recovery detail")
			}
		})
	}
}

func TestMissingFinalHandoffCannotBorrowCoordinatorBudget(t *testing.T) {
	b, _ := modelbudget.New(20)
	ctx := modelbudget.WithBudget(t.Context(), b)
	for b.Snapshot().WorkRemaining > 0 {
		if err := modelbudget.Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	before := b.Snapshot()
	model := &scriptedLLM{scripts: [][]types.StreamToken{{{Content: "unsubmitted facts"}}}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(ctx, RunConfig{SubagentID: "task", AttemptID: "attempt", Profile: Profile{Name: "executor"}, Prompt: "inspect"})
	after := b.Snapshot()
	if err != nil || result.Status != StatusPartial || result.Handoff != nil || !strings.Contains(result.Content, "unsubmitted facts") || after.Admitted != before.Admitted+1 || after.CoordinatorRemaining != before.CoordinatorRemaining {
		t.Fatalf("result=%+v budget=%+v err=%v", result, after, err)
	}
}

func TestStandaloneReportHandoffRecovery(t *testing.T) {
	report := strings.Repeat("本次改动涉及任务调度、交付和终端交互。", 225)
	call := func(name, args string) []types.StreamToken {
		return []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: name, Name: name, Arguments: args}}}
	}
	inspect := call("inspect", "{}")
	text := []types.StreamToken{{Content: report}}
	broken := call(submitResultToolName, "{")
	for _, tc := range []struct {
		name  string
		retry []types.StreamToken
	}{
		{"confirmed", call(submitResultToolName, `{"outcome":"complete"}`)},
		{"unconfirmed", broken},
		{"unfinished", call(submitResultToolName, `{"outcome":"continue","unfinished":["verify"],"next_action":"run checks"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {

			tool := &countingTool{name: "inspect"}
			model := &scriptedLLM{scripts: [][]types.StreamToken{inspect, text, broken, tc.retry}}
			var saved string
			worker := New(Config{LLM: model, Tools: tools.New(tool)})
			result, err := worker.Run(t.Context(), RunConfig{
				Prompt:  "分析工作区改动",
				Profile: Profile{Name: "executor", Tools: []string{"inspect"}, MaxSteps: 8},
				SaveContext: func(_ ctxmgr.ManagerSnapshot, status, _ string, _ AttemptUsage) error {
					saved = status
					return nil
				},
			})
			if err != nil || model.calls != 4 || tool.calls != 1 || len(model.tools[3]) != 1 || !toolDefsContain(model.tools[3], submitResultToolName) {
				t.Fatalf("err=%v calls=%d inspections=%d status=%s", err, model.calls, tool.calls, saved)
			}
			if tc.name == "confirmed" {
				if result.Status != StatusCompleted || saved != "completed" {
					t.Fatal(result.Status, saved, result.Content[max(0, len(result.Content)-180):])
				}
			} else if result.Status != StatusPartial || saved != "partial" {
				t.Fatal(result.Status, saved)
			}
			if tc.name == "unconfirmed" {
				if result.Handoff != nil || !strings.Contains(result.Content, report) || !strings.Contains(result.Content, "arguments must be a JSON object") {
					t.Fatal("missing report or diagnostic")
				}
			} else if result.Handoff == nil || result.Handoff.Summary != report || len(result.Handoff.Checks) != 0 {
				t.Fatal(result.Content[max(0, len(result.Content)-180):])
			}
		})
	}
	badTool := call("inspect", "{")
	mixed := []types.StreamToken{broken[0], {ToolCallDelta: &types.ToolCallDelta{Index: 1, ID: "inspect", Name: "inspect", Arguments: "{}"}}}
	const progress = "checking the next file"
	withText := append([]types.StreamToken{{Content: progress}}, inspect...)
	for _, tc := range []struct {
		name       string
		scripts    [][]types.StreamToken
		diagnostic string
	}{
		{"stale", [][]types.StreamToken{text, inspect, broken, broken}, report},
		{"toolWithText", [][]types.StreamToken{text, withText, broken, broken}, progress},
		{"ordinary", [][]types.StreamToken{text, badTool, badTool}, ""},
		{"mixed", [][]types.StreamToken{text, mixed, mixed}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &scriptedLLM{scripts: tc.scripts}
			tool := &countingTool{name: "inspect"}
			result, err := New(Config{LLM: model, Tools: tools.New(tool)}).Run(t.Context(), RunConfig{Prompt: "review", Profile: Profile{Name: "executor", Tools: []string{"inspect"}, MaxSteps: 8}})
			if err == nil || result.Status == StatusCompleted {
				t.Fatalf("status=%v err=%v", result.Status, err)
			}
			if tc.diagnostic != "" && (result.Handoff != nil || result.Status != StatusPartial || result.Content != tc.diagnostic || tool.calls != 1) {
				t.Fatalf("expected only the last nonempty text as diagnostics and one inspection, status=%v inspections=%d", result.Status, tool.calls)
			}
		})
	}
}

func TestFirstReportSubmission(t *testing.T) {
	report := strings.Repeat("结论\n`a.go:12` \"引用\"\n", 400)
	for _, tc := range []struct{ name, args, want string }{
		{"reuse", `{"outcome":"complete"}`, report},
		{"replace", `{"outcome":"complete","summary":"new"}`, "new"},
		{"update", `{"outcome":"complete"}`, "updated"},
		{"inspect", `{"outcome":"complete"}`, "updated"},
		{"with checks", `{"outcome":"complete","verification_checks":[]}`, report},
	} {
		t.Run(tc.name, func(t *testing.T) {

			model := &scriptedLLM{scripts: [][]types.StreamToken{
				{{Content: report}},
				{{ToolCallDelta: &types.ToolCallDelta{ID: "confirm", Name: submitResultToolName, Arguments: tc.args}}},
				{{ToolCallDelta: &types.ToolCallDelta{ID: "fix", Name: submitResultToolName, Arguments: `{"summary":"updated"}`}}},
			}}
			cfg := RunConfig{Prompt: "review", Profile: Profile{Name: "executor", Tools: []string{"inspect"}, MaxSteps: 8}}
			wantCalls := 2
			if tc.name == "inspect" {
				inspect := []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: "work", Name: "inspect", Arguments: "{}"}}}
				model.scripts = append([][]types.StreamToken{model.scripts[0], inspect}, model.scripts[1:]...)
				wantCalls = 4
			}
			if tc.name == "update" {
				wantCalls++
				cfg.PendingUpdates = func(apply func([]protocol.BackgroundUpdate) error) error {
					if model.calls == 1 {
						return apply([]protocol.BackgroundUpdate{{Sequence: 1, Text: "new request"}})
					}
					return nil
				}
			}
			result, err := New(Config{LLM: model, Tools: tools.New(&countingTool{name: "inspect"})}).Run(t.Context(), cfg)
			if err != nil || result.Status != StatusCompleted || model.calls != wantCalls || result.Handoff == nil || result.Handoff.Summary != strings.TrimSpace(tc.want) || !toolDefsContain(model.tools[1], "inspect") {
				t.Fatalf("status=%v calls=%d err=%v", result.Status, model.calls, err)
			}
		})
	}
}

func TestOrdinaryArgumentErrorDoesNotConsumeHandoffCorrection(t *testing.T) {
	call := func(name, args string) []types.StreamToken {
		return []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: name, Name: name, Arguments: args}}}
	}
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		call("inspect", "{"), call("inspect", "{}"), {{Content: "saved report"}},
		call(submitResultToolName, "{"), call(submitResultToolName, `{"outcome":"complete"}`),
	}}
	tool := &countingTool{name: "inspect"}
	result, err := New(Config{LLM: model, Tools: tools.New(tool)}).Run(t.Context(), RunConfig{Prompt: "review", Profile: Profile{Name: "executor", Tools: []string{"inspect"}, MaxSteps: 8}})
	if err != nil || result.Handoff == nil || result.Handoff.Summary != "saved report" || tool.calls != 1 || model.calls != 5 || len(model.tools[4]) != 1 || !toolDefsContain(model.tools[4], submitResultToolName) {
		t.Fatalf("result=%+v inspections=%d requests=%d err=%v", result, tool.calls, model.calls, err)
	}
}

func TestMalformedFinalHandoffCannotReopenWork(t *testing.T) {
	tool := &countingTool{name: "inspect"}
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "work", Name: "inspect", Arguments: "{}"}}},
	}}
	for range maxCompletionProtocolRetries + 1 {
		model.scripts = append(model.scripts, []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: "bad", Name: submitResultToolName, Arguments: "{"}}})
	}
	result, err := New(Config{LLM: model, Tools: tools.New(tool)}).Run(t.Context(), RunConfig{Prompt: "review", Profile: Profile{Name: "executor", Tools: []string{"inspect"}, MaxSteps: 1}})
	if err != nil || result.Status != StatusPartial || result.Summary.StopReason != "step_limit" || tool.calls != 1 || model.calls != 2+maxCompletionProtocolRetries || !strings.Contains(result.Content, "arguments must be a JSON object") {
		t.Fatalf("result=%+v inspections=%d requests=%d err=%v", result, tool.calls, model.calls, err)
	}
	for _, defs := range model.tools[1:] {
		if len(defs) != 1 || !toolDefsContain(defs, submitResultToolName) {
			t.Fatalf("unexpected tools during repair: %v", defs)
		}
	}
}
