package recording

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

func TestRecordedCompactionPreservesTypedSummary(t *testing.T) {
	want := protocol.CompactionEvent{ID: "compact", Status: protocol.CompactionCompleted, Trigger: protocol.CompactionAuto, Summary: "final summary", BeforeTokens: 1000, AfterTokens: 100}
	rec := recordedEventFrom(core.Event{Sequence: 1, Type: core.EventCompaction, Payload: want})
	event, err := rec.Event()
	if err != nil {
		t.Fatal(err)
	}
	got, ok := event.Payload.(protocol.CompactionEvent)
	if !ok || got != want {
		t.Fatalf("replay lost compaction: %#v", event.Payload)
	}
}

func TestDecodeRecordedPayloadRejectsUnknownCompactionState(t *testing.T) {
	_, err := core.DecodeEventPayload(core.EventCompaction, []byte(`{"id":"x","status":"typo","trigger":"auto"}`))
	if err == nil {
		t.Fatal("unknown compaction status was accepted")
	}
}

func TestSafePathPart(t *testing.T) {
	got := safePathPart("../run:1")
	if got != "___run_1" {
		t.Fatalf("safePathPart = %q", got)
	}
}

func TestRecordErrorNilOrEmpty(t *testing.T) {
	var nilRecorder *EventRecorder
	if err := nilRecorder.RecordError(core.Event{Sequence: 1, RunID: "run_1"}); err != nil {
		t.Fatalf("nil recorder should not error: %v", err)
	}

	r := &EventRecorder{}
	if err := r.RecordError(core.Event{Sequence: 1, RunID: ""}); err != nil {
		t.Fatalf("empty core.RunID should not error: %v", err)
	}
}

func TestRecordErrorReportsFailures(t *testing.T) {
	base := t.TempDir()
	r, err := newTestRecorder(t, base)
	if err != nil {
		t.Fatal(err)
	}
	// A regular file obstructing the run directory also fails under root.
	if err := os.MkdirAll(filepath.Dir(r.RunDir("run_1")), 0o700); err != nil {
		t.Fatalf("setup run dir: %v", err)
	}
	if err := os.WriteFile(r.RunDir("run_1"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := r.RecordError(core.Event{Sequence: 1, RunID: "run_1"}); err == nil {
		t.Fatal("expected error for unwritable run dir")
	}
	if err := r.Close(); err == nil {
		t.Fatal("Close should report the earlier write failure")
	}
}

func TestNewEventRecorderCreatesRunDirectoryLazily(t *testing.T) {
	base := t.TempDir()
	recorder, err := newTestRecorder(t, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(recorder.RunDir("run_1")); !os.IsNotExist(err) {
		t.Fatalf("run batch should not exist before its first event: %v", err)
	}
	if err := recorder.RecordError(core.Event{Sequence: 1, RunID: "run_1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(recorder.RunDir("run_1"), "events.jsonl")); err != nil {
		t.Fatal(err)
	}
}

func TestPruneEmptyBatches(t *testing.T) {
	base := t.TempDir()
	emptyRuns := filepath.Join(base, "0000", runsSubdir)
	if err := os.MkdirAll(emptyRuns, 0o700); err != nil {
		t.Fatal(err)
	}
	retained := filepath.Join(base, "0001", runsSubdir, "run_1", "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(retained), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(retained, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	pruneEmptyBatches(base)

	if _, err := os.Stat(emptyRuns); !os.IsNotExist(err) {
		t.Fatalf("empty runs dir was not removed: %v", err)
	}
	if _, err := os.Stat(retained); err != nil {
		t.Fatalf("recorded run was removed: %v", err)
	}
	// Only the recordings are cleaned up; the session directory stays.
	if _, err := os.Stat(filepath.Join(base, "0000")); err != nil {
		t.Fatalf("empty session directory was removed: %v", err)
	}
}

func TestWalkRecordedEventFileDoesNotChaseActiveWriter(t *testing.T) {
	recorder, err := newTestRecorder(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, recorder.Close)
	write := func() {
		t.Helper()
		err := recorder.RecordError(core.Event{Sequence: 1, RunID: "run_1", Type: core.EventInteractionQueue, Payload: core.InteractionQueuePayload{ID: 1, SubAgentID: "child"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	write()
	path := filepath.Join(recorder.RunDir("run_1"), "events.jsonl")
	n := 0
	err = WalkRecordedEventFile(path, func(core.Event) {
		n++
		if n < 5 {
			write()
		}
	})
	if err != nil || n != 1 {
		t.Fatalf("replayed %d events, want the one present at open; err=%v", n, err)
	}
	n = 0
	err = WalkRecordedEventFile(path, func(core.Event) { n++ })
	if err != nil || n != 2 {
		t.Fatalf("next replay saw %d events, want 2; err=%v", n, err)
	}
	n = 0
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = WalkRecordedEventFileContext(ctx, path, func(core.Event) {
		n++
		cancel()
	})
	if !errors.Is(err, context.Canceled) || n != 1 {
		t.Fatalf("cancelled replay visited %d events, err=%v", n, err)
	}
}

func TestOrderedWalkKeepsEqualCursorsStableAndPinsReadSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, f.Close)
	write := func(seq int, id string) {
		t.Helper()
		if _, err := fmt.Fprintf(f, "{\"version\":\"2.0\",\"sequence\":%d,\"id\":%q,\"run_id\":\"run\",\"type\":\"run_started\"}\n", seq, id); err != nil {
			t.Fatal(err)
		}
	}
	write(3, "third")
	if _, err := f.WriteString("\ninvalid JSON\n"); err != nil {
		t.Fatal(err)
	}
	write(1, "first")
	write(1, "also first")
	run := RecordedRun{Path: path}
	var ids []string
	if err := run.WalkOrdered(t.Context(), func(ev core.Event) {
		if len(ids) == 0 {
			write(4, "appended")
		}
		ids = append(ids, ev.ID)
	}); err != nil || !slices.Equal(ids, []string{"first", "also first", "third"}) {
		t.Fatalf("ordered events = %v, %v", ids, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	count := 0
	if err := run.WalkOrdered(ctx, func(core.Event) { count++; cancel() }); !errors.Is(err, context.Canceled) || count != 1 {
		t.Fatalf("cancelled walk visited %d events, err=%v", count, err)
	}
}

func TestListingTracksJournalRevisionAcrossRestores(t *testing.T) {
	root := t.TempDir()
	recorder, err := newTestRecorder(t, root)
	if err != nil {
		t.Fatal(err)
	}
	id := core.RunID("run_1")
	start := time.Date(2025, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := recorder.RecordError(core.Event{RunID: id, Type: core.EventRunDone, Time: start, Sequence: 1}); err != nil {
		t.Fatal(err)
	}
	dir := recorder.RunDir(id)
	recorder.EndRun(id)
	path := filepath.Join(dir, "events.jsonl")
	if _, err := os.Stat(filepath.Join(dir, "list.json")); err != nil {
		t.Fatalf("missing writer index: %v", err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	run := InspectRun(path)
	for step := range 3 {
		when := start.Add(time.Duration(step) * time.Hour)
		if step > 0 {
			// Simulate restoring a different journal with identical size and mtime.
			data := bytes.Replace(original, []byte(start.Format(time.RFC3339)), []byte(when.Format(time.RFC3339)), 1)
			replacement := filepath.Join(dir, "restore.tmp")
			if err := os.WriteFile(replacement, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(replacement, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(replacement, path); err != nil {
				t.Fatal(err)
			}
		}
		if step == 2 {
			run = InspectRun(path) // cold process, previously persisted summary
		}
		if row, ok := run.ListEntry(id); !ok || !row.UpdatedAt.Equal(when) {
			t.Fatalf("step %d: ranking time %v, want %v", step, row.UpdatedAt, when)
		}
	}
}
