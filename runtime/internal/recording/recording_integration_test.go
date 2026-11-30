package recording

import (
	"encoding/json"
	"fmt"
	"nekocode/protocol"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/runstore"
)

func loadRecordedEventFile(path string) ([]core.Event, error) {
	var events []core.Event
	err := WalkRecordedEventFile(path, func(ev core.Event) { events = append(events, ev) })
	return events, err
}

func readRecordedRuns(root string, limit int) ([]core.Event, error) {
	runs, err := ScanRecordedRuns(root, limit)
	if err != nil {
		return nil, err
	}
	var events []core.Event
	for _, run := range runs {
		records, err := loadRecordedEventFile(run.Path)
		if err != nil {
			return nil, err
		}
		events = append(events, records...)
	}
	return events, nil
}

func TestEventRecorderWritesAndRestoresEvents(t *testing.T) {
	baseDir := t.TempDir()
	recorder, err := newTestRecorder(t, baseDir)
	if err != nil {
		t.Fatalf("NewEventRecorder: %v", err)
	}
	runID := core.RunID("run_1")
	now := time.Now()

	recorder.Record(core.Event{
		Sequence: 1,
		ID:       "evt_1",
		RunID:    runID,
		Type:     core.EventInputAccepted,
		Time:     now,
		Source:   core.SourceRef{Kind: "telegram"},
		Payload: core.MessagePayload{
			Content: "edit README",
		},
	})
	diff := "--- a/README.md\n+++ b/README.md\n@@\n-old\n+new"
	recorder.Record(core.Event{
		Sequence: 2,
		ID:       "evt_2",
		RunID:    runID,
		Type:     core.EventToolPreview,
		Time:     now.Add(time.Second),
		Payload: core.ToolPayload{
			CallID: "call-edit", ToolName: "edit",
			Preview: diff,
		},
	})
	patch := "*** Begin Patch\n*** Update File: README.md\n@@\n-old\n+new\n*** End Patch"
	recorder.Record(core.Event{
		Sequence: 3,
		ID:       "evt_3",
		RunID:    runID,
		Type:     core.EventToolPreview,
		Time:     now.Add(1500 * time.Millisecond),
		Payload: core.ToolPayload{
			CallID: "call-apply_patch", ToolName: "apply_patch",
			Preview: patch,
		},
	})
	review := "Findings\nSeverity: high\nMissing runtime artifact coverage."
	recorder.Record(core.Event{
		Sequence: 4,
		ID:       "evt_4",
		RunID:    runID,
		Type:     core.EventToolCompleted,
		Time:     now.Add(1800 * time.Millisecond),
		Payload: core.ToolPayload{
			CallID: "call-review", ToolName: "review",
			Output: review,
		},
	})
	recorder.Record(core.Event{
		Sequence: 5,
		ID:       "evt_5",
		RunID:    runID,
		Type:     core.EventRunDone,
		Time:     now.Add(2 * time.Second),
		Payload: core.RunResult{
			Output: "done",
		},
	})

	runDir := recorder.RunDir(runID)
	eventsData, err := os.ReadFile(filepath.Join(runDir, "events.jsonl"))
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	if lines := strings.Count(strings.TrimSpace(string(eventsData)), "\n") + 1; lines != 5 {
		t.Fatalf("events line count = %d, want 5\n%s", lines, eventsData)
	}
	if !strings.Contains(string(eventsData), `"payload_type":"runtime.MessagePayload"`) {
		t.Fatalf("payload type not recorded:\n%s", eventsData)
	}

	events, err := readRecordedRuns(baseDir, 0)
	if err != nil {
		t.Fatalf("LoadRecordedEvents: %v", err)
	}
	if len(events) != 5 {
		t.Fatalf("loaded events = %d, want 5", len(events))
	}
	store := runstore.NewRunStore(0)
	for _, ev := range events {
		store.Record(ev)
	}
	run, ok := store.Lookup(runID)
	if !ok || run.Input != "edit README" || run.Output != "done" {
		t.Fatalf("restored run = %#v ok=%v", run, ok)
	}
}

func TestLoadRecentRecordedEventsLimitsRunFiles(t *testing.T) {
	baseDir := t.TempDir()
	recorder, err := newTestRecorder(t, baseDir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		recorder.Record(core.Event{
			Sequence: 1,
			ID:       fmt.Sprintf("evt_%d", i), RunID: core.RunID(fmt.Sprintf("run_%d", i)),
			Type: core.EventRunDone, Time: time.Unix(int64(i), 0),
			Payload: core.RunResult{Output: fmt.Sprintf("run %d", i)},
		})
	}

	events, err := readRecordedRuns(baseDir, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].RunID != "run_2" || events[1].RunID != "run_3" {
		t.Fatalf("recent events = %#v, want runs 2 and 3", events)
	}
}

func TestLoadRecentRecordedEventsUsesFileRecencyAcrossRecorderBatches(t *testing.T) {
	baseDir := t.TempDir()
	olderBatch := filepath.Join(baseDir, "20260101", runsSubdir, "run_1")
	newerBatch := filepath.Join(baseDir, "20260102", runsSubdir, "run_1")
	for _, dir := range []string{olderBatch, newerBatch} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeEvent := func(path, id string, eventTime time.Time) {
		t.Helper()
		data, err := json.Marshal(recordedEventFrom(core.Event{
			Sequence: 1,
			ID:       id, RunID: core.RunID(id), Type: core.EventRunDone, Time: eventTime,
			Payload: core.RunResult{Output: id},
		}))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldPath := filepath.Join(olderBatch, "events.jsonl")
	newPath := filepath.Join(newerBatch, "events.jsonl")
	writeEvent(oldPath, "older_batch_recent_write", time.Unix(20, 0))
	writeEvent(newPath, "newer_batch_stale_write", time.Unix(10, 0))
	if err := os.Chtimes(newPath, time.Unix(10, 0), time.Unix(10, 0)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldPath, time.Unix(20, 0), time.Unix(20, 0)); err != nil {
		t.Fatal(err)
	}

	events, err := readRecordedRuns(baseDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].RunID != "older_batch_recent_write" {
		t.Fatalf("recent events = %#v", events)
	}
}

func TestRecordedEventRequiresCurrentVersionAndSequence(t *testing.T) {
	for _, rec := range []recordedEvent{{Type: core.EventRunStarted, Sequence: 1}, {Version: "1.0", Type: "session_resumed", Sequence: 1}, {Version: "unknown", Type: core.EventSubAgentStarted, Sequence: 1}, {Version: core.ProtocolVersion, Type: core.EventRunDone, ID: "evt_9"}} {
		if _, err := rec.Event(); err == nil {
			t.Fatalf("accepted unsupported event: %+v", rec)
		}
	}
}

func TestRecordingReplaysExecutorEvidenceWithoutInventingAdmission(t *testing.T) {
	root := t.TempDir()
	recorder, err := newTestRecorder(t, root)
	if err != nil {
		t.Fatal(err)
	}
	evidence := protocol.ToolEvidence{Schema: 1, ReturnedHash: "delivery", Executions: []protocol.ExecutionReceipt{
		{ID: "ordinary", CallID: "same-call", Tool: "shell", Status: "error", Execution: protocol.ExecutionIdentity{TaskID: "child", AttemptID: "one"}},
		{ID: "privileged", CallID: "same-call", Tool: "shell", Status: "success", Execution: protocol.ExecutionIdentity{TaskID: "child", AttemptID: "one"}},
	}}
	event := core.Event{Sequence: 1, ID: "evt_1", RunID: "run", Type: core.EventToolCompleted, Payload: core.ToolPayload{CallID: "same-call", ToolName: "shell", SubAgentID: "child", AttemptID: "one", Evidence: evidence}}
	bus := eventbus.NewEventBus()
	defer bus.Close()
	bus.AddOrderedObserver(func(ev core.Event) { ev.Payload.(core.ToolPayload).Evidence.Executions[0].ID = "observer-mutated" })
	var recordingErr error
	bus.AddOrderedObserver(func(ev core.Event) { recordingErr = recorder.RecordError(ev) })
	bus.Publish(event)
	if recordingErr != nil {
		t.Fatal(recordingErr)
	}
	events, err := readRecordedRuns(root, 0)
	if err != nil || len(events) != 1 {
		t.Fatalf("recording: %+v %v", events, err)
	}
	got := events[0].Payload.(core.ToolPayload)
	if !reflect.DeepEqual(got.Evidence, evidence) || got.Evidence.Admission != "" || got.AttemptID != "one" {
		t.Fatalf("replay altered evidence: %+v", got)
	}
}

func TestIncompleteEvidenceSurvivesRecordingCodecAndRunProjection(t *testing.T) {
	root := t.TempDir()
	recorder, err := newTestRecorder(t, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := recorder.RecordError(core.Event{Sequence: 1, ID: "evt_1", RunID: "run", Type: core.EventRunFailed, Payload: core.RunResult{Output: "already produced", Error: "history save failed", EvidenceIncomplete: true}}); err != nil {
		t.Fatal(err)
	}
	events, err := readRecordedRuns(root, 0)
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%+v err=%v", events, err)
	}
	result := events[0].Payload.(core.RunResult)
	if !result.EvidenceIncomplete || result.Output != "already produced" {
		t.Fatalf("replay=%+v", result)
	}
	store := runstore.NewRunStore(0)
	store.Record(events[0])
	snapshot, ok := store.Lookup("run")
	if !ok || !snapshot.EvidenceIncomplete || snapshot.Status != core.RunFailed {
		t.Fatalf("snapshot=%+v", snapshot)
	}
}
