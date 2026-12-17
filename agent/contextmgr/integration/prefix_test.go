package integration_test

import (
	"reflect"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/provider/types"
)

func TestHistoricalDataResumePreservesRequestAndCacheBaseline(t *testing.T) {
	first := contextmgr.New(contextmgr.Config{SystemPrompt: "rules"})
	first.Restore(contextmgr.ManagerSnapshot{SystemPrompt: "rules", Memory: "memory", Archive: "archive", Messages: []types.Message{{Role: "user", Content: "request"}}})
	request := first.BuildRequest(contextmgr.ModelRequest{})
	snapshot := first.Snapshot()
	restored := contextmgr.New(contextmgr.Config{})
	restored.Restore(snapshot)
	if got := restored.BuildRequest(contextmgr.ModelRequest{}); !reflect.DeepEqual(got, request) {
		t.Fatal("restoring plain stored fields changed historical data projection")
	}
	if parts := restored.PrefixDiagnostics().ChangedParts; !reflect.DeepEqual(parts, []string{"tail/provider"}) {
		t.Fatalf("unchanged restored data invalidated cache: %v", parts)
	}
	legacy := snapshot
	legacy.PrefixBaseline = contextmgr.PrefixBaseline{System: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Tools: snapshot.PrefixBaseline.Tools}
	restored.Restore(legacy)
	restored.BuildRequest(contextmgr.ModelRequest{})
	if !reflect.DeepEqual(restored.PrefixDiagnostics().ChangedParts, []string{"system"}) {
		t.Fatalf("old system baseline must report a one-time head change: %v", restored.PrefixDiagnostics().ChangedParts)
	}
}

// A resumed session must report why its first request missed instead of a bare
// cold-start: the persisted baseline carries the previous request's head.
func TestPrefixBaselineRoundTrip(t *testing.T) {
	request := contextmgr.ModelRequest{Tools: []types.ToolDef{{Type: "function", Function: types.FunctionDef{Name: "read"}}}}

	first := contextmgr.New(contextmgr.Config{SystemPrompt: "stable prompt"})
	first.Add("user", "hello")
	first.BuildRequest(request)

	baseline := first.Snapshot().PrefixBaseline
	if baseline.System == "" || baseline.Tools == "" {
		t.Fatalf("baseline not captured: %+v", baseline)
	}

	history := first.Snapshot().Messages

	// The head is reproduced byte for byte, so a resumed call reports no
	// change: any miss can only have come from the provider's tail or its
	// cache TTL, never from our prefix.
	same := contextmgr.New(contextmgr.Config{SystemPrompt: "stable prompt"})
	same.Restore(contextmgr.ManagerSnapshot{SystemPrompt: "stable prompt", Messages: history, PrefixBaseline: baseline})
	same.BuildRequest(request)
	if parts := same.PrefixDiagnostics().ChangedParts; !reflect.DeepEqual(parts, []string{"tail/provider"}) {
		t.Fatalf("identical head reported as changed: %v", parts)
	}

	// A different head is a real epoch and must be attributed as one.
	changed := contextmgr.New(contextmgr.Config{SystemPrompt: "different prompt"})
	changed.Restore(contextmgr.ManagerSnapshot{SystemPrompt: "different prompt", Messages: history, PrefixBaseline: baseline})
	changed.BuildRequest(request)
	if parts := changed.PrefixDiagnostics().ChangedParts; len(parts) != 1 || parts[0] != "system" {
		t.Fatalf("changed head parts = %v, want [system]", parts)
	}
}

func TestPrefixColdStart(t *testing.T) {
	for _, tc := range []struct {
		name     string
		snapshot *contextmgr.ManagerSnapshot
	}{
		{"fresh session", nil},
		{"missing baseline", &contextmgr.ManagerSnapshot{SystemPrompt: "prompt"}},
		{"malformed digest", &contextmgr.ManagerSnapshot{
			SystemPrompt:   "prompt",
			PrefixBaseline: contextmgr.PrefixBaseline{System: "not-hex", Tools: "00ff"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := contextmgr.New(contextmgr.Config{SystemPrompt: "prompt"})
			if tc.snapshot != nil {
				m.Restore(*tc.snapshot)
			}
			m.BuildRequest(contextmgr.ModelRequest{})
			if parts := m.PrefixDiagnostics().ChangedParts; len(parts) != 1 || parts[0] != "cold-start" {
				t.Fatalf("first call parts = %v, want [cold-start]", parts)
			}
		})
	}
}

// A reloaded process has no turn of its own yet, so /context must fall back to
// the turn recorded in the session instead of going blank.
func TestRestoredTurnReportedUntilLiveTurnStarts(t *testing.T) {
	request := contextmgr.ModelRequest{Tools: []types.ToolDef{{Type: "function", Function: types.FunctionDef{Name: "read"}}}}

	first := contextmgr.New(contextmgr.Config{SystemPrompt: "prompt"})
	first.Add("user", "hello")
	first.BuildRequest(request)
	first.RecordModelUsage(types.StreamUsage{
		PromptTokens: 1_000, CacheHitTokens: 800, CacheMissTokens: 200, CacheUsageReported: true,
	})

	snap := first.Snapshot()
	if snap.PrefixTurn == nil {
		t.Fatal("live turn was not captured")
	}
	if got := *snap.PrefixTurn; got.Requests != 1 || got.HitTokens != 800 || got.MissTokens != 200 || got.PeakMiss.MissTokens != 200 {
		t.Fatalf("persisted turn = %+v", got)
	}

	second := contextmgr.New(contextmgr.Config{SystemPrompt: "prompt"})
	second.Restore(snap)

	report := second.Report()
	if report.PrefixTurn.Requests != 0 {
		t.Fatalf("fresh process invented a live turn: %+v", report.PrefixTurn)
	}
	if got := report.SavedTurn; got.Requests != 1 || got.HitTokens != 800 || got.MissTokens != 200 {
		t.Fatalf("saved turn not reported = %+v", got)
	}

	// Saving before the first post-reload turn must not blank the slot.
	resaved := second.Snapshot()
	if resaved.PrefixTurn == nil || resaved.PrefixTurn.Requests != 1 {
		t.Fatalf("re-save lost the saved turn: %+v", resaved.PrefixTurn)
	}

	// This process's own turn takes over once it exists.
	second.BuildRequest(request)
	second.RecordModelUsage(types.StreamUsage{
		PromptTokens: 100, CacheHitTokens: 10, CacheMissTokens: 90, CacheUsageReported: true,
	})
	report = second.Report()
	if got := report.PrefixTurn; got.Requests != 1 || got.HitTokens != 10 || got.MissTokens != 90 {
		t.Fatalf("live turn = %+v", got)
	}
	if !report.SavedTurn.IsZero() {
		t.Fatalf("saved turn still reported alongside a live turn: %+v", report.SavedTurn)
	}
}

// A session with no recorded turn must not forge one.
func TestRestoreWithoutTurnReportsNothing(t *testing.T) {
	m := contextmgr.New(contextmgr.Config{SystemPrompt: "prompt"})
	m.Restore(contextmgr.ManagerSnapshot{SystemPrompt: "prompt"})
	if got := m.Report().SavedTurn; !got.IsZero() {
		t.Fatalf("saved turn = %+v, want zero", got)
	}
	if m.Snapshot().PrefixTurn != nil {
		t.Fatal("snapshot invented a turn")
	}
}
