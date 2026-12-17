package task

import (
	"crypto/sha256"
	"encoding/json"
	"testing"

	"nekocode/tools/core"
)

// Measure the provider-facing definition separately from task execution.
func TestSubmitToolSurface(t *testing.T) {
	tool := NewSubmitTool()
	def := core.ToToolDefs([]core.Descriptor{{
		Name: tool.Name(), Description: tool.Description(), Parameters: tool.Parameters(),
	}})[0]
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	props := def.Function.Parameters.Properties
	t.Logf("fields=%d bytes=%d sha256=%x", len(props), len(raw), sha256.Sum256(raw))
	if len(props) != 12 {
		t.Fatalf("expected 12 task_submit fields, got %d", len(props))
	}
	for _, value := range props["review_policy"].Enum {
		spec, err := parseTaskSpec(map[string]any{"prompt": "review", "review_policy": value}, backgroundTask)
		if err != nil || spec.ReviewPolicy != value {
			t.Fatalf("advertised policy %q parsed as %q: %v", value, spec.ReviewPolicy, err)
		}
	}
}

func TestSubmitDependencyBoundaries(t *testing.T) {
	refs := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	for _, tc := range []struct {
		name      string
		options   map[string]any
		wantError string
	}{
		{"combined limit", map[string]any{"inputs": refs[:7], "after": []string{"upstream"}}, ""},
		{"over limit", map[string]any{"inputs": refs, "after": []string{"upstream"}}, "at most 8 dependencies and result references combined"},
		{"fork without dependencies", map[string]any{"fork_from": "source"}, ""},
		{"fork explicit empty", map[string]any{"fork_from": "source", "after": []any{}}, "fork_from cannot combine with after; pass completed inputs explicitly"},
		{"fork null", map[string]any{"fork_from": "source", "after": nil}, "after must be an array"},
		{"fork resume conflict first", map[string]any{"fork_from": "source", "resume_id": "old", "after": []string{"x"}}, "fork_from and resume_id are mutually exclusive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := tc.options
			args["prompt"] = "inspect"
			args["isolation"] = "shared"
			_, err := parseTaskSpec(args, backgroundTask)
			if err == nil && tc.wantError != "" || err != nil && err.Error() != tc.wantError {
				t.Fatalf("got %v, want %q", err, tc.wantError)
			}
		})
	}
}
