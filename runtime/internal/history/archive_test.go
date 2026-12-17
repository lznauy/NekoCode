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
	// Retention may remove the optional tail after this process indexed it.
	if err := os.Remove(tail); err != nil {
		t.Fatal(err)
	}
	if run, ok := archive.Current(); !ok || run.Output != "saved answer" {
		t.Fatalf("cached snapshot still included the removed cleanup fragment: %+v", run)
	}
	cold := New(runstore.NewRunStore(2), eventbus.NewEventBus())
	cold.RestoreIndex(runs)
	if rows := cold.List(1); len(rows) != 1 || rows[0].Output != "saved answer" {
		t.Fatalf("missing cleanup fragment hid the primary: %+v", rows)
	}
	store("20261129T235045-678675085Z", before.Add(time.Minute), core.Event{
		Sequence: 14, Type: core.EventSystemMessage, Source: core.SourceRef{Kind: "runtime"},
		Payload: core.MessagePayload{Role: "system", Content: diagnostic},
	})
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

func TestLateEventKeepsNewestActivityInHistory(t *testing.T) {
	store := runstore.NewRunStore(0)
	bus := eventbus.NewEventBus()
	defer bus.Close()
	archive := New(store, bus)
	start := time.Unix(100, 0)
	store.Record(core.Event{RunID: "first", Type: core.EventRunStarted, Time: start})
	store.Record(core.Event{RunID: "other", Type: core.EventRunDone, Time: start.Add(time.Second)})
	store.Record(core.Event{RunID: "first", Type: core.EventRunDone, Time: start.Add(2 * time.Second)})
	store.Record(core.Event{RunID: "first", Type: core.EventSystemMessage, Time: start, Payload: core.MessagePayload{Role: "system", Content: "delayed diagnostic"}})
	got := archive.List(1)
	if len(got) != 1 || got[0].ID != "first" || got[0].Output != "delayed diagnostic" {
		t.Fatalf("latest run after late diagnostic: %+v", got)
	}
}

func TestColdListRanksRecordedActivityBeforeLimiting(t *testing.T) {
	root := t.TempDir()
	at := time.Now().Add(-time.Hour)
	older := writeJournal(t, root, "run_1_A", at, core.EventRunDone)
	writeJournal(t, root, "run_2_B", at.Add(time.Minute), core.EventRunDone)
	// Copying an older journal can give it a fresher filesystem timestamp.
	copied := at.Add(2 * time.Minute)
	if err := os.Chtimes(older, copied, copied); err != nil {
		t.Fatal(err)
	}
	runs, err := recording.ScanRecordedRuns(root, runstore.DefaultLimit)
	if err != nil {
		t.Fatal(err)
	}
	bus := eventbus.NewEventBus()
	defer bus.Close()
	archive := New(runstore.NewRunStore(0), bus)
	archive.RestoreIndex(runs)
	for _, limit := range []int{1, 2, 1} {
		list := archive.List(limit)
		if len(list) != limit || list[0].ID != "run_2_B" {
			t.Errorf("limit %d returned %+v", limit, list)
		}
	}
}

func TestHistoryKeepsSameAttemptInAnotherSession(t *testing.T) {
	store := runstore.NewRunStore(10)
	bus := eventbus.NewEventBus()
	defer bus.Close()
	archive := New(store, bus)
	for i, id := range []core.RunID{"task_scope_old", "task_worker"} {
		store.Record(core.Event{RunID: id, SessionID: fmt.Sprintf("session-%d", i), Type: core.EventSubAgentStarted,
			Payload: core.SubAgentPayload{ID: "worker", AttemptID: "first", Status: "running"}})
	}
	if runs := archive.List(10); len(runs) != 2 {
		t.Fatalf("lost task from another session: %+v", runs)
	}
}

func TestListRefreshesRecencyForUntimedJournals(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-time.Hour)
	left := writeJournal(t, root, "run_1_A", time.Time{}, core.EventRunStarted)
	right := writeJournal(t, root, "run_2_B", time.Time{}, core.EventRunStarted)
	touch := func(path string, at time.Time) {
		t.Helper()
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	touch(left, old)
	touch(right, old.Add(time.Minute))
	bus := eventbus.NewEventBus()
	defer bus.Close()
	archive := New(runstore.NewRunStore(0), bus)
	archive.RestoreIndex([]recording.RecordedRun{recording.InspectRun(left), recording.InspectRun(right)})
	check := func(id core.RunID) {
		t.Helper()
		if runs := archive.List(1); len(runs) != 1 || runs[0].ID != id {
			t.Fatalf("expected most recently written run %s, got %+v", id, runs)
		}
	}
	check("run_2_B")
	writeJournal(t, root, "run_1_A", time.Time{}, core.EventRunDone)
	touch(left, old.Add(2*time.Minute))
	check("run_1_A")
}

func TestListComparesUntimedJournalWithDatedActivity(t *testing.T) {
	root := t.TempDir()
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	untimed := writeJournal(t, root, "run_1_A", time.Time{}, core.EventRunDone)
	dated := writeJournal(t, root, "run_2_B", at, core.EventRunDone)
	bus := eventbus.NewEventBus()
	defer bus.Close()
	archive := New(runstore.NewRunStore(0), bus)
	archive.RestoreIndex([]recording.RecordedRun{recording.InspectRun(untimed), recording.InspectRun(dated)})
	for _, tc := range []struct {
		delta time.Duration
		want  core.RunID
	}{{time.Minute, "run_1_A"}, {-time.Minute, "run_2_B"}} {
		stamp := at.Add(tc.delta)
		if err := os.Chtimes(untimed, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if runs := archive.List(1); len(runs) != 1 || runs[0].ID != tc.want {
			t.Fatalf("latest run = %v, want %s", runs, tc.want)
		}
	}
}

func TestSnapshotAppliesDelayedJournalRecordsInSequence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	const data = `{"version":"2.0","sequence":1,"run_id":"saved","type":"run_started"}
{"version":"2.0","sequence":5,"run_id":"saved","type":"run_done","payload":{"output":"final answer"}}
{"version":"2.0","sequence":2,"run_id":"saved","type":"assistant_delta","payload":{"delta":"draft"}}
{"version":"2.0","sequence":3,"run_id":"saved","type":"assistant_reset"}
{"version":"2.0","sequence":4,"run_id":"saved","type":"assistant_message","payload":{"content":"partial answer"}}
{"version":"2.0","sequence":6,"run_id":"saved","type":"system_message","payload":{"content":"notice"}}
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, warm := range []bool{false, true} {
		bus := eventbus.NewEventBus()
		a := New(runstore.NewRunStore(1), bus)
		run := recording.RecordedRun{Path: path}
		a.Remember("saved", run)
		if warm {
			if err := a.Warm([]recording.RecordedRun{run}); err != nil {
				t.Fatal(err)
			}
		}
		view, ok := a.Lookup("saved")
		bus.Close()
		if !ok || view.Status != core.RunDone || view.Output != "final answer\nnotice" || view.EventCount != 6 {
			t.Errorf("warm=%v: status=%s output=%q count=%d", warm, view.Status, view.Output, view.EventCount)
		}
	}
}

func TestListOneLoadsOnlyRequestedArchiveSnapshot(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	for i := range 12 {
		writeJournal(t, root, core.RunID(fmt.Sprintf("run_%d", i+1)), now.Add(time.Duration(i)*time.Minute), core.EventRunDone)
	}
	runs, err := recording.ScanRecordedRuns(root, runstore.DefaultLimit)
	if err != nil {
		t.Fatal(err)
	}
	live := runstore.NewRunStore(0)
	archive := New(live, eventbus.NewEventBus())
	archive.RestoreIndex(runs)
	if got := archive.List(1); len(got) != 1 || got[0].ID != "run_12" {
		t.Fatalf("latest run: %+v", got)
	}
	for i := range 12 {
		id := core.RunID(fmt.Sprintf("run_%d", i+1))
		if _, cached := live.Lookup(id); cached != (id == "run_12") {
			t.Fatalf("after listing one run, cached %s = %v", id, cached)
		}
	}
}

func TestRestoreFallsBackToReadableDuplicateID(t *testing.T) {
	for _, bad := range []string{"", "{", "{\"version\":\"1.0\",\"sequence\":1,\"run_id\":\"run_1\",\"type\":\"run_done\"}\n"} {
		root := t.TempDir()
		writeJournal(t, root, "run_1", time.Now().Add(-time.Hour), core.EventRunDone)
		dir := filepath.Join(root, "newer", "runs", "run_1")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		runs, err := recording.ScanRecordedRuns(root, 1)
		if err != nil {
			t.Fatal(err)
		}
		archive := New(runstore.NewRunStore(0), eventbus.NewEventBus())
		archive.RestoreIndex(runs)
		if err := archive.Warm(runs); err != nil {
			t.Fatal(err)
		}
		if run, ok := archive.Current(); !ok || run.ID != "run_1" || run.Output != "result" {
			t.Fatalf("duplicate %q hid the older journal: %+v", bad, run)
		}
	}
}

func TestListKeepsLiveRowDuringCacheEviction(t *testing.T) {
	live := runstore.NewRunStore(2)
	at := time.Now()
	live.Record(core.Event{RunID: "live-only", Type: core.EventRunDone, Time: at})
	live.Record(core.Event{RunID: "current", Type: core.EventRunStarted, Time: at.Add(-time.Minute)})
	path := writeJournal(t, t.TempDir(), "newest", at.Add(time.Minute), core.EventRunDone)
	a := New(live, eventbus.NewEventBus())
	a.Remember("newest", recording.InspectRun(path))
	for range 2 {
		if rows := a.List(2); len(rows) != 2 || rows[0].ID != "newest" || rows[1].ID != "live-only" {
			t.Fatalf("lost live row while filling page: %+v", rows)
		}
	}
}

func TestRestoreOfCachedJournalRefreshesDetailsAndRanking(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	path := writeJournal(t, root, "saved", now.Add(-time.Hour), core.EventRunDone)
	live := runstore.NewRunStore(3)
	archive := New(live, eventbus.NewEventBus())
	if err := archive.Warm([]recording.RecordedRun{recording.InspectRun(path)}); err != nil {
		t.Fatal(err)
	}
	if before, ok := archive.Current(); !ok || before.Status != core.RunDone {
		t.Fatalf("initial snapshot: %+v", before)
	}
	live.Record(core.Event{RunID: "local", Type: core.EventRunStarted, Time: now})
	if rows := archive.List(1); len(rows) != 1 || rows[0].ID != "local" {
		t.Fatalf("initial list: %+v", rows)
	}
	backup := writeJournal(t, t.TempDir(), "saved", now.Add(time.Hour), core.EventRunFailed)
	if err := os.Rename(backup, path); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if rows := archive.List(1); len(rows) != 1 || rows[0].ID != "saved" || rows[0].Status != core.RunFailed {
			t.Fatalf("restored list: %+v", rows)
		}
		if run, ok := archive.Lookup("saved"); !ok || run.Status != core.RunFailed {
			t.Fatalf("restored snapshot: %+v", run)
		}
	}
	if current, ok := archive.Current(); !ok || current.ID != "local" {
		t.Fatalf("restore changed live current run: %+v", current)
	}
}

func TestUnreadableAttemptJournalKeepsPublicRowAtItsOwnRank(t *testing.T) {
	now := time.Now()
	for _, delta := range []time.Duration{-time.Hour, time.Hour} {
		t.Run(delta.String(), func(t *testing.T) {
			const id = "task_scope_first"
			live := runstore.NewRunStore(4)
			live.Record(core.Event{RunID: "task_worker", SessionID: "session", Type: core.EventSubAgentStarted,
				Time: now, Payload: core.SubAgentPayload{ID: "worker", AttemptID: "first", Status: "running"}})
			live.Record(core.Event{RunID: "other", Type: core.EventRunStarted, Time: now.Add(time.Minute)})
			path := filepath.Join(t.TempDir(), "events.jsonl")
			var journal bytes.Buffer
			encode := json.NewEncoder(&journal)
			for i, ev := range []core.Event{
				{Type: core.EventSubAgentStarted, Payload: core.SubAgentPayload{ID: "worker", AttemptID: "first", Status: "running"}},
				{Type: core.EventRunDone, Payload: "unreadable result"},
			} {
				ev.RunID, ev.Version, ev.SessionID = id, core.ProtocolVersion, "session"
				ev.Sequence, ev.Time = uint64(i+1), now.Add(delta)
				if err := encode.Encode(ev); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(path, journal.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			archive := New(live, eventbus.NewEventBus())
			archive.Remember(id, recording.InspectRun(path))
			if rows := archive.List(2); len(rows) != 2 || rows[0].ID != "other" || rows[1].ID != "task_worker" {
				t.Fatalf("unreadable journal hid or reordered the live task: %+v", rows)
			}
		})
	}
}
