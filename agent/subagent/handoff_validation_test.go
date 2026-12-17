package subagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/contextmgr/token"
	"nekocode/provider/types"
	tools "nekocode/tools"
)

func TestMalformedHandoffRequiresWorkerCorrection(t *testing.T) {
	cases := []struct {
		name, field string
		invalid     func(map[string]any)
	}{
		{"missing unfinished", "unfinished", func(a map[string]any) {
			a["outcome"] = "blocked"
			a["next_action"] = "supply prerequisite"
			delete(a, "unfinished")
		}},
		{"null files", "files", func(a map[string]any) { a["files"] = nil }},
		{"files text", "files", func(a map[string]any) { a["files"] = "main.go" }},
		{"mixed files", "files", func(a map[string]any) { a["files"] = []any{"main.go", 7} }},
		{"missing next action", "next_action", func(a map[string]any) { a["outcome"] = "blocked"; a["unfinished"] = []any{"remaining check"} }},
		{"empty unfinished", "unfinished", func(a map[string]any) { a["outcome"] = "blocked"; a["next_action"] = "supply prerequisite" }},
		{"missing check status", "status", func(a map[string]any) {
			c := verificationArgs("failed")
			delete(c, "status")
			a["verification_checks"] = []any{c}
		}},
		{"malformed check evidence", "evidence", func(a map[string]any) {
			c := verificationArgs("failed")
			c["evidence"] = false
			a["verification_checks"] = []any{c}
		}},
		{"invalid check status", "status", func(a map[string]any) { a["verification_checks"] = []any{verificationArgs("static")} }},
		{"invalid check name", "name", func(a map[string]any) {
			c := verificationArgs("failed")
			c["name"] = ""
			a["verification_checks"] = []any{c}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			invalid := handoffArgs()
			invalid["summary"] = "original worker evidence"
			tc.invalid(invalid)
			raw, _ := json.Marshal(invalid)
			if _, submitted, err := decodeReport(invalid); !submitted || err == nil || !strings.Contains(err.Error(), tc.field) {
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
			case "files":
				corrected["files"] = []any{"main.go"}
			case "next_action":
				corrected["next_action"] = "supply missing evidence"
			case "status":
				corrected["verification_checks[0].status"] = "failed"
			case "evidence":
				corrected["verification_checks[0].evidence"] = "scope incomplete"
			case "name":
				corrected["verification_checks[0].name"] = "build"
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
			if !strings.Contains(string(retry), tc.field) || len(llm.tools[1]) != 1 || !slices.Equal(llm.tools[1][0].Function.Parameters.Required, slices.Sorted(maps.Keys(corrected))) {
				t.Fatalf("incorrect correction request: %s", retry)
			}
			if tc.field == "next_action" && !strings.Contains(string(retry), "remaining check") {
				t.Fatal("repair lost the draft prerequisite")
			}
			if tc.field == "files" && result.Handoff.Files[0] != "main.go" {
				t.Fatal("file correction lost")
			}
		})
	}
}

func TestRejectedHandoffExhaustionRemainsPartial(t *testing.T) {
	args := handoffArgs()
	args["evidence"] = []any{"receipt-B"}
	args["unfinished"] = "invalid"
	raw, _ := json.Marshal(args)
	script := []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "invalid", Name: submitResultToolName, Arguments: string(raw)}}}
	llm := &scriptedLLM{}
	for range maxCompletionProtocolRetries + 1 {
		llm.scripts = append(llm.scripts, script)
	}
	result, err := New(Config{LLM: llm, Tools: tools.New()}).Run(t.Context(), RunConfig{ForegroundInterval: DefaultForegroundInterval, Prompt: "review", Profile: Profile{Name: "executor"}})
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
	args["unfinished"] = "invalid"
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
	args["summary"] = "Static review finished; Git evidence unavailable. Unstaged changes not examined."
	args["evidence"] = []any{evidence}
	args["next_action"] = "Supply the diff and resume this task."
	args["unfinished"] = []any{"compare the working tree"}
	var checks []any
	for _, name := range []string{"git_status", "git_diff", "build"} {
		row := verificationArgs("not_run")
		row["name"], row["status"], row["evidence"] = name, "unknown_status", "shell unavailable"
		checks = append(checks, row)
	}
	args["verification_checks"] = checks
	report, _ := json.Marshal(args)
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "draft", Name: submitResultToolName, Arguments: string(report)}}, {Usage: &types.StreamUsage{PromptTokens: 92000, CompletionTokens: 10000}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "fix", Name: submitResultToolName, Arguments: `{"verification_checks[2].status":"not_run","verification_checks[0].status":"not_run","verification_checks[1].status":"not_run"}`}}},
	}}
	var saved ctxmgr.ManagerSnapshot
	result, err := New(Config{LLM: handoffWindowLLM{llm}, Tools: tools.New()}).Run(t.Context(), RunConfig{ForegroundInterval: DefaultForegroundInterval,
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
		if !messagesContainText(retry, fmt.Sprintf("verification_checks[%d].status", i)) {
			t.Fatalf("missing field %d", i)
		}
	}
	if len(llm.tools[1]) != 1 || len(llm.tools[1][0].Function.Parameters.Properties) != 3 {
		t.Fatal("partial check requires unrelated fields")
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
				v.(map[string]any)["status"] = "not_run"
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
	args["files"] = nil
	raw, _ := json.Marshal(args)
	llm := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "draft", Name: submitResultToolName, Arguments: string(raw)}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "overbroad", Name: submitResultToolName, Arguments: `{"files":[],"evidence":[]}`}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "corrected", Name: submitResultToolName, Arguments: `{"files":["changed.go"]}`}}},
	}}
	result, err := New(Config{LLM: llm, Tools: tools.New()}).Run(t.Context(), RunConfig{ForegroundInterval: DefaultForegroundInterval, Prompt: "review", Profile: Profile{Name: "explore"}})
	if err != nil || result.Handoff == nil || !reflect.DeepEqual(result.Handoff.Evidence, []string{"verified finding"}) || !reflect.DeepEqual(result.Handoff.Files, []string{"changed.go"}) {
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

func TestMinimalHandoffDoesNotInventEvidence(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "done", Name: submitResultToolName, Arguments: `{"summary":"found the setting","outcome":"complete"}`}}},
	}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "locate", Profile: Profile{Name: "executor"}})
	if err != nil || result.Status != StatusCompleted || model.calls != 1 || result.Handoff == nil {
		t.Fatalf("minimal handoff: %+v %v", result, err)
	}
	required := model.tools[0][0].Function.Parameters.Required
	if !reflect.DeepEqual(required, []string{"outcome"}) {
		t.Fatal(required)
	}
	h := result.Handoff
	if len(h.Evidence) != 0 || len(h.Checks) != 0 || h.Verification != "" || len(h.Files) != 0 || len(h.Risks) != 0 || !strings.Contains(result.Content, "Not reported") || strings.Contains(result.Content, "Risks:") {
		t.Fatalf("unexpected claims: %+v %s", h, result.Content)
	}
}

func TestMinimalHandoffRejectsIncompleteOrMalformedFacts(t *testing.T) {
	for _, extra := range []map[string]any{
		{"outcome": "continue"}, {"outcome": "decision", "unfinished": []any{"choose"}},
		{"outcome": "blocked", "next_action": "restore input"}, {"unfinished": []any{"not done"}},
		{"verification": ""}, {"files": nil}, {"risks": false}, {"evidence": nil},
	} {
		args := map[string]any{"outcome": "complete", "summary": "done", "evidence": []any{"record"}}
		for k, v := range extra {
			args[k] = v
		}
		if _, _, err := decodeReport(args); err == nil {
			t.Fatalf("accepted invalid report: %v", args)
		}
	}
}

func TestHandoffPreservesVerbatimSourceEvidence(t *testing.T) {
	lines := []string{"    return value  ", "\tif ok {\n\t\treturn nil\n\t}"}
	args, err := json.Marshal(map[string]any{"summary": "located", "outcome": "complete", "evidence": lines})
	if err != nil {
		t.Fatal(err)
	}
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "done", Name: submitResultToolName, Arguments: string(args)}}},
	}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{ForegroundInterval: DefaultForegroundInterval, Prompt: "quote source", Profile: Profile{Name: "executor"}})
	if err != nil || result.Handoff == nil || !reflect.DeepEqual(result.Handoff.Evidence, lines) {
		t.Fatalf("source changed: %+v %v", result, err)
	}
	for _, line := range lines {
		if !strings.Contains(result.Content, line) {
			t.Fatalf("missing verbatim evidence %q", line)
		}
	}
	blank := handoffArgs()
	blank["evidence"] = []any{" \t "}
	if _, _, err := decodeReport(blank); err == nil {
		t.Fatal("accepted blank evidence")
	}
}

func TestPlainTextDuringFieldCorrectionKeepsDraft(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "draft", Name: submitResultToolName, Arguments: `{"summary":"original facts","evidence":null,"outcome":"complete"}`}}},
		{{Content: "replace the report"}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "fixed", Name: submitResultToolName, Arguments: `{"evidence":["exact line"]}`}}},
	}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{ForegroundInterval: DefaultForegroundInterval, Prompt: "inspect", Profile: Profile{Name: "worker"}})
	if err != nil || result.Handoff == nil || result.Handoff.Summary != "original facts" || !reflect.DeepEqual(result.Handoff.Evidence, []string{"exact line"}) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if !messagesContainText(model.messages[2], "Plain text cannot update the draft") || !reflect.DeepEqual(model.tools[2], model.tools[1]) {
		t.Fatal("isolated correction lost feedback or widened the schema")
	}
}

func TestMissingSummaryCorrectionKeepsDelegatedTask(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "draft", Name: submitResultToolName, Arguments: `{"outcome":"complete","verification_checks":[{"name":"unit tests","status":"unknown","evidence":"go test: shell unavailable"}]}`}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "fixed", Name: submitResultToolName, Arguments: `{"summary":"已核对交付流程，测试未运行","verification_checks[0].status":"not_run"}`}}},
	}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "请用中文核对交付流程", Profile: Profile{Name: "worker"}})
	if err != nil || result.Handoff == nil || result.Handoff.Summary != "已核对交付流程，测试未运行" || len(result.Handoff.Checks) != 1 || result.Handoff.Checks[0].Status != "not_run" {
		t.Fatalf("%+v %v", result, err)
	}
	if !messagesContainText(model.messages[1], "请用中文核对交付流程") || !messagesContainText(model.messages[1], "requested language") || len(model.tools[1]) != 1 {
		t.Fatal("missing task context or unrelated tools available")
	}
}

func TestCheckMetadataCannotContradictTheDeclaredStatus(t *testing.T) {
	for _, status := range []string{"blocked", "not_run", "passed", "failed"} {
		args := handoffArgs()
		row := verificationArgs(status)
		row["method"] = "not_run"
		args["verification_checks"] = []any{row}
		if _, submitted, err := decodeReport(args); !submitted || err == nil || !strings.Contains(err.Error(), "method") || row["status"] != status {
			t.Fatalf("status=%s err=%v", status, err)
		}
	}
}

func TestHandoffSchemaByExecutionMode(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cfg    RunConfig
		fields int
	}{
		{"read", RunConfig{ReviewOnly: true}, 4},
		{"write", RunConfig{}, 6},
		{"foreground", RunConfig{ForegroundInterval: DefaultForegroundInterval}, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &scriptedLLM{scripts: [][]types.StreamToken{
				{{ToolCallDelta: &types.ToolCallDelta{ID: "report", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"静态核对入口，未执行测试"}`}}},
			}}
			tc.cfg.Prompt = "review"
			tc.cfg.Profile = Profile{Name: "executor"}
			result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), tc.cfg)
			if err != nil || result.Status != StatusCompleted || result.Handoff == nil || len(result.Handoff.Checks) != 0 || result.Handoff.Summary != "静态核对入口，未执行测试" {
				t.Fatalf("lost limits or invented checks: %+v %v", result, err)
			}
			params := model.tools[0][len(model.tools[0])-1].Function.Parameters
			foreground := tc.cfg.ForegroundInterval > 0
			if len(params.Properties) != tc.fields || slices.Contains(params.Required, "summary") != foreground || !slices.Contains(params.Required, "outcome") {
				t.Fatalf("fields=%d required=%v", len(params.Properties), params.Required)
			}
			if _, ok := params.Properties["evidence"]; ok != foreground {
				t.Fatal("unexpected evidence field")
			}
			if slices.Contains(params.Required, "evidence") {
				t.Fatal("schema disagrees with evidence validation")
			}
			for _, key := range []string{"summary", "outcome", "next_action", "unfinished"} {
				if _, ok := params.Properties[key]; !ok {
					t.Errorf("missing %s", key)
				}
			}
			for _, key := range []string{"verification", "risks", "verification_gaps"} {
				if _, ok := params.Properties[key]; ok {
					t.Errorf("legacy field %s should be absent", key)
				}
			}
			if _, ok := params.Properties["evidence_ids"]; ok != foreground {
				t.Fatal("unexpected evidence_ids visibility")
			}
			for _, key := range []string{"files", "verification_checks"} {
				if _, ok := params.Properties[key]; ok == tc.cfg.ReviewOnly {
					t.Errorf("unexpected visibility for %s", key)
				}
			}
		})
	}
}

func TestReadOnlyHandoffCorrectsOutcomeWithoutRewritingAnswer(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{Content: "原始正文"}, {ToolCallDelta: &types.ToolCallDelta{ID: "old", Name: submitResultToolName, Arguments: `{"summary":"仅静态分析","outcome":"unknown"}`}}},
		{{Content: "修复说明"}, {ToolCallDelta: &types.ToolCallDelta{ID: "repair", Name: submitResultToolName, Arguments: `{"outcome":"complete"}`}}},
	}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{ReviewOnly: true, Prompt: "review", Profile: Profile{Name: "executor"}})
	if err != nil || result.Handoff == nil || result.Handoff.Summary != "仅静态分析" || result.Handoff.AccompanyingText != "原始正文" || strings.Contains(result.Content, "修复说明") || len(result.Handoff.Checks) != 0 || result.Handoff.Outcome != "complete" {
		t.Fatalf("outcome correction: %+v %v", result, err)
	}
}

func TestReadOnlyAnswerAlongsideOutcome(t *testing.T) {
	const body = "已核对源码。\n环境受限，未执行测试。"
	for _, tc := range []struct {
		args, want string
		status     Status
	}{
		{`{"outcome":"complete"}`, body, StatusCompleted},
		{`{"outcome":"continue","unfinished":["check scheduler"]}`, body, StatusPartial},
		{`{"outcome":"complete","summary":"explicit"}`, "explicit", StatusCompleted},
		{`{"outcome":"blocked","unfinished":["test"],"next_action":"restore dependencies"}`, body, StatusPartial},
	} {
		model := &scriptedLLM{scripts: [][]types.StreamToken{{{Content: body}, {ToolCallDelta: &types.ToolCallDelta{ID: "submit", Name: submitResultToolName, Arguments: tc.args}}}}}
		result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{ReviewOnly: true, Profile: Profile{Name: "executor"}, Prompt: "inspect"})
		if err != nil || result.Status != tc.status || result.Handoff == nil || result.Handoff.Summary != tc.want || strings.Count(result.Content, body) != 1 || (tc.want == body) != (result.Handoff.AccompanyingText == "") || !reflect.DeepEqual(model.tools[0][0].Function.Parameters.Required, []string{"outcome"}) {
			t.Fatalf("%s: %+v %v", tc.args, result, err)
		}
	}
}

func TestRejectedReportPreservesOriginalText(t *testing.T) {
	body := strings.Repeat("分析正文", 300)
	for _, summary := range []string{body, strings.Repeat("摘要", 300)} {
		raw, _ := json.Marshal(map[string]any{"summary": summary, "outcome": "complete", "unfinished": "invalid"})
		model := &scriptedLLM{scripts: [][]types.StreamToken{{{Content: body}, {ToolCallDelta: &types.ToolCallDelta{ID: "draft", Name: submitResultToolName, Arguments: string(raw)}}}}}
		for range maxCompletionProtocolRetries {
			model.scripts = append(model.scripts, []types.StreamToken{{Content: "repair only"}})
		}
		result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{ReviewOnly: true, Prompt: "inspect", Profile: Profile{Name: "executor"}})
		if err != nil || result.Status != StatusPartial || result.Handoff != nil || strings.Count(result.Content, body) != 1 || strings.Count(result.Content, summary) != 1 || strings.Contains(result.Content, "repair only") {
			t.Fatalf("lost or duplicated unvalidated report: %v %v", err, result.Status)
		}
	}
}

func TestInterruptedCorrectionRetainsUnvalidatedSubmission(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{Content: "original findings"}, {ToolCallDelta: &types.ToolCallDelta{ID: "draft", Name: submitResultToolName, Arguments: `{"summary":"short","outcome":"complete","unfinished":false}`}}},
		{},
	}, errors: []error{nil, context.DeadlineExceeded}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{ReviewOnly: true, Prompt: "inspect", Profile: Profile{Name: "executor"}})
	if !errors.Is(err, context.DeadlineExceeded) || result == nil || result.Status != StatusPartial || result.Handoff != nil || result.Summary.StopReason != "execution_error" || !strings.Contains(result.Content, "original findings") || !strings.Contains(result.Content, "short") {
		t.Fatalf("expected original draft and provider error, got %+v %v", result, err)
	}
}

func TestForegroundReviewAcceptsInlineAnswerWithEvidence(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{Content: "findings"}, {ToolCallDelta: &types.ToolCallDelta{ID: "report", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"findings","evidence":["quote"]}`}}},
	}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{ForegroundInterval: DefaultForegroundInterval, ReviewOnly: true, Prompt: "inspect", Profile: Profile{Name: "executor"}})
	if err != nil || result.Handoff == nil || result.Handoff.Summary != "findings" || result.Handoff.AccompanyingText != "" || !slices.Equal(result.Handoff.Evidence, []string{"quote"}) {
		t.Fatalf("review: %+v %v", result, err)
	}
}

func TestCorrectionAcceptsUnchangedDraftFields(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "draft", Name: submitResultToolName, Arguments: `{"summary":"findings","outcome":"complete","evidence":["  exact "],"files":false}`}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "repair", Name: submitResultToolName, Arguments: `{"summary":"findings","outcome":"complete","evidence":["  exact "],"files":["file.txt"]}`}}},
		{{Content: "unnecessary extra turn"}},
	}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{ForegroundInterval: DefaultForegroundInterval, Prompt: "inspect", Profile: Profile{Name: "executor"}})
	if err != nil || model.calls != 2 || result.Handoff == nil || !slices.Equal(result.Handoff.Evidence, []string{"  exact "}) || !slices.Equal(result.Handoff.Files, []string{"file.txt"}) {
		t.Fatalf("calls=%d result=%+v err=%v", model.calls, result, err)
	}
}

func TestCompactHandoffDoesNotInventArgumentsOnResume(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{Content: "actual answer"}, {ToolCallDelta: &types.ToolCallDelta{ID: "submit", Name: submitResultToolName, Arguments: `{"outcome":"complete"}`}}},
	}}
	var saved ctxmgr.ManagerSnapshot
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{
		Prompt: "review", ReviewOnly: true, Profile: Profile{Name: "worker"},
		SaveContext: func(s ctxmgr.ManagerSnapshot, status, output string, _ AttemptUsage) error {
			if status == "completed" {
				saved = s
			}
			return nil
		},
	})
	if err != nil || result.Handoff == nil || model.calls != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	found := false
	for _, msg := range saved.Messages {
		for _, call := range msg.ToolCalls {
			if call.ID != "submit" {
				continue
			}
			found = true
			var args map[string]any
			if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
				t.Fatal(err)
			}
			if _, exists := args["evidence"]; exists || args["summary"] != "actual answer" {
				t.Fatalf("unexpected saved report: %v", args)
			}
		}
	}
	if !found {
		t.Fatal("missing saved submission")
	}
}

func TestBackgroundWriteInlineAnswerPreservesFacts(t *testing.T) {
	const body = "更新配置文件，已执行校验，未运行完整测试，仍有兼容风险。"
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{Content: body}, {ToolCallDelta: &types.ToolCallDelta{ID: "done", Name: submitResultToolName, Arguments: `{"outcome":"complete","files":["config.json"],"verification_checks":[{"name":"parse","status":"passed","evidence":"parsed config.json"}]}`}}},
	}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "update config", Profile: Profile{Name: "worker"}})
	if err != nil || model.calls != 1 || result.Status != StatusCompleted || result.Handoff == nil {
		t.Fatalf("%v %+v", err, result)
	}
	h := result.Handoff
	if h.Summary != body || strings.Count(result.Content, body) != 1 || !slices.Equal(h.Files, []string{"config.json"}) || len(h.Checks) != 1 || h.Checks[0].Status != "passed" || h.Checks[0].Evidence != "parsed config.json" {
		t.Fatalf("lost reported facts: %+v", h)
	}
}

func TestUndeclaredHandoffFieldsNeverOpenARepairTool(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cfg   RunConfig
		extra string
	}{
		{"verification", RunConfig{ForegroundInterval: DefaultForegroundInterval}, `"verification":false`},
		{"risks", RunConfig{}, `"risks":["not tested"]`},
		{"verification_gaps", RunConfig{}, `"verification_gaps":"not tested"`},
		{"check metadata", RunConfig{}, `"verification_checks":[{"name":"unit","status":"not_run","evidence":"tool unavailable","method":"unrecognized"}]`},
		{"review files", RunConfig{ReviewOnly: true}, `"files":["output.txt"]`},
		{"review checks", RunConfig{ReviewOnly: true}, `"verification_checks":[false]`},
		{"background quotes", RunConfig{}, `"evidence":["quote"]`},
		{"background ids", RunConfig{}, `"evidence_ids":false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &scriptedLLM{scripts: [][]types.StreamToken{
				{{ToolCallDelta: &types.ToolCallDelta{ID: "rejected", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"invalid",` + tc.extra + `}`}}},
				{{ToolCallDelta: &types.ToolCallDelta{ID: "valid", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"no tests ran"}`}}},
			}}
			tc.cfg.Prompt, tc.cfg.Profile = "review", Profile{Name: "executor"}
			result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), tc.cfg)
			if err != nil || model.calls != 2 || result.Handoff == nil || result.Handoff.Summary != "no tests ran" {
				t.Fatalf("calls=%d result=%+v err=%v", model.calls, result, err)
			}
			first, retry := model.tools[0], model.tools[1]
			if len(retry) != 1 || !reflect.DeepEqual(first[len(first)-1].Function.Parameters, retry[0].Function.Parameters) {
				t.Fatal("unsupported field changed the role's tool schema")
			}
		})
	}
}

func TestUnknownCheckKeyCannotReopenAnAcceptedDraft(t *testing.T) {
	model := &scriptedLLM{scripts: [][]types.StreamToken{
		{{ToolCallDelta: &types.ToolCallDelta{ID: "draft", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"build failed","verification_checks":[{"name":"build","status":"failed","evidence":"syntax error"},null]}`}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "extra", Name: submitResultToolName, Arguments: `{"verification_checks[1]":{"name":"tests","status":"blocked","evidence":"build failed","scope":"extra"}}`}}},
		{{ToolCallDelta: &types.ToolCallDelta{ID: "valid", Name: submitResultToolName, Arguments: `{"verification_checks[1]":{"name":"tests","status":"blocked","evidence":"build failed"}}`}}},
	}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "test", Profile: Profile{Name: "executor"}})
	if err != nil || model.calls != 3 || result.Handoff == nil || len(result.Handoff.Checks) != 2 || result.Handoff.Checks[0].Evidence != "syntax error" || result.Handoff.Checks[0].Status != "failed" || result.Handoff.Checks[1].Status != "blocked" {
		t.Fatalf("calls=%d result=%+v err=%v", model.calls, result, err)
	}
	for _, retry := range model.tools[1:] {
		if len(retry) != 1 || !slices.Equal(retry[0].Function.Parameters.Required, []string{"verification_checks[1]"}) {
			t.Fatal("unrelated facts reopened")
		}
	}
}

func TestUndeclaredFieldsStayUnvalidatedAfterRetryLimit(t *testing.T) {
	for _, first := range []string{"", "Prior unsubmitted findings"} {
		model := &scriptedLLM{}
		if first != "" {
			model.scripts = append(model.scripts, []types.StreamToken{{Content: first}})
		}
		for len(model.scripts) <= maxCompletionProtocolRetries {
			model.scripts = append(model.scripts, []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: "bad", Name: submitResultToolName, Arguments: `{"outcome":"complete","summary":"Only source inspection","risks":["integration not run"]}`}}})
		}
		result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "inspect", Profile: Profile{Name: "explore"}, ReviewOnly: true})
		if err != nil || result.Handoff != nil || result.Status != StatusPartial || model.calls != maxCompletionProtocolRetries+1 {
			t.Fatalf("invalid result accepted: %+v %v", result, err)
		}
		for _, fact := range []string{first, "unsupported fields", "risks", "Only source inspection", "integration not run"} {
			if !strings.Contains(result.Content, fact) {
				t.Errorf("missing %q in %s", fact, result.Content)
			}
		}
	}
}

func TestOversizeRepairNeverUnlocksTheOtherChecks(t *testing.T) {
	var rows []any
	for i := range 8 {
		rows = append(rows, map[string]any{"name": fmt.Sprintf("build-%d", i), "status": "failed", "evidence": "compiler error " + strings.Repeat("x", 3980)})
	}
	rows = append(rows, map[string]any{"name": "tests", "status": "blocked", "evidence": false})
	args, _ := json.Marshal(map[string]any{"summary": "Build failed", "outcome": "complete", "verification_checks": rows})
	report := func(id, args string) []types.StreamToken {
		return []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: id, Name: submitResultToolName, Arguments: args}}}
	}
	for _, tc := range []struct {
		name, final string
		accepted    bool
	}{
		{"shorter evidence", `{"verification_checks[8].evidence":"blocked by compiler error"}`, true},
		{"drop failures", `{"verification_checks":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &scriptedLLM{scripts: [][]types.StreamToken{
				report("draft", string(args)),
				report("over", `{"verification_checks[8].evidence":"`+strings.Repeat("x", 2048)+`"}`),
				report("retry", tc.final),
			}}
			result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "test", Profile: Profile{Name: "executor"}})
			if err != nil || model.calls != 3 || len(model.tools[2]) != 1 {
				t.Fatalf("got %d calls, err=%v", model.calls, err)
			}
			if !slices.Equal(model.tools[2][0].Function.Parameters.Required, []string{"verification_checks[8].evidence"}) || !messagesContainText(model.messages[2], "32 KiB") {
				t.Errorf("resubmission lost its field scope or size feedback: %v", model.tools[2][0].Function.Parameters.Required)
			}
			if tc.accepted {
				if result.Handoff == nil || len(result.Handoff.Checks) != 9 || result.Handoff.Checks[0].Status != "failed" || result.Handoff.Checks[8].Evidence != "blocked by compiler error" {
					t.Fatal("failed checks were lost")
				}
			} else if result.Handoff != nil || result.Status != StatusPartial {
				t.Fatal("accepted the removal of validated checks")
			}
		})
	}
}
