package handoff

import (
	"crypto/sha256"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestVerificationSchemaDoesNotExposeValidatorState(t *testing.T) {
	repair := Tool(Options{Correction: &Correction{fields: fieldErrors{{0, "status", "invalid"}}}})
	statuses := repair.Function.Parameters.Properties["verification_checks[0].status"].Enum
	original := statuses[0]
	defer func() { statuses[0] = original }()
	statuses[0] = "modified"
	normal := Tool(Options{})
	if got := normal.Function.Parameters.Properties["verification_checks"].Items.Properties["status"].Enum[0]; got != original {
		t.Error("repair schema changed a later tool definition")
	}
	if _, issues := decodeVerificationCheck(0, map[string]any{"status": "modified", "name": "test", "evidence": "output"}); len(issues) == 0 {
		t.Error("repair schema changed accepted verification statuses")
	}
}

func TestSparseCheckRepairProtectsValidatedEvidence(t *testing.T) {
	first := map[string]any{"evidence": "before", "status": "failed"}
	second := map[string]any{"evidence": "after", "status": "unknown"}
	c := Correction{draft: map[string]any{"verification_checks": []any{first, second}}, fields: fieldErrors{{1, "status", "invalid"}}}
	for _, rows := range [][]any{
		{map[string]any{"evidence": "replaced"}, map[string]any{"status": "blocked"}},
		{map[string]any{}, map[string]any{"status": "blocked", "evidence": "replaced"}},
		{map[string]any{}, map[string]any{}},
		{map[string]any{}, map[string]any{"status": "blocked"}, map[string]any{}},
	} {
		if _, err := c.merge(map[string]any{"verification_checks": rows}); err == nil {
			t.Fatalf("accepted %v", rows)
		}
	}
	for _, bad := range []map[string]any{
		{"verification_checks[1].status": "blocked", "verification_checks[0].evidence": "rewrite"},
		{"verification_checks[0].status": "blocked"},
		{"verification_checks": []any{map[string]any{"status": "blocked"}}},
	} {
		if _, err := c.merge(bad); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	result, err := c.merge(map[string]any{"verification_checks[1].status": "blocked"})
	if err != nil {
		t.Fatal(err)
	}
	got := result["verification_checks"].([]any)
	if !reflect.DeepEqual(got[0], first) || got[1].(map[string]any)["evidence"] != "after" || got[1].(map[string]any)["status"] != "blocked" || second["status"] != "unknown" {
		t.Fatal(result, c.draft)
	}
}

func TestRepairSchemaIsScopedToRejectedFields(t *testing.T) {
	first := Tool(Options{ReviewOnly: true, Correction: &Correction{fields: fieldErrors{{-1, "summary", "missing"}}}})
	second := Tool(Options{Foreground: true, Correction: &Correction{fields: fieldErrors{{2, "status", "invalid"}}}})
	if len(first.Function.Parameters.Properties) != 1 || first.Function.Parameters.Properties["summary"].Type != "string" || len(second.Function.Parameters.Properties) != 1 {
		t.Fatal("repair exposed unrelated fields")
	}
	keys := second.Function.Parameters.Properties
	if len(keys) != 1 || keys["verification_checks[2].status"].Type != "string" {
		t.Fatal("status repair exposed unrelated properties")
	}
	whole := Tool(Options{Correction: &Correction{fields: fieldErrors{{1, "", "invalid"}}}})
	if whole.Function.Parameters.Properties["verification_checks[1]"].Properties["name"].Type != "string" {
		t.Fatal("malformed row needs the full check schema")
	}
	normal := Tool(Options{Foreground: true})
	repair, _ := json.Marshal(first)
	full, _ := json.Marshal(normal)
	if len(repair) >= len(full) {
		t.Fatalf("repair schema %d bytes exceeds full report schema %d", len(repair), len(full))
	}
	t.Logf("serialized tool definitions: repair %d bytes, full report %d bytes", len(repair), len(full))
	params := first.Function.Parameters
	legacy := Tool(Options{Correction: &Correction{fields: fieldErrors{{-1, "verification", "invalid"}}}})
	if len(legacy.Function.Parameters.Properties) != 0 || !slices.Equal(params.Required, []string{"summary"}) {
		t.Fatal("unexpected repair fields")
	}
	if len(normal.Function.Parameters.Properties["verification_checks"].Items.Required) != 3 {
		t.Fatal("repair changed the normal check requirements")
	}
}

func TestRepairUsesOnlyTheCurrentRoleContract(t *testing.T) {
	for _, cfg := range []Options{{ReviewOnly: true}, {}, {Foreground: true}} {
		normal := Tool(cfg).Function.Parameters
		for name, want := range normal.Properties {
			cfg.Correction = &Correction{fields: fieldErrors{{-1, name, "invalid"}}}
			got := Tool(cfg).Function.Parameters
			want.Description = ""
			if !reflect.DeepEqual(got.Properties[name], want) || len(got.Properties) != 1 || !slices.Equal(got.Required, []string{name}) {
				t.Fatalf("unexpected repair for %s: %+v", name, got)
			}
		}
	}
}

func TestIndexedCorrectionMapsMultipleErrorsToOneRow(t *testing.T) {
	first := map[string]any{"status": "blocked", "evidence": "preserve"}
	draft := map[string]any{"verification_checks": []any{first, map[string]any{"name": "second"}, first, map[string]any{"name": "fourth"}}}
	c := Correction{draft: draft, fields: fieldErrors{{1, "status", "missing"}, {1, "evidence", "missing"}, {3, "status", "missing"}}}
	out, err := c.merge(map[string]any{"verification_checks[3].status": "blocked", "verification_checks[1].status": "failed", "verification_checks[1].evidence": "exit 1"})
	if err != nil {
		t.Fatal(err)
	}
	rows := out["verification_checks"].([]any)
	if rows[1].(map[string]any)["evidence"] != "exit 1" || rows[3].(map[string]any)["status"] != "blocked" || !reflect.DeepEqual(rows[0], first) || !reflect.DeepEqual(rows[2], first) {
		t.Fatal(rows)
	}
}

func TestCorrectionOfMalformedRowPreservesAcceptedEvidence(t *testing.T) {
	rows := []any{"invalid", map[string]any{"evidence": "saved"}}
	c := Correction{draft: map[string]any{"verification_checks": rows}, fields: fieldErrors{{0, "", "invalid"}, {1, "name", "missing"}}}
	patch := map[string]any{"verification_checks[0]": map[string]any{"name": "build", "evidence": "missing compiler", "status": "blocked"}}
	if _, err := c.merge(patch); err == nil {
		t.Fatal("accepted incomplete correction")
	}
	patch["verification_checks[1].name"] = "static"
	patch["verification_checks[1].evidence"] = "replacement"
	if _, err := c.merge(patch); err == nil {
		t.Fatal("accepted evidence replacement")
	}
	delete(patch, "verification_checks[1].evidence")
	out, err := c.merge(patch)
	if err != nil {
		t.Fatal(err)
	}
	fixed := out["verification_checks"].([]any)
	if len(out) != 1 || !reflect.DeepEqual(fixed[0], patch["verification_checks[0]"]) || fixed[1].(map[string]any)["evidence"] != "saved" || rows[0] != "invalid" || len(rows[1].(map[string]any)) != 1 {
		t.Fatalf("draft=%v merged=%v", rows, out)
	}
}

func TestCheckCorrectionLimitsDraftExcerpts(t *testing.T) {
	c := Correction{
		draft: map[string]any{
			"summary": "unrelated summary", "next_action": "unrelated action",
			"verification_checks": []any{
				map[string]any{"name": "compile"},
				map[string]any{"name": "lint"},
				map[string]any{"name": "unrelated check"},
			},
		},
		fields: fieldErrors{
			{check: 0, name: "status"}, {check: 1, name: "status"}, {check: 0, name: "evidence"},
		},
	}
	messages, isolated := c.Messages()
	if !isolated || len(messages) != 2 || messages[0].Role != "system" {
		t.Fatal("field repair requires isolated instructions")
	}
	got := messages[1].Content
	if strings.Contains(got, "unrelated") ||
		strings.Count(got, "compile") != 1 || strings.Count(got, "lint") != 1 ||
		!strings.Contains(got, "verification_checks[0].evidence") {
		t.Fatalf("unexpected correction context %q", got)
	}
}

func TestCompactCheckRepairsExcludeUndeclaredMetadata(t *testing.T) {
	row := verificationChecksSchema().Items
	if len(row.Properties) != 3 {
		t.Fatalf("unexpected model fields: %v", row.Properties)
	}
	for _, name := range row.Required {
		if row.Properties[name].Type != "string" {
			t.Fatal(name)
		}
	}
	for _, key := range []string{"method", "scope", "entrypoint", "limitations"} {
		field := fieldError{0, key, "legacy repair"}
		props, keys := fieldErrors{field}.schema(Options{}.properties())
		if len(props) != 0 || len(keys) != 0 {
			t.Fatal(key)
		}
	}
}

func TestSummaryRepairKeepsTaskContext(t *testing.T) {
	c := Correction{fields: fieldErrors{{-1, "outcome", "invalid"}, {-1, "summary", "missing"}}}
	messages, isolated := c.Messages()
	if isolated || len(messages) != 1 || messages[0].Role != "user" || !strings.Contains(messages[0].Content, "Write summary as the answer") {
		t.Fatalf("summary repair lost task context: isolated=%t messages=%+v", isolated, messages)
	}
}

func TestRejectedCheckFieldCannotReopenOtherEvidence(t *testing.T) {
	huge := strings.Repeat("x", 32<<10)
	for _, tc := range []struct {
		field      string
		bad, fixed any
	}{
		{"status", huge, "blocked"},
		{"name", huge, "tests"},
		{"evidence", huge, "build failed"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			first := map[string]any{"name": "build", "status": "failed", "evidence": "compiler error"}
			second := map[string]any{"name": "tests", "status": "blocked", "evidence": "build failed"}
			second[tc.field] = tc.bad
			draft := map[string]any{"summary": "Build failed", "outcome": "complete", "verification_checks": []any{first, second}}
			_, issues := decodeHandoff(draft)
			c := Repair(nil, issues, draft, "")
			key := "verification_checks[1]." + tc.field
			if c == nil || !slices.Equal(Tool(Options{Correction: c}).Function.Parameters.Required, []string{key}) {
				t.Fatalf("expected only %s to reopen, got %v", key, issues)
			}
			if _, err := c.merge(map[string]any{"verification_checks": []any{}}); err == nil {
				t.Fatal("accepted deletion of all evidence")
			}
			merged, err := c.merge(map[string]any{key: tc.fixed})
			if err != nil {
				t.Fatal(err)
			}
			report, issues := decodeHandoff(merged)
			if len(issues) != 0 || len(report.Checks) != 2 || report.Checks[0].Status != "failed" || report.Checks[0].Evidence != "compiler error" || report.Checks[1].Status != "blocked" || !reflect.DeepEqual(second[tc.field], tc.bad) {
				t.Fatalf("repaired checks=%+v errors=%v", report.Checks, issues)
			}
		})
	}
}

func TestVerificationCheckByteLimitAfterRepair(t *testing.T) {
	row := map[string]any{"name": "a", "evidence": "b", "status": "invalid"}
	// Count UTF-8 bytes, including the repaired status. Keep each field
	// below its own limit while testing the total at the boundary.
	rows := []any{row}
	for range 8 {
		rows = append(rows, map[string]any{"name": "x", "status": "failed", "evidence": strings.Repeat("界", 1331)})
	}
	for _, extra := range []int{0, 1} {
		row["evidence"] = strings.Repeat("x", (32<<10)-8*4000-len("afailed")+extra)
		draft := map[string]any{"verification_checks": rows}
		_, issues := optionalVerificationChecks(draft)
		if len(issues) != 1 || issues[0].path() != "verification_checks[0].status" {
			t.Fatalf("unrelated fields reopened: %v", issues)
		}
		c := Repair(nil, issues, draft, "")
		merged, err := c.merge(map[string]any{"verification_checks[0].status": "failed"})
		if err != nil {
			t.Fatal(err)
		}
		_, issues = optionalVerificationChecks(merged)
		if (len(issues) > 0) != (extra > 0) || extra > 0 && !issues.hasTopLevel("verification_checks") {
			t.Fatalf("extra=%d errors=%v", extra, issues)
		}
	}
}

// Measure the serialized tool only. Provider framing, prompts and responses
// are outside this comparison. Keep wording changes visible without freezing it.
func TestReportToolSurface(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options Options
		fields  int
	}{
		{"background_read", Options{ReviewOnly: true}, 4},
		{"background_write", Options{}, 6},
		{"foreground", Options{Foreground: true}, 8},
		{"saved_answer", Options{SavedReport: "saved"}, 6},
		{"summary_repair", Options{Correction: &Correction{fields: fieldErrors{{-1, "summary", "missing"}}}}, 1},
		{"name_repair", Options{Correction: &Correction{fields: fieldErrors{{0, "name", "missing"}}}}, 1},
		{"status_repair", Options{Correction: &Correction{fields: fieldErrors{{0, "status", "missing"}}}}, 1},
		{"evidence_repair", Options{Correction: &Correction{fields: fieldErrors{{0, "evidence", "missing"}}}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := Tool(tc.options)
			raw, err := json.Marshal(def)
			if err != nil {
				t.Fatal(err)
			}
			fields := len(def.Function.Parameters.Properties)
			t.Logf("fields=%d bytes=%d sha256=%x", fields, len(raw), sha256.Sum256(raw))
			if fields != tc.fields {
				t.Fatalf("want %d fields, got %d", tc.fields, fields)
			}
		})
	}
}
