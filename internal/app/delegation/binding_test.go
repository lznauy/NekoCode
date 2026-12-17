package delegation

import (
	"slices"
	"testing"

	"nekocode/protocol"
)

func TestBackgroundBindingsPreserveSavedAuthority(t *testing.T) {
	// Captured from the original per-mode WorkerScope encoding.
	const (
		manual  = "worker-workspace/v2:v1:aaf173fc7396d4b1d8b55dd2c8b8ed27190cfec5bc147a5e12d915dba83b44e5"
		auto    = "worker-workspace/v2:v1:a0bb30856c14dd2bc282ecedecb14e000a075aaadc76bab9f273aca763b3c587"
		full    = "worker-workspace/v2:v1:35570e08701e59c439f2cb60705f0b4ba4f708418aa5d55f8a7c2549a7594e87"
		unknown = "worker-workspace/v2:v1:d738b2e15c348430f487729860a2bcc5c768230a72f903a5383068537fa3dfb9"
	)
	access := protocol.AccessObservation{Schema: 1, PlanMode: true, GrantsHash: "grants", RulesHash: "rules", WorkspaceHash: "workspace"}
	for _, tc := range []struct {
		mode, current string
		lower         []string
	}{
		{"manual", manual, nil},
		{"auto", auto, []string{manual}},
		{"full", full, []string{manual, auto}},
		{"unknown", unknown, nil},
	} {
		access.Mode = tc.mode
		for _, resume := range []bool{false, true} {
			want := tc.lower
			if !resume {
				want = nil
			}
			got, lower := BackgroundBindings("v1:task", access, nil, resume)
			if got != tc.current || !slices.Equal(lower, want) {
				t.Fatalf("mode=%s resume=%v current=%q compatible=%v", tc.mode, resume, got, lower)
			}
		}
	}
	access.Mode = "full"
	access.StoreUnavailable = true
	if got, lower := BackgroundBindings("v1:task", access, nil, true); got != "" || len(lower) > 0 {
		t.Fatal("unreadable permissions produced a reusable binding")
	}
}
