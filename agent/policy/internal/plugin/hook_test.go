package plugin

import (
	"os"
	"strings"
	"testing"

	"nekocode/agent/policy/contract"
	"nekocode/protocol"
)

func TestValidatePluginOutputRejectsSchemaFailures(t *testing.T) {
	err := validatePluginOutput([]byte(`{"type":"object","required":["name"]}`), `{"age":1}`)
	if err == nil {
		t.Fatal("missing required field should fail")
	}
	if !strings.Contains(err.Error(), "schema validation failed") {
		t.Fatalf("error = %q, want schema validation failure", err.Error())
	}
}

func TestRunFirstPluginActionRejectsUnsupportedActionTypes(t *testing.T) {
	got := runPluginActions(t.TempDir(), "PreToolUse", Event{Point: string(contract.PreToolUse)}, []hookAction{{Type: "unknown", Command: "echo bad"}})
	if got == nil || got.Err == nil {
		t.Fatalf("unsupported action result = %+v, want error", got)
	}
}

func TestFailureHookSeesNonzeroProcessExit(t *testing.T) {
	spec, _ := contract.PostToolUse.Spec()
	spec.Name = "PostToolUseFailure"
	h, err := makePluginHook(eventSpec{PointSpec: spec, failureOnly: true}, "plugin:test", t.TempDir(), eventHook{Hooks: []hookAction{{Type: "js", Code: "({hints:[{content:JSON.stringify([event.error,event.process.exit_code])}]})"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{0, 7} {
		got := h.On(Event{Tool: "shell", Process: protocol.ProcessObservation{State: "exited", ExitCode: code, ExitCodeKnown: true}})
		if code == 0 && got != nil {
			t.Fatalf("successful process triggered failure hook: %+v", got)
		}
		if code != 0 && (got == nil || got.Err != nil || len(got.Hints) == 0 || got.Hints[0].Content != "[false,7]") {
			t.Fatalf("unexpected failure hook result: %+v", got)
		}
	}
}

func TestPluginSessionStartRunsOnce(t *testing.T) {
	root := t.TempDir()
	hooksJSON := `{
		"version":1,"SessionStart": [{
			"matcher": ".*",
			"hooks": [{"type": "command", "command": "echo started", "output_format":"text"}]
		}]
	}`
	if err := os.WriteFile(root+"/hooks.json", []byte(hooksJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(root, "hooks.json")
	if err != nil {
		t.Fatal(err)
	}

	if len(loaded) != 1 {
		t.Fatalf("loaded %d hooks, want 1", len(loaded))
	}
	if !loaded[0].Once {
		t.Fatal("SessionStart hook should be marked once")
	}
	if got := loaded[0].On(Event{}); got == nil || len(got.Hints) == 0 {
		t.Fatalf("SessionStart hook result = %+v, want hint", got)
	}
}

func TestCompileMatcher(t *testing.T) {
	for _, tc := range []struct {
		pattern, tool string
		want          bool
	}{
		{"", "anytool", true},
		{".*", "anytool", true},
		{"web_.*", "web_search", true},
		{"read", "read", true},
		{"read", "write", false},
		{"read|write", "write", true},
		{"read|write", "overwrite", false},
		{"read_(file|dir)", "read_file", true},
		{"read_(file|dir)", "read_dir", true},
	} {
		t.Run(tc.pattern+"/"+tc.tool, func(t *testing.T) {
			matcher, err := compileMatcher(tc.pattern)
			if err != nil {
				t.Fatal(err)
			}
			if got := matcher.MatchString(tc.tool); got != tc.want {
				t.Fatalf("match=%v, want %v", got, tc.want)
			}
		})
	}
	if _, err := compileMatcher("["); err == nil {
		t.Fatal("invalid pattern accepted")
	}
}
