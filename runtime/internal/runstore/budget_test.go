package runstore

import (
	"strings"
	"testing"

	"nekocode/runtime/internal/core"
)

func TestRestoredCacheBudgetAndCurrentIdentity(t *testing.T) {
	s := NewRunStore(100)
	s.Record(core.Event{RunID: "live", Type: core.EventAssistantDelta, Payload: core.DeltaPayload{Delta: "current"}})
	for _, id := range []core.RunID{"old1", "old2", "old3"} {
		s.CacheRestored(core.RunSnapshot{ID: id, Status: core.RunDone, Output: strings.Repeat("x", 4<<20)}, "fixture-revision")
	}
	total := 0
	for _, r := range s.runs {
		total += snapshotBytes(r.snapshot)
	}
	if total > DefaultBytes {
		t.Fatalf("cache exceeded budget: %d", total)
	}
	current, ok := s.Current()
	if !ok || current.ID != "live" {
		t.Fatal("archive changed current run")
	}
	s.CacheRestored(core.RunSnapshot{ID: "interrupted", Status: core.RunRunning, Output: "old"}, "fixture-revision")
	if _, ok := s.Lookup("interrupted"); ok {
		t.Fatal("interrupted archive pinned in live cache")
	}
}

func TestRestoredCacheCannotEvictLiveHistoryUnderBytePressure(t *testing.T) {
	s := NewRunStore(10)
	s.Record(core.Event{RunID: "completed", Type: core.EventRunDone})
	// Streaming can exceed the byte budget until the current run ends.
	s.Record(core.Event{RunID: "active", Type: core.EventAssistantDelta, Payload: core.DeltaPayload{Delta: strings.Repeat("x", DefaultBytes)}})
	s.CacheRestored(core.RunSnapshot{ID: "archive", Status: core.RunDone}, "fixture-revision")
	if _, ok := s.Lookup("archive"); ok {
		t.Fatal("cached an archive while live history exceeded the byte budget")
	}
	if _, ok := s.Lookup("completed"); !ok {
		t.Fatal("reading an archive evicted a live-only completed run")
	}
}
