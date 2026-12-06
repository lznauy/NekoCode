package subagent

import (
	"context"
	"encoding/json"
	"fmt"
	ctxmgr "nekocode/bot/contextmgr"
	"nekocode/bot/contextmgr/token"
	"reflect"
	"strings"
	"testing"

	tools "nekocode/bot/extension/tool"
	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/provider/types"
)

func TestMalformedHandoffRequiresWorkerCorrection(t *testing.T) {
	cases := []struct {
		name, field string
		invalid     func(map[string]any)
	}{
		{"missing unfinished", "unfinished", func(a map[string]any) { delete(a, "unfinished") }},
		{"missing risks", "risks", func(a map[string]any) { delete(a, "risks") }},
		{"risks text", "risks", func(a map[string]any) { a["risks"] = "confirmed data loss" }},
		{"mixed risks", "risks", func(a map[string]any) { a["risks"] = []any{"confirmed data loss", 7} }},
		{"missing next action", "next_action", func(a map[string]any) { a["outcome"] = "continue"; a["unfinished"] = []any{"remaining check"} }},
		{"empty unfinished", "unfinished", func(a map[string]any) { a["outcome"] = "blocked"; a["next_action"] = "supply prerequisite" }},
		{"missing check status", "status", func(a map[string]any) {
			c := verificationArgs("failed")
			delete(c, "status")
			a["verification_checks"] = []any{c}
		}},
		{"missing check limitations", "limitations", func(a map[string]any) {
			c := verificationArgs("failed")
			delete(c, "limitations")
			a["verification_checks"] = []any{c}
		}},
		{"invalid check status", "status", func(a map[string]any) { a["verification_checks"] = []any{verificationArgs("static")} }},
		{"invalid check method", "method", func(a map[string]any) {
			c := verificationArgs("failed")
			c["method"] = "not_run"
			a["verification_checks"] = []any{c}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			invalid := handoffArgs()
			invalid["summary"] = "original worker evidence"
			tc.invalid(invalid)
			raw, _ := json.Marshal(invalid)
			if _, submitted, err := submittedResult([]core.ToolCallItem{{Name: submitResultToolName, Args: invalid}}); !submitted || err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("invalid %s was not rejected: %v", tc.field, err)
			}
			after, _ := json.Marshal(invalid)
			if string(after) != string(raw) {
				t.Fatal("validation rewrote worker facts")
			}
			corrected := map[string]any{}
			switch tc.field {
			case "unfinished":
				corrected["unfinished"] = []any{}
				if invalid["outcome"] == "blocked" {
					corrected["unfinished"] = []any{"remaining check"}
				}
			case "risks":
				corrected["risks"] = []any{"confirmed data loss"}
			case "next_action":
				corrected["next_action"] = "supply missing evidence"
			case "status":
				corrected["check_0_status"] = "failed"
			case "limitations":
				corrected["check_0_limitations"] = []any{"scope incomplete"}
			case "method":
				corrected["check_0_method"] = "static"
			}
			fixed, _ := json.Marshal(corrected)
			llm := &scriptedLLM{scripts: [][]types.StreamToken{
				{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "rejected", Name: submitResultToolName, Arguments: string(raw)}}},
				{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "corrected", Name: submitResultToolName, Arguments: string(fixed)}}},
			}}
			result, err := New(Config{LLM: llm, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "review", Profile: Profile{Name: "executor"}})
			if err != nil || llm.calls != 2 || result.Handoff == nil || result.Handoff.Summary != "original worker evidence" {
				t.Fatalf("worker correction was not required: %+v calls=%d err=%v", result, llm.calls, err)
			}
			retry, _ := json.Marshal(llm.messages[1])
			if !strings.Contains(string(retry), tc.field) || len(llm.tools[1]) != 1 || len(llm.tools[1][0].Function.Parameters.Required) != len(corrected) {
				t.Fatalf("incorrect correction request: %s", retry)
			}
			if tc.field == "next_action" && !strings.Contains(string(retry), "remaining check") {
				t.Fatal("repair lost the draft prerequisite")
			}
			if tc.field == "risks" && result.Handoff.Risks[0] != "confirmed data loss" {
				t.Fatal("risk correction lost")
			}
		})
	}
}

func TestRejectedHandoffExhaustionRemainsPartial(t *testing.T) {
	args := handoffArgs()
	args["evidence"] = []any{"receipt-B"}
	delete(args, "unfinished")
	raw, _ := json.Marshal(args)
	script := []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "invalid", Name: submitResultToolName, Arguments: string(raw)}}}
	llm := &scriptedLLM{}
	for range maxCompletionProtocolRetries + 1 {
		llm.scripts = append(llm.scripts, script)
	}
	result, err := New(Config{LLM: llm, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "review", Profile: Profile{Name: "executor"}})
	if err != nil || result.Status != StatusPartial || result.Handoff != nil || llm.calls != maxCompletionProtocolRetries+1 {
		t.Fatalf("invalid handoff became accepted facts: %+v calls=%d err=%v", result, llm.calls, err)
	}
	for _, want := range []string{"unvalidated", "receipt-B", "unfinished"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("missing %q from partial: %s", want, result.Content)
		}
	}
}

func TestHandoffCorrectionBlocksOrdinaryToolsAndKeepsRetryLimit(t *testing.T) {
	args := handoffArgs()
	delete(args, "unfinished")
	raw, _ := json.Marshal(args)
	invalid := []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "invalid", Name: submitResultToolName, Arguments: string(raw)}}}
	ordinary := []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "ordinary", Name: "write", Arguments: "{}"}}}
	llm := &scriptedLLM{scripts: [][]types.StreamToken{invalid}}
	for range maxCompletionProtocolRetries + 1 {
		llm.scripts = append(llm.scripts, ordinary, invalid)
	}
	fixed, _ := json.Marshal(handoffArgs())
	llm.scripts = append(llm.scripts, []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "fixed", Name: submitResultToolName, Arguments: string(fixed)}}})
	write := &countingTool{name: "write"}
	registry := tools.New()
	registry.Register(write)
	result, err := New(Config{LLM: llm, Tools: registry}).Run(t.Context(), RunConfig{Prompt: "work", Profile: Profile{Name: "executor", Tools: []string{"write"}}})
	if err != nil || result.Status != StatusPartial || write.calls != 0 || llm.calls != maxCompletionProtocolRetries+1 {
		t.Fatalf("correction escaped its boundary: result=%+v tools=%d requests=%d err=%v", result, write.calls, llm.calls, err)
	}
	for _, definitions := range llm.tools[1:] {
		if len(definitions) != 1 || definitions[0].Function.Name != submitResultToolName {
			t.Fatal("correction exposed ordinary tools")
		}
	}
}

type handoffWindowLLM struct{ *scriptedLLM }

func (handoffWindowLLM) GetMaxTokens() int { return 32768 }

func TestBlockedReportCorrectionNearContextLimit(t *testing.T) {
	const window = 128000
	history := "previous investigation " + strings.Repeat("h", 356000)
	evidence := "saved findings " + strings.Repeat("e", 40000)
	args := handoffArgs()
	args["outcome"] = "blocked"
	args["summary"] = "Static review finished; Git evidence unavailable."
	args["evidence"] = []any{evidence}
	args["next_action"] = "Supply the diff and resume this task."
	args["unfinished"] = []any{"compare the working tree"}
	args["risks"] = []any{"unstaged changes not examined"}
	var checks []any
	for _, name := range []string{"git_status", "git_diff", "build"} {
		row := verificationArgs("not_run")
		row["name"], row["method"], row["evidence"] = name, "not_run", "shell unavailable"
		checks = append(checks, row)
	}
	args["verification_checks"] = checks
	report, _ := json.Marshal(args)
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "draft", Name: submitResultToolName, Arguments: string(report)}}, {Usage: &types.StreamUsage{PromptTokens: 92000, CompletionTokens: 10000}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "fix", Name: submitResultToolName, Arguments: `{"check_0_method":"unspecified","check_1_method":"unspecified","check_2_method":"unspecified"}`}}},
	}}
	var saved ctxmgr.ManagerSnapshot
	result, err := New(Config{LLM: handoffWindowLLM{llm}, Tools: tools.New()}).Run(t.Context(), RunConfig{
		ContextWindow: window, Prompt: history, Profile: Profile{Name: "explore"},
		SaveContext: func(s ctxmgr.ManagerSnapshot, _ string, _ string, _ AttemptUsage) error { saved = s; return nil },
	})
	if err != nil || llm.calls != 2 || result.Status != StatusPartial || result.Handoff == nil || result.Handoff.Outcome != "blocked" {
		t.Fatalf("blocked report was not delivered: calls=%d err=%v", llm.calls, err)
	}
	if token.EstimateString(history)+token.EstimateString(string(report))+(handoffWindowLLM{}).GetMaxTokens() < window {
		t.Fatal("fixture does not exceed the full-history budget")
	}
	retry := llm.messages[1]
	if token.EstimateTokens(retry) > 2000 || messagesContainText(retry, "previous investigation") || messagesContainText(retry, "saved findings") {
		t.Fatal("correction included ordinary history or unrelated evidence")
	}
	for i := range checks {
		if !messagesContainText(retry, fmt.Sprintf("verification_checks[%d].method", i)) {
			t.Fatalf("missing field %d", i)
		}
	}
	if len(llm.tools[1]) != 1 || len(llm.tools[1][0].Function.Parameters.Properties) != 3 {
		t.Fatal("correction tool permits editing unrelated fields")
	}
	for _, msg := range saved.Messages {
		for _, call := range msg.ToolCalls {
			if call.ID != "fix" {
				continue
			}
			var effective map[string]any
			if err := json.Unmarshal([]byte(call.Function.Arguments), &effective); err != nil {
				t.Fatal(err)
			}
			for _, v := range checks {
				v.(map[string]any)["method"] = "unspecified"
			}
			if !reflect.DeepEqual(effective, args) || result.Handoff.Evidence[0] != evidence {
				t.Fatal("corrected transcript or delivered report lost evidence")
			}
			return
		}
	}
	t.Fatal("corrected report absent from saved session")
}

func TestCorrectionCannotReplaceValidEvidence(t *testing.T) {
	args := handoffArgs()
	args["evidence"] = []any{"verified finding"}
	delete(args, "risks")
	raw, _ := json.Marshal(args)
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "draft", Name: submitResultToolName, Arguments: string(raw)}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "overbroad", Name: submitResultToolName, Arguments: `{"risks":[],"evidence":[]}`}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "corrected", Name: submitResultToolName, Arguments: `{"risks":["remaining risk"]}`}}},
	}}
	result, err := New(Config{LLM: llm, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "review", Profile: Profile{Name: "explore"}})
	if err != nil || result.Handoff == nil || !reflect.DeepEqual(result.Handoff.Evidence, []string{"verified finding"}) || !reflect.DeepEqual(result.Handoff.Risks, []string{"remaining risk"}) {
		t.Fatalf("invalid correction altered the report: %+v %v", result, err)
	}
	if llm.calls != 3 || !messagesContainText(llm.messages[2], "exactly the requested correction fields") {
		t.Fatal("unexpected correction was not rejected")
	}
}

type scopedHandoffModel struct {
	handoffWindowLLM
	limits []int
}

func (m *scopedHandoffModel) ChatWithOptions(ctx context.Context, messages []types.Message, tools []types.ToolDef, opts types.RequestOptions) (*types.Response, error) {
	return m.Chat(ctx, messages, tools)
}
func (m *scopedHandoffModel) ChatStreamWithOptions(ctx context.Context, messages []types.Message, tools []types.ToolDef, opts types.RequestOptions) (<-chan types.StreamToken, <-chan error) {
	limit := m.GetMaxTokens()
	if opts.MaxTokens != nil {
		limit = *opts.MaxTokens
	}
	m.limits = append(m.limits, limit)
	return m.ChatStream(ctx, messages, tools)
}

func TestFullContextHandoffUsesWireLimitAndKeepsEvidence(t *testing.T) {
	for _, stepLimit := range []int{1, 10} {
		inspect := &countingTool{name: "inspect"}
		model := &scopedHandoffModel{handoffWindowLLM: handoffWindowLLM{&scriptedLLM{scripts: [][]types.StreamToken{
			{{ToolCallDelta: &types.ToolCallDelta{ID: "r", Name: "inspect", Arguments: "{}"}}, {Usage: &types.StreamUsage{PromptTokens: 95220, CompletionTokens: 32}}},
			completionScript(),
		}}}}
		result, err := New(Config{LLM: model, Tools: tools.New(inspect)}).Run(t.Context(), RunConfig{ContextWindow: 128000, Prompt: "original task " + strings.Repeat("h", 360000), Profile: Profile{Name: "explore", MaxSteps: stepLimit, Tools: []string{"inspect"}}})
		if err != nil || result.Handoff == nil || inspect.calls != 1 || len(model.limits) != 2 || model.limits[0] != 32768 || model.limits[1] >= 32768 || model.limits[1] < 4096 {
			t.Fatalf("step limit=%d limits=%v result=%+v err=%v", stepLimit, model.limits, result, err)
		}
		seenResult := false
		for _, msg := range model.messages[1] {
			if msg.Role == "tool" && msg.ToolCallID == "r" {
				seenResult = true
			}
		}
		if !seenResult || !messagesContainText(model.messages[1], "original task") || len(model.tools[1]) != 1 {
			t.Fatal("lost task or tool evidence at handoff")
		}
	}
}
