package subagent

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	submission "nekocode/agent/subagent/internal/handoff"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/core"
)

func decodeReport(args map[string]any) (Handoff, bool, error) {
	return submission.Options{Foreground: true}.Decode([]core.ToolCallItem{{Name: submitResultToolName, Args: args}}, "")
}

func verificationArgs(status string) map[string]any {
	return map[string]any{"name": "race probe", "status": status, "evidence": "direct helper invocation on one synthetic Manager; production reachability not verified"}
}

func TestHandoffVerificationPreservesOutcomesScopeAndLimitations(t *testing.T) {
	args := handoffArgs()
	checks := []any{}
	for _, status := range []string{"passed", "failed", "blocked", "not_run"} {
		checks = append(checks, verificationArgs(status))
	}
	args["verification_checks"] = checks
	handoff, _, err := decodeReport(args)
	if err != nil {
		t.Fatal(err)
	}
	result := buildHandoffResult(handoff, AttemptUsage{})
	for _, want := range []string{"passed=1; failed=1; blocked=1; not_run=1", "direct helper invocation", "one synthetic Manager", "production reachability not verified", "not proof of full validation"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("missing %q in %s", want, result.Content)
		}
	}
}

func TestStoredReportRetainsMetadataAndLimitations(t *testing.T) {
	const saved = `{"summary":"reviewed","outcome":"complete","risks":["unverified environment"],"verification":"static only","verification_gaps":["no integration tests"],"checks":[{"name":"race probe","method":"static","status":"blocked","entrypoint":"direct invocation","scope":"one Manager","evidence":"test unavailable","limitations":["no fixture"]}]}`
	var handoff Handoff
	if err := json.Unmarshal([]byte(saved), &handoff); err != nil {
		t.Fatal(err)
	}
	result := buildHandoffResult(handoff, AttemptUsage{})
	for _, want := range []string{"unverified environment", "static only", "no integration tests", "blocked=1", "direct invocation", "one Manager", "test unavailable", "no fixture"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("lost %q in %s", want, result.Content)
		}
	}
	handoff.Checks[0].Limitations[0] = "changed"
	handoff.Checks[0].Scope = "changed"
	handoff.Risks[0] = "changed"
	if result.Handoff.Checks[0].Limitations[0] != "no fixture" || result.Handoff.Checks[0].Scope != "one Manager" || result.Handoff.Risks[0] != "unverified environment" {
		t.Fatal("handoff shares mutable verification state")
	}
}

func TestHandoffVerificationRejectsIncompleteOrInvalidChecks(t *testing.T) {
	for _, field := range []string{"name", "status", "evidence"} {
		t.Run(field, func(t *testing.T) {
			check := verificationArgs("passed")
			delete(check, field)
			args := handoffArgs()
			args["verification_checks"] = []any{check}
			if _, _, err := decodeReport(args); err == nil {
				t.Fatal("accepted missing field")
			}
		})
	}
	for _, field := range []string{"method", "entrypoint", "scope", "limitations"} {
		check := verificationArgs("passed")
		check[field] = nil
		args := handoffArgs()
		args["verification_checks"] = []any{check}
		if _, _, err := decodeReport(args); err == nil {
			t.Fatalf("accepted invalid %s", field)
		}
	}
	for _, value := range []any{nil, "passed", []any{"check"}, make([]any, submission.MaxVerificationChecks+1)} {
		args := handoffArgs()
		args["verification_checks"] = value
		if _, _, err := decodeReport(args); err == nil {
			t.Fatalf("accepted invalid checks: %v", value)
		}
	}
	check := verificationArgs("passed")
	check["evidence"] = strings.Repeat("x", 4097)
	args := handoffArgs()
	args["verification_checks"] = []any{check}
	if _, _, err := decodeReport(args); err == nil {
		t.Fatal("accepted unbounded evidence")
	}
}

func TestUncheckedHandoffDoesNotImplyValidationPassed(t *testing.T) {
	handoff, _, err := decodeReport(handoffArgs())
	if err != nil {
		t.Fatal(err)
	}
	text := buildHandoffResult(handoff, AttemptUsage{}).Content
	if !strings.Contains(text, "Not reported. Do not infer verification passed") {
		t.Fatal("unchecked completion implies clean validation")
	}
}

func TestEnginePersistsVerificationGapsWithoutFailingHandoff(t *testing.T) {
	args := handoffArgs()
	args["verification_checks"] = []any{verificationArgs("blocked")}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	model := &scriptedLLM{scripts: [][]types.StreamToken{{{ToolCallDelta: &types.ToolCallDelta{Index: 0, ID: "handoff", Name: submitResultToolName, Arguments: string(raw)}}}}}
	saved := ""
	result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "review", Profile: Profile{Name: "executor"}, SaveContext: func(_ ctxmgr.ManagerSnapshot, status, output string, _ AttemptUsage) error {
		if status == "completed" {
			saved = output
		}
		return nil
	}})
	if err != nil || result.Status != StatusCompleted {
		t.Fatalf("blocked verification confused with failed execution: %+v %v", result, err)
	}
	if saved != result.Content || !strings.Contains(saved, "blocked=1") || !strings.Contains(saved, "production reachability not verified") {
		t.Fatalf("durable handoff lost verification gaps: %s", saved)
	}
}

func TestMinimalVerificationCheckNeedsNoMetadataRepair(t *testing.T) {
	if fields := submission.Tool(submission.Options{}).Function.Parameters.Properties["verification_checks"].Items.Required; !slices.Equal(fields, []string{"name", "status", "evidence"}) {
		t.Fatalf("unexpected required fields: %v", fields)
	}
	for _, status := range []string{"passed", "failed", "blocked", "not_run"} {
		t.Run(status, func(t *testing.T) {
			raw := map[string]any{"name": "build", "status": status, "evidence": "build log: " + status}
			args := handoffArgs()
			args["verification_checks"] = []any{raw}
			if _, _, err := decodeReport(args); err != nil {
				t.Fatal(err)
			}
			report, _ := json.Marshal(args)
			model := &scriptedLLM{scripts: [][]types.StreamToken{{{ToolCallDelta: &types.ToolCallDelta{ID: "report", Name: submitResultToolName, Arguments: string(report)}}}}}
			result, err := New(Config{LLM: model, Tools: tools.New()}).Run(t.Context(), RunConfig{Prompt: "report build", Profile: Profile{Name: "executor"}})
			if err != nil || model.calls != 1 || result.Handoff == nil || len(result.Handoff.Checks) != 1 {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			c := result.Handoff.Checks[0]
			if c.Status != status || c.Method != "unspecified" || c.Scope != "" || c.Entrypoint != "" || len(c.Limitations) != 0 || strings.Contains(result.Content, "Entrypoint:") || strings.Contains(result.Content, "Scope:") {
				t.Fatal(result.Content)
			}
		})
	}
}

func handoffArgs() map[string]any {
	return map[string]any{"outcome": "complete", "summary": "done", "unfinished": []any{}}
}

func TestHandoffEvidenceIDsAreOptionalBoundedAndCloned(t *testing.T) {
	id := "evidence.2." + strings.Repeat("a", 64)
	for _, value := range []any{nil, []any{id}} {
		args := handoffArgs()
		if value != nil {
			args["evidence_ids"] = value
		}
		handoff, submitted, err := decodeReport(args)
		if err != nil || !submitted {
			t.Fatalf("%+v %v", handoff, err)
		}
		if value != nil {
			result := buildHandoffResult(handoff, AttemptUsage{})
			handoff.EvidenceIDs[0] = "mutation"
			if result.Handoff.EvidenceIDs[0] != id || !strings.Contains(result.Content, id) {
				t.Fatal("lost handoff IDs")
			}
		}
	}
	tooMany := make([]any, MaxEvidenceIDs+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("evidence.%d.%s", i+1, strings.Repeat("b", 64))
	}
	for _, value := range []any{nil, "not array", []any{id, id}, []any{"/private/path"}, []any{"evidence.00." + strings.Repeat("a", 64)}, tooMany} {
		args := handoffArgs()
		args["evidence_ids"] = value
		if _, _, err := decodeReport(args); err == nil {
			t.Fatalf("accepted invalid IDs: %v", value)
		}
	}
}
