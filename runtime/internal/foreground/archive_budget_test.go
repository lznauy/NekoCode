package foreground

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/runtime/internal/core"
)

func TestCompletedRunEvictedByBytesRemainsReadable(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	if err := rt.EnableEventRecording(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, rt.Close)
	for i := 1; i <= 4; i++ {
		id := core.RunID(fmt.Sprintf("run_%d_test", i))
		if err := rt.beginRecordedRun(id); err != nil {
			t.Fatal(err)
		}
		ev := core.Event{Sequence: 1, RunID: id, Type: core.EventRunDone, Time: time.Now(), Payload: core.RunResult{Output: strings.Repeat("x", 3<<20)}}
		if err := rt.recorder.RecordError(ev); err != nil {
			t.Fatal(err)
		}
		rt.runs.Record(ev)
		rt.releaseRecordedRun(id)
	}
	if _, ok := rt.runs.Lookup("run_1_test"); ok {
		t.Fatal("byte budget did not evict old run")
	}
	snapshot, ok := rt.LookupRun("run_1_test")
	if !ok || len(snapshot.Output) != 3<<20 {
		t.Fatal("evicted run was not restored from its recorded path")
	}
	current, ok := rt.CurrentRun()
	if !ok || current.ID != "run_4_test" {
		t.Fatal("archive lookup changed current run")
	}
}

func TestRunListKeepsLiveRunAfterArchiveLookup(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	defer testutil.Cleanup(t, rt.Close)
	if err := rt.EnableEventRecording(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rt.runs.Record(core.Event{Sequence: 1, RunID: "live", Type: core.EventRunStarted, Time: now})
	if err := rt.beginRecordedRun("old"); err != nil {
		t.Fatal(err)
	}
	if err := rt.recorder.RecordError(core.Event{Sequence: 1, RunID: "old", Type: core.EventRunDone, Time: now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	rt.releaseRecordedRun("old")
	if _, ok := rt.LookupRun("old"); !ok {
		t.Fatal("archive lookup did not restore the older run")
	}
	runs := rt.Runs(1)
	if len(runs) != 1 || runs[0].ID != "live" {
		t.Fatalf("archive lookup displaced live run from latest list: %+v", runs)
	}
}

func TestLargeSingleEventEvictedRunRemainsReadable(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	if err := rt.EnableEventRecording(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, rt.Close)
	for i := 1; i <= 2; i++ {
		id := core.RunID(fmt.Sprintf("run_%d_large", i))
		if err := rt.beginRecordedRun(id); err != nil {
			t.Fatal(err)
		}
		ev := core.Event{Sequence: 1, RunID: id, Type: core.EventRunDone, Time: time.Now(), Payload: core.RunResult{Output: strings.Repeat("x", 5<<20)}}
		if err := rt.recorder.RecordError(ev); err != nil {
			t.Fatal(err)
		}
		rt.runs.Record(ev)
		rt.releaseRecordedRun(id)
	}
	if _, ok := rt.runs.Lookup("run_1_large"); ok {
		t.Fatal("old run was not evicted")
	}
	snap, ok := rt.LookupRun("run_1_large")
	if !ok || len(snap.Output) != 5<<20 {
		t.Fatal("large event could not be restored after byte-budget eviction")
	}
}
