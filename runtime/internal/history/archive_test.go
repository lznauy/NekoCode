package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/recording"
	"nekocode/runtime/internal/runstore"
)

func TestSplitSessionCleanupJournalSurvivesRestartAndReplay(t *testing.T) {
	root := t.TempDir()
	id := core.RunID("run_7_544a89f2-874b-46c3-86c6-fd546eeaafa7")
	before := time.Now().Add(-time.Hour)
	store := func(session string, at time.Time, events ...core.Event) string {
		t.Helper()
		dir := filepath.Join(root, session, "runs", string(id))
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		for _, ev := range events {
			ev.Version, ev.RunID, ev.Time = core.ProtocolVersion, id, at
			if err := json.NewEncoder(&buf).Encode(ev); err != nil {
				t.Fatal(err)
			}
		}
		path := filepath.Join(dir, "events.jsonl")
		if err := os.WriteFile(path, buf.Bytes(), 0400); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		return path
	}
	main := store("original", before,
		core.Event{SessionID: "original", Sequence: 10, Type: core.EventRunStarted},
		core.Event{Sequence: 11, Type: core.EventRunDone, Payload: core.RunResult{Output: "saved answer"}},
	)
	const diagnostic = "previous session could not be restored; started a fresh session"
	tail := store("20261129T235045-678675085Z", before.Add(time.Minute), core.Event{
		Sequence: 14, Type: core.EventSystemMessage, Source: core.SourceRef{Kind: "runtime"},
		Payload: core.MessagePayload{Role: "system", Content: diagnostic},
	})
	runs, err := recording.ScanRecordedRuns(root, 1)
	if err != nil {
		t.Fatal(err)
	}
	bus := eventbus.NewEventBus()
	defer bus.Close()
	archive := New(runstore.NewRunStore(2), bus)
	archive.RestoreIndex(runs)
	check := func(stage string) {
		t.Helper()
		items := archive.List(1)
		if len(items) != 1 || items[0].Status != core.RunDone || items[0].SessionID != "original" || items[0].Output != "saved answer\n"+diagnostic || items[0].EventCount != 3 {
			t.Fatalf("%s list: %+v", stage, items)
		}
	}
	check("cold")
	if err := archive.Warm(runs); err != nil {
		t.Fatal(err)
	}
	check("warm")
	current, ok := archive.Current()
	if !ok || current.ID != id || current.Status != core.RunDone || current.EventCount != 3 {
		t.Fatalf("current: %+v", current)
	}
	stream, err := archive.Replay(t.Context(), core.EventFilter{RunID: id, After: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, seq := range []uint64{11, 14} {
		select {
		case ev := <-stream:
			if ev.Sequence != seq {
				t.Fatalf("replay: got %d, want %d", ev.Sequence, seq)
			}
		case <-time.After(time.Second):
			t.Fatalf("replay omitted sequence %d", seq)
		}
	}
	for path, want := range map[string]time.Time{main: before, tail: before.Add(time.Minute)} {
		if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(want) {
			t.Fatalf("reader changed %s: %v, %v", path, info, err)
		}
	}
	// A copied or overlapping diagnostic must not be appended to the run.
	if err := os.Chmod(tail, 0600); err != nil {
		t.Fatal(err)
	}
	store("20261129T235045-678675085Z", before, core.Event{
		Sequence: 11, Type: core.EventSystemMessage, Source: core.SourceRef{Kind: "runtime"},
		Payload: core.MessagePayload{Role: "system", Content: diagnostic},
	})
	runs, err = recording.ScanRecordedRuns(root, 1)
	if err != nil {
		t.Fatal(err)
	}
	archive = New(runstore.NewRunStore(2), eventbus.NewEventBus())
	archive.RestoreIndex(runs)
	if got, ok := archive.Lookup(id); !ok || got.Output != "saved answer" || got.EventCount != 2 {
		t.Fatalf("overlapping fragment changed the committed answer: %+v", got)
	}
	store("20261129T235045-678675085Z", before, core.Event{
		Sequence: 12, Type: core.EventSystemMessage, Source: core.SourceRef{Kind: "runtime"},
		Payload: core.MessagePayload{Role: "system", Content: "different execution"},
	})
	if runs, err := recording.ScanRecordedRuns(root, 0); err != nil || len(runs) != 2 {
		t.Fatalf("merged unrelated journal: %v, %v", runs, err)
	}
}

func TestUnreadableNewestJournalDoesNotHideValidRun(t *testing.T) {
	for _, tc := range []struct {
		name     string
		contents string
	}{{"empty", ""}, {"invalid", "not JSON\n"}, {"missing identity", "{}\n"}, {"removed", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			oldPath := filepath.Join(root, "old.jsonl")
			newPath := filepath.Join(root, "new.jsonl")
			if err := os.WriteFile(oldPath, []byte("{\"version\":\"2.0\",\"sequence\":1,\"run_id\":\"run_1\",\"type\":\"run_done\",\"payload\":{\"output\":\"saved\"}}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.name != "removed" {
				if err := os.WriteFile(newPath, []byte(tc.contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			runs := []recording.RecordedRun{{Path: oldPath, Sequence: 1}, {Path: newPath, Sequence: 2}}
			live := runstore.NewRunStore(0)
			archive := New(live, eventbus.NewEventBus())
			archive.Remember("run_1", runs[0])
			archive.Remember("run_2", runs[1])
			// A cold list and startup restoration must both find the older journal.
			list := archive.List(1)
			if len(list) != 1 || list[0].ID != "run_1" {
				t.Errorf("cold list returned %v", list)
			}
			bus := eventbus.NewEventBus()
			archive = New(runstore.NewRunStore(0), bus)
			err := archive.Warm(runs)
			if tc.name == "removed" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("missing journal diagnostic = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			events := bus.History(core.EventFilter{RunID: "run_1"})
			if len(events) != 1 || events[0].Type != core.EventRunDone {
				t.Errorf("startup history returned %v", events)
			}
		})
	}
}

func TestWarmRejectsIncompatibleJournalBeforeImportingItsPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	data := `{"version":"2.0","sequence":5,"run_id":"partial","type":"run_started"}
{"version":"1.0","sequence":6,"run_id":"partial","type":"run_done"}
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	bus := eventbus.NewEventBus()
	archive := New(runstore.NewRunStore(1), bus)
	if err := archive.Warm([]recording.RecordedRun{{Path: path}}); err == nil {
		t.Fatal("accepted an unsupported journal")
	}
	if _, ok := archive.Current(); ok || len(bus.History(core.EventFilter{})) != 0 {
		t.Fatal("partially warmed an unsupported journal")
	}
}

func TestWarmReservesSequenceOfUnretainedEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte(`{"version":"2.0","sequence":9,"run_id":"run","type":"compaction","payload":{"status":"delta","trigger":"auto"}}
`), 0600); err != nil {
		t.Fatal(err)
	}
	bus := eventbus.NewEventBus()
	archive := New(runstore.NewRunStore(1), bus)
	if err := archive.Warm([]recording.RecordedRun{{Path: path}}); err != nil {
		t.Fatal(err)
	}
	if got := bus.History(core.EventFilter{}); len(got) != 0 {
		t.Fatalf("retained delta: %v", got)
	}
	if got := bus.Publish(core.Event{Type: core.EventRunStarted}); got.Sequence != 10 {
		t.Fatalf("next sequence %d", got.Sequence)
	}
}

func writeJournal(t *testing.T, root string, id core.RunID, when time.Time, kind core.EventType) string {
	t.Helper()
	dir := filepath.Join(root, "session", "runs", string(id))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "events.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	payload := "null"
	if kind == core.EventRunDone {
		payload = `{"output":"result"}`
	}
	_, writeErr := fmt.Fprintf(f, "{\"version\":\"2.0\",\"sequence\":1,\"run_id\":%q,\"type\":%q,\"time\":%q,\"payload\":%s}\n", id, kind, when.Format(time.RFC3339Nano), payload)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCrossWindowRunOrderAndEvictionFollowJournalRecency(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	writeJournal(t, root, "run_100_A", now, core.EventRunDone)
	writeJournal(t, root, "run_1_B", now.Add(time.Second), core.EventRunDone)
	writeJournal(t, root, "run_101_A", now.Add(2*time.Second), core.EventRunDone)
	runs, err := recording.ScanRecordedRuns(root, runstore.DefaultLimit)
	if err != nil {
		t.Fatal(err)
	}
	archive := New(runstore.NewRunStore(0), eventbus.NewEventBus())
	archive.RestoreIndex(runs)
	if err := archive.Warm(runs); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got := archive.List(2)
		if len(got) != 2 || got[0].ID != "run_101_A" || got[1].ID != "run_1_B" {
			t.Fatalf("most recent runs: %+v", got)
		}
		archive.Lookup("run_100_A")
	}
	for i := 3; i <= runstore.DefaultLimit; i++ {
		id := core.RunID(fmt.Sprintf("run_%d_C", i))
		path := writeJournal(t, root, id, now.Add(time.Duration(i)*time.Second), core.EventRunDone)
		archive.Remember(id, recording.InspectRun(path))
	}
	if _, ok := archive.Record("run_1_B"); !ok {
		t.Fatal("evicted newer run from another window")
	}
	if _, ok := archive.Record("run_100_A"); ok {
		t.Fatal("oldest run retained")
	}
}

func TestWarmLeavesForeignRunningJournalRefreshable(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	writeJournal(t, root, "run_1_A", now, core.EventRunStarted)
	runs, err := recording.ScanRecordedRuns(root, 1)
	if err != nil {
		t.Fatal(err)
	}
	live := runstore.NewRunStore(0)
	archive := New(live, eventbus.NewEventBus())
	archive.RestoreIndex(runs)
	if err := archive.Warm(runs); err != nil {
		t.Fatal(err)
	}
	if got, ok := archive.Current(); !ok || got.Status != core.RunRunning {
		t.Fatalf("current before completion: %+v %v", got, ok)
	}
	if _, ok := live.Lookup("run_1_A"); ok {
		t.Fatal("foreign running snapshot is pinned")
	}
	another := writeJournal(t, root, "run_2_B", now.Add(time.Second), core.EventRunDone)
	archive.Remember("run_2_B", recording.InspectRun(another))
	if listed := archive.List(1); len(listed) != 1 || listed[0].ID != "run_2_B" {
		t.Fatalf("list before foreign update: %+v", listed)
	}
	writeJournal(t, root, "run_1_A", now.Add(2*time.Second), core.EventRunDone)
	listed := archive.List(1)
	if len(listed) != 1 || listed[0].ID != "run_1_A" || listed[0].Status != core.RunDone || listed[0].Output != "result" {
		t.Fatalf("list after completion: %+v", listed)
	}
	if got, ok := archive.Current(); !ok || got.Status != core.RunDone || got.Output != "result" {
		t.Fatalf("current after completion: %+v %v", got, ok)
	}
	if got, ok := archive.Lookup("run_1_A"); !ok || got.Status != core.RunDone {
		t.Fatalf("lookup after completion: %+v %v", got, ok)
	}
}

func TestTaskHistorySeparatesResumedAttempts(t *testing.T) {
	live := runstore.NewRunStore(10)
	archive := New(live, eventbus.NewEventBus())
	publish := func(run core.RunID, attempt string, seq int, kind core.EventType, status string) {
		live.Record(core.Event{
			RunID: run, SessionID: "session", Type: kind, Time: time.Unix(int64(seq), 0),
			Payload: core.SubAgentPayload{ID: "worker", AttemptID: attempt, AttemptSeq: seq, Status: status},
		})
	}
	check := func(latest core.RunID) {
		t.Helper()
		runs := archive.List(2)
		if len(runs) != 2 || runs[0].ID != latest || runs[1].ID != "task_scope_first" {
			t.Fatalf("lost or duplicated resumed execution: %+v", runs)
		}
	}
	publish("task_worker", "first", 1, core.EventSubAgentEnded, "completed")
	publish("task_scope_first", "first", 1, core.EventSubAgentEnded, "completed")
	publish("task_worker", "second", 2, core.EventSubAgentStarted, "running")
	check("task_worker")
	publish("task_worker", "second", 2, core.EventSubAgentEnded, "completed")
	publish("task_scope_second", "second", 2, core.EventSubAgentEnded, "completed")
	check("task_scope_second")
}
