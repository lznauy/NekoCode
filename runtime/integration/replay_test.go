package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/runtime"
	"nekocode/runtime/internal/recording"
)

// Restore through the public runtime API so replay tests exercise the same
// startup and subscription path as a reconnecting client.
func restoreRun(t *testing.T, event runtime.Event) (*runtime.Runtime, string) {
	t.Helper()
	base := t.TempDir()
	rec, err := recording.NewEventRecorder(base)
	if err != nil {
		t.Fatal(err)
	}
	rec.Record(event)
	path := filepath.Join(rec.RunDir(event.RunID), "events.jsonl")
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	runner := runtime.RunnerFunc(func(context.Context, string, runtime.RunHost) (string, error) {
		t.Error("replay started a new run")
		return "", nil
	})
	rt := runtime.New(runner, runtime.ServiceGroups{})
	t.Cleanup(func() { testutil.Cleanup(t, rt.Close) })
	if err := rt.EnableEventRecording(base); err != nil {
		t.Fatal(err)
	}
	return rt, path
}

func TestReplayCaughtUpCursorDoesNotDuplicateCachedArchive(t *testing.T) {
	rt, _ := restoreRun(t, runtime.Event{Sequence: 1, ID: "evt_1", RunID: "run_7", Type: runtime.EventRunDone, Time: time.Now(), Payload: runtime.RunResult{Output: "done"}})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := rt.ReplayEvents(ctx, runtime.EventFilter{RunID: "run_7", After: 1}); err != nil {
		t.Fatal(err)
	}
	history := rt.EventHistory(runtime.EventFilter{RunID: "run_7"})
	if len(history) != 1 {
		t.Fatalf("caught-up reconnect duplicated archive: got %d events, want 1", len(history))
	}
}

func TestReplayCachedRunSurvivesMissingArchive(t *testing.T) {
	rt, archive := restoreRun(t, runtime.Event{ID: "evt_1", Sequence: 1, RunID: "run_7", Type: runtime.EventRunDone, Time: time.Now(), Payload: runtime.RunResult{Output: "cached"}})
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ch, err := rt.ReplayEvents(ctx, runtime.EventFilter{RunID: "run_7"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case ev, ok := <-ch:
		if !ok || ev.Type != runtime.EventRunDone {
			t.Fatal("cached completion unavailable")
		}
	case <-ctx.Done():
		t.Fatal("cached replay timed out")
	}
}

func TestReplayArchivedOversizedEvent(t *testing.T) {
	rt, _ := restoreRun(t, runtime.Event{ID: "evt_1", Sequence: 1, RunID: "run_7", Type: runtime.EventRunDone, Time: time.Now(), Payload: runtime.RunResult{Output: strings.Repeat("x", 9<<20)}})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := rt.ReplayEvents(ctx, runtime.EventFilter{RunID: "run_7"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case ev, ok := <-ch:
		if !ok || ev.Sequence != 1 {
			t.Fatalf("oversized archived event missing: %+v, open=%v", ev, ok)
		}
		result, ok := ev.Payload.(runtime.RunResult)
		if !ok || len(result.Output) != 9<<20 {
			t.Fatal("archived terminal output was truncated")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("oversized archived event was dropped during replay")
	}
	if len(rt.EventHistory(runtime.EventFilter{RunID: "run_7"})) != 0 {
		t.Fatal("subscriber replay polluted the bounded shared history")
	}
}

func TestEventRecordingImportsSmallHistorySynchronously(t *testing.T) {
	rt, _ := restoreRun(t, runtime.Event{Sequence: 1,

		ID: "evt_1", RunID: "run_7", Type: runtime.EventRunDone, Time: time.Now(),
		Payload: runtime.RunResult{Output: "small history output"},
	})

	// The run store answers immediately…
	snapshot, ok := rt.LookupRun("run_7")
	if !ok || snapshot.Output != "small history output" {
		t.Fatalf("runstore = %#v ok=%v", snapshot, ok)
	}
	// …and so does the event-bus history, without waiting for any tail.
	// The replay channel stays open for live events, so bound the read with
	// a timeout and drain until the restored event shows up.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	events, err := rt.ReplayEvents(ctx, runtime.EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for ev := range events {
		if ev.RunID == "run_7" {
			found = true
			break
		}
	}
	cancel()
	if !found {
		t.Fatal("small history was never imported into the event bus")
	}
}

func TestEventsCarryVersionSequenceAndCursor(t *testing.T) {
	rt := runtime.New(runtime.RunnerFunc(func(context.Context, string, runtime.RunHost) (string, error) {
		return "done", nil
	}), runtime.ServiceGroups{})
	t.Cleanup(func() {
		if err := rt.Close(); err != nil {
			t.Error(err)
		}
	})
	runID, err := rt.StartRun(context.Background(), runtime.Input{Text: "hello", Source: runtime.SourceRef{Kind: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := rt.WaitRun(ctx, runID); err != nil {
		t.Fatal(err)
	}
	history := rt.EventHistory(runtime.EventFilter{RunID: runID})
	if len(history) < 3 {
		t.Fatalf("history = %#v", history)
	}
	for i, event := range history {
		if event.Version != runtime.ProtocolVersion || event.Sequence == 0 {
			t.Fatalf("event %d = %+v", i, event)
		}
		if i > 0 && event.Sequence <= history[i-1].Sequence {
			t.Fatalf("sequence not increasing: %#v", history)
		}
	}
	after := history[len(history)-2].Sequence
	filtered := rt.EventHistory(runtime.EventFilter{RunID: runID, After: after})
	if len(filtered) != 1 || filtered[0].Sequence <= after {
		t.Fatalf("cursor history = %#v", filtered)
	}
}
