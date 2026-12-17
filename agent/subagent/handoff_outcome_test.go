package subagent

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	submission "nekocode/agent/subagent/internal/handoff"
	"nekocode/provider/types"
	"nekocode/tools"
)

func TestGenericHandoffOutcomesAcrossTaskDomains(t *testing.T) {
	for _, domain := range []string{"implement game controls", "research competing approaches", "review changed code"} {
		for _, outcome := range []string{"complete", "continue", "blocked", "decision"} {
			t.Run(domain+"/"+outcome, func(t *testing.T) {
				args := handoffArgs()
				args["outcome"] = outcome
				args["summary"] = domain
				if outcome != "complete" {
					args["next_action"] = "perform next scoped check; stop on one decisive result"
					args["unfinished"] = []any{"remaining task"}
				}
				raw, _ := json.Marshal(args)
				model := &scriptedLLM{scripts: [][]types.StreamToken{{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "handoff", Name: submitResultToolName, Arguments: string(raw)}}}}}
				result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: domain, Profile: Profile{Name: "executor"}})
				if err != nil || result.Handoff == nil || result.Handoff.Outcome != outcome {
					t.Fatalf("%+v %v", result, err)
				}
				if (result.Status == StatusCompleted) != (outcome == "complete") {
					t.Fatal("scheduling handoff promoted unfinished work to completion")
				}
				if !strings.Contains(result.Content, "Handoff outcome: "+outcome) {
					t.Fatal("outcome lost in durable canonical report")
				}
			})
		}
	}
}
func TestGenericHandoffRejectsMalformedOutcomesAndUsesUnfinishedAsTruth(t *testing.T) {
	for _, outcome := range []any{nil, "", "unknown", 1} {
		args := handoffArgs()
		args["outcome"] = outcome
		if _, _, err := decodeReport(args); err == nil {
			t.Fatal("invalid outcome accepted")
		}
	}
	for _, outcome := range []string{"continue", "blocked", "decision"} {
		args := handoffArgs()
		args["outcome"] = outcome
		if _, _, err := decodeReport(args); err == nil {
			t.Fatal("non-complete handoff omitted next_action and unfinished")
		}
		args["next_action"] = "next step"
		if _, _, err := decodeReport(args); err == nil {
			t.Fatal("non-complete handoff omitted unfinished")
		}
	}
	args := handoffArgs()
	args["outcome"] = "complete"
	args["unfinished"] = []any{"not done"}
	_, _, err := decodeReport(args)
	if err == nil {
		t.Fatal("contradictory completion was accepted")
	}
}
func TestGenericWorkerSchemaHasNoMandatoryReviewWorkflow(t *testing.T) {
	parameters := submission.Tool(submission.Options{}).Function.Parameters
	found := false
	for _, field := range parameters.Required {
		if field == "outcome" {
			found = true
		}
	}
	if !found {
		t.Fatal("new workers can omit scheduling outcome")
	}
	fields := parameters.Properties
	if _, ok := fields["findings"]; ok {
		t.Fatal("domain-specific findings leaked into generic schema")
	}
	if _, ok := fields["outcome"]; !ok {
		t.Fatal("generic scheduling outcome missing")
	}
	args := handoffArgs()
	delete(args, "outcome")
	if _, _, err := decodeReport(args); err == nil {
		t.Fatal("missing outcome was accepted")
	}
}

func TestWorkerOptionalEvidence(t *testing.T) {
	report := func(args string) []types.StreamToken {
		return []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{ID: "submit", Name: submitResultToolName, Arguments: args}}}
	}
	short := report(`{"summary":"retry.py sets attempts to 3","outcome":"complete"}`)
	fix := report(`{"evidence":["  attempts = 3  "]}`)
	for _, tc := range []struct {
		name       string
		scripts    [][]types.StreamToken
		wantQuotes int
	}{
		{"inline facts", [][]types.StreamToken{short}, 0},
		{"invalid quotes", [][]types.StreamToken{report(`{"summary":"retry.py sets attempts to 3","outcome":"complete","evidence":null}`), fix}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &scriptedLLM{scripts: tc.scripts}
			result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{ForegroundInterval: DefaultForegroundInterval, Prompt: "check retries", Profile: Profile{Name: "executor"}})
			if err != nil || result.Status != StatusCompleted || result.Handoff == nil || result.Handoff.Summary != "retry.py sets attempts to 3" || len(result.Handoff.Evidence) != tc.wantQuotes || model.calls != len(tc.scripts) {
				t.Fatalf("result=%+v err=%v calls=%d", result, err, model.calls)
			}
			if tc.wantQuotes == 1 && result.Handoff.Evidence[0] != "  attempts = 3  " {
				t.Fatal("quote changed")
			}
			required := model.tools[0][0].Function.Parameters.Required
			if slices.Contains(required, "evidence") || !slices.Contains(required, "outcome") || !slices.Contains(required, "summary") {
				t.Fatal(required)
			}
		})
	}
	model := &scriptedLLM{scripts: [][]types.StreamToken{{{Content: "done"}}, stageHandoff()}}
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "check retries", Profile: Profile{Name: "executor"}})
	if err != nil || result.Status != StatusPartial || model.calls != 2 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	msgs := model.messages[1]
	if strings.Contains(msgs[len(msgs)-1].Content, "next_action") {
		t.Fatal("wrong recovery guidance")
	}
}

func TestHandoffValidationNeverRewritesWorkerFacts(t *testing.T) {
	for _, status := range []string{"passed", "failed", "blocked", "not_run"} {
		t.Run(status, func(t *testing.T) {
			args := handoffArgs()
			args["summary"] = "confirmed data loss on retry, stale writes remain possible"
			check := verificationArgs(status)
			check["evidence"] = "executed, production reachability unverified"
			args["verification_checks"] = []any{check}
			before, _ := json.Marshal(args)
			h, _, err := decodeReport(args)
			if err != nil {
				t.Fatal(err)
			}
			after, _ := json.Marshal(args)
			if string(before) != string(after) {
				t.Fatal("validation mutated original tool-call arguments")
			}
			if h.Summary != args["summary"] || h.Checks[0].Status != status || h.Checks[0].Evidence != check["evidence"] {
				t.Fatalf("reported facts changed: %+v", h)
			}
		})
	}
}

func TestUnfinishedHandoffIsPartialIncludingBudgetFinalization(t *testing.T) {
	for _, limit := range []int{0, 1} {
		t.Run(map[int]string{0: "ordinary submission", 1: "budget finalization"}[limit], func(t *testing.T) {
			completion := []types.StreamToken{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "handoff", Name: submitResultToolName, Arguments: `{"outcome":"continue","next_action":"run remaining regression","summary":"investigation handed off","verification_checks":[{"name":"regression","status":"blocked","evidence":"remaining tests blocked"}],"unfinished":["run remaining regression"]}`}}}
			scripts := [][]types.StreamToken{completion}
			if limit != 0 {
				scripts = append([][]types.StreamToken{{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "inspect", Name: "inspect", Arguments: `{}`}}}}, scripts...)
			}
			var saved string
			result, err := New(Config{LLM: &scriptedLLM{scripts: scripts}, Tools: tools.New(&countingTool{name: "inspect"})}).Run(t.Context(), RunConfig{
				Prompt: "investigate and verify", Profile: Profile{Name: "test", Tools: []string{"inspect"}, MaxSteps: limit},
				SaveContext: func(_ ctxmgr.ManagerSnapshot, status, _ string, _ AttemptUsage) error { saved = status; return nil },
			})
			if err != nil || result.Status != StatusPartial || saved != "partial" {
				t.Fatalf("unfinished work marked complete: result=%+v saved=%q err=%v", result, saved, err)
			}
			if result.Handoff == nil || len(result.Handoff.Unfinished) != 1 {
				t.Fatal("unfinished evidence was lost")
			}
		})
	}
}
