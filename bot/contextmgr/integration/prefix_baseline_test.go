package integration_test

import (
	"reflect"
	"testing"

	"nekocode/bot/contextmgr"
	"nekocode/bot/provider/types"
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

// Without a usable baseline (fresh session, or a session saved before this was
// recorded) the first call stays a cold start.
func TestPrefixBaselineAbsentStaysColdStart(t *testing.T) {
	m := contextmgr.New(contextmgr.Config{SystemPrompt: "prompt"})
	m.BuildRequest(contextmgr.ModelRequest{})
	if parts := m.PrefixDiagnostics().ChangedParts; len(parts) != 1 || parts[0] != "cold-start" {
		t.Fatalf("first call parts = %v, want [cold-start]", parts)
	}

	restored := contextmgr.New(contextmgr.Config{SystemPrompt: "prompt"})
	restored.Restore(contextmgr.ManagerSnapshot{SystemPrompt: "prompt"})
	restored.BuildRequest(contextmgr.ModelRequest{})
	if parts := restored.PrefixDiagnostics().ChangedParts; len(parts) != 1 || parts[0] != "cold-start" {
		t.Fatalf("restored without baseline parts = %v, want [cold-start]", parts)
	}
}

// A malformed persisted digest must not invent a baseline.
func TestPrefixBaselineRejectsMalformedDigest(t *testing.T) {
	m := contextmgr.New(contextmgr.Config{SystemPrompt: "prompt"})
	m.Restore(contextmgr.ManagerSnapshot{
		SystemPrompt:   "prompt",
		PrefixBaseline: contextmgr.PrefixBaseline{System: "not-hex", Tools: "00ff"},
	})
	m.BuildRequest(contextmgr.ModelRequest{})
	if parts := m.PrefixDiagnostics().ChangedParts; len(parts) != 1 || parts[0] != "cold-start" {
		t.Fatalf("malformed baseline parts = %v, want [cold-start]", parts)
	}
}
