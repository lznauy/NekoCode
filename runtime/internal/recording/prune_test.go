package recording

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"nekocode/internal/fs"
	"nekocode/internal/testutil"
	"nekocode/runtime/internal/core"
)

func TestScanAndPruneSkipReservedSessionDirectories(t *testing.T) {
	root := t.TempDir()
	stale := time.Now().Add(-48 * time.Hour)
	writeBatch(t, root, fs.WorkspaceLocksDir, 20, stale)
	writeBatch(t, root, "session[1]", 20, stale)
	runs, err := ScanRecordedRuns(root, 0)
	want := filepath.Join(root, "session[1]", runsSubdir, "run_1", "events.jsonl")
	if err != nil || len(runs) != 1 || runs[0].Path != want {
		t.Fatalf("scan returned %+v, %v", runs, err)
	}
	if err := PruneRecordedRuns(root, time.Hour, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, fs.WorkspaceLocksDir, runsSubdir, "run_1", "events.jsonl")); err != nil {
		t.Fatalf("prune touched reserved directory: %v", err)
	}
}

func BenchmarkScanRecordedRuns(b *testing.B) {
	for _, count := range []int{0, 4096} {
		b.Run("locks="+strconv.Itoa(count), func(b *testing.B) {
			root := b.TempDir()
			writeBatch(b, root, "session", 20, time.Now())
			locks := filepath.Join(root, fs.WorkspaceLocksDir)
			if err := os.Mkdir(locks, 0o700); err != nil {
				b.Fatal(err)
			}
			for i := range count {
				if err := os.WriteFile(filepath.Join(locks, strconv.Itoa(i)), nil, 0o600); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				if runs, err := ScanRecordedRuns(root, 0); err != nil || len(runs) != 1 {
					b.Fatalf("scan returned %d runs, %v", len(runs), err)
				}
			}
		})
	}
}

func TestScanAndPruneUseLiteralRecordingRoot(t *testing.T) {
	base := t.TempDir()
	root, neighbor := filepath.Join(base, "sessions[12]"), filepath.Join(base, "sessions1")
	stale := time.Now().Add(-48 * time.Hour)
	writeBatch(t, root, "own", 20, stale)
	writeBatch(t, neighbor, "other", 20, stale)
	own := filepath.Join(root, "own", runsSubdir, "run_1", "events.jsonl")
	other := filepath.Join(neighbor, "other", runsSubdir, "run_1", "events.jsonl")
	runs, err := ScanRecordedRuns(root, 0)
	if err != nil || len(runs) != 1 || runs[0].Path != own {
		t.Errorf("scan escaped literal root: %+v, %v", runs, err)
	}
	if err := PruneRecordedRuns(root, 24*time.Hour, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Errorf("own stale journal still present: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("neighbor's journal changed: %v", err)
	}
}

func coreEvent(runID string) core.Event {
	return core.Event{Sequence: 1, RunID: core.RunID(runID), Type: core.EventRunStarted}
}

// writeBatch stamps a single journal and its runs directory with the same time.
func writeBatch(t testing.TB, sessionsRoot, name string, size int, mod time.Time) {
	t.Helper()
	runsDir := filepath.Join(sessionsRoot, name, runsSubdir)
	runDir := filepath.Join(runsDir, "run_1")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, size)
	if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(runsDir, mod, mod); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(runDir, "events.jsonl"), mod, mod); err != nil {
		t.Fatal(err)
	}
}

func TestPruneRecordedRunsRemovesStaleBatches(t *testing.T) {
	baseDir := t.TempDir()
	now := time.Now()
	writeBatch(t, baseDir, "old", 100, now.Add(-40*24*time.Hour))
	writeBatch(t, baseDir, "fresh", 100, now)

	if err := PruneRecordedRuns(baseDir, 30*24*time.Hour, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(baseDir, "old", runsSubdir)); !os.IsNotExist(err) {
		t.Fatalf("stale runs survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(baseDir, "fresh", runsSubdir)); err != nil {
		t.Fatalf("fresh runs were pruned: %v", err)
	}
	// The session directory itself is owned by the session store and must
	// outlive its recordings.
	for _, name := range []string{"old", "fresh"} {
		if _, err := os.Stat(filepath.Join(baseDir, name)); err != nil {
			t.Fatalf("pruning removed the session directory %s: %v", name, err)
		}
	}
}

func TestPruneRecordedRunsEnforcesSizeCap(t *testing.T) {
	baseDir := t.TempDir()
	now := time.Now()
	// All batches are young; only the size cap should drive pruning, oldest
	// first. 1800 bytes against a 1000-byte cap needs two removals.
	writeBatch(t, baseDir, "b_youngest", 600, now)
	writeBatch(t, baseDir, "b_middle", 600, now.Add(-time.Hour))
	writeBatch(t, baseDir, "b_oldest", 600, now.Add(-2*time.Hour))

	if err := PruneRecordedRuns(baseDir, 30*24*time.Hour, 1000); err != nil {
		t.Fatal(err)
	}
	for _, removed := range []string{"b_oldest", "b_middle"} {
		if _, err := os.Stat(filepath.Join(baseDir, removed, runsSubdir)); !os.IsNotExist(err) {
			t.Fatalf("runs of %s must be pruned under the size cap", removed)
		}
	}
	if _, err := os.Stat(filepath.Join(baseDir, "b_youngest", runsSubdir)); err != nil {
		t.Fatalf("newest runs must survive: %v", err)
	}
}

func TestPruneOldRunsWithinActiveSession(t *testing.T) {
	root := t.TempDir()
	writeBatch(t, root, "session", 1024, time.Now().Add(-48*time.Hour))
	newDir := filepath.Join(root, "session", runsSubdir, "run_2")
	if err := os.MkdirAll(newDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "events.jsonl"), make([]byte, 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PruneRecordedRuns(root, 30*24*time.Hour, 1024); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "session", runsSubdir, "run_1")); !os.IsNotExist(err) {
		t.Fatalf("old run retained: %v", err)
	}
	if _, err := os.Stat(newDir); err != nil {
		t.Fatal(err)
	}
}

func TestPruneProtectsActiveRunUntilReleased(t *testing.T) {
	root := t.TempDir()
	rec, err := newTestRecorder(t, root)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, rec.Close)
	if err := rec.BeginRun("run_1", "session"); err != nil {
		t.Fatal(err)
	}
	recordRun(t, rec, "run_1")
	path := filepath.Join(rec.RunDir("run_1"), "events.jsonl")
	old := time.Now().Add(-40 * 24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := PruneRecordedRuns(root, 30*24*time.Hour, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("active run removed: %v", err)
	}
	rec.EndRun("run_1")
	if err := PruneRecordedRuns(root, 30*24*time.Hour, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("released run retained: %v", err)
	}
}

func TestContextObservationIsNotRecorded(t *testing.T) {
	rec, err := newTestRecorder(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, rec.Close)
	if err := rec.RecordError(core.Event{Sequence: 1, RunID: "run_1", Type: core.EventContextUpdated}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rec.RunDir("run_1")); !os.IsNotExist(err) {
		t.Fatalf("transient context created recording: %v", err)
	}
}

func TestPruneRecordedRunsKeepsActiveBatch(t *testing.T) {
	baseDir := t.TempDir()
	// An active recorder has a just-created batch directory.
	rec, err := newTestRecorder(t, baseDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rec.Close() }()
	rec.Record(coreEvent("run_1"))

	// A tight size cap with a realistic age: only the active batch exists,
	// and as the newest batch it must survive both the age pass and the
	// size pass.
	if err := PruneRecordedRuns(baseDir, 30*24*time.Hour, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(baseDir, rec.SessionID())); err != nil {
		t.Fatalf("active batch must never be pruned: %v", err)
	}
}

// A session that is being written to must survive the retention sweep even when
// its runs/ directory mtime is old: appending to events.jsonl updates the file,
// not the directory above it.
func TestPruneKeepsSessionWithRecentWrites(t *testing.T) {
	root := t.TempDir()
	writeBatch(t, root, "writing", 100, time.Now().Add(-40*24*time.Hour))
	writeBatch(t, root, "newer", 100, time.Now())
	// The old-looking batch has a fresh events file: it is active.
	events := filepath.Join(root, "writing", runsSubdir, "run_1", "events.jsonl")
	now := time.Now()
	if err := os.Chtimes(events, now, now); err != nil {
		t.Fatal(err)
	}

	if err := PruneRecordedRuns(root, 30*24*time.Hour, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "writing", runsSubdir)); err != nil {
		t.Fatalf("active session's runs were pruned: %v", err)
	}
}

// A genuinely idle session is still collected.
func TestPruneRemovesIdleSessionRuns(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-40 * 24 * time.Hour)
	writeBatch(t, root, "idle", 100, old)
	events := filepath.Join(root, "idle", runsSubdir, "run_1", "events.jsonl")
	if err := os.Chtimes(events, old, old); err != nil {
		t.Fatal(err)
	}

	if err := PruneRecordedRuns(root, 30*24*time.Hour, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "idle", runsSubdir)); !os.IsNotExist(err) {
		t.Fatal("idle session's runs were kept")
	}
	// The conversation snapshot must outlive its recordings.
	if _, err := os.Stat(filepath.Join(root, "idle")); err != nil {
		t.Fatalf("session directory was removed: %v", err)
	}
}

func TestPruneOversizedRunPreservesOtherHistory(t *testing.T) {
	for _, active := range []bool{false, true} {
		name := "finished"
		if active {
			name = "active"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			now := time.Now()
			writeBatch(t, root, "history", 20, now.Add(-time.Hour))
			writeBatch(t, root, "large", 120, now)
			large := filepath.Join(root, "large", runsSubdir, "run_1")
			if active {
				lock, acquired, err := lockRun(large)
				if err != nil || !acquired {
					t.Fatalf("lock: acquired=%v err=%v", acquired, err)
				}
				defer testutil.Cleanup(t, lock.Close)
			}
			if err := PruneRecordedRuns(root, 0, 50); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(root, "history", runsSubdir, "run_1", "events.jsonl")); err != nil {
				t.Fatalf("lost history: %v", err)
			}
			_, err := os.Stat(large)
			if active && err != nil || !active && !os.IsNotExist(err) {
				t.Fatalf("unexpected oversized run state: %v", err)
			}
		})
	}
}

func TestJournalDirectoryExcludedFromRecoveryAndRetention(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	writeBatch(t, root, "real", 20, now.Add(-2*time.Hour))
	dir := filepath.Join(root, "invalid", runsSubdir, "run_2", "events.jsonl")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	older := now.Add(-time.Hour)
	if err := os.Chtimes(dir, older, older); err != nil {
		t.Fatal(err)
	}
	realJournal := filepath.Join(root, "real", runsSubdir, "run_1", "events.jsonl")
	runs, err := ScanRecordedRuns(root, 1)
	if err != nil || len(runs) != 1 || runs[0].Path != realJournal {
		t.Errorf("recent runs = %v, %v", runs, err)
	}
	if err := PruneRecordedRuns(root, 30*time.Minute, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(realJournal); !os.IsNotExist(err) {
		t.Fatalf("expired journal still present: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("retention removed unrelated contents: %v", err)
	}
}

func TestRecentRunLimitCountsDistinctRunIDs(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	writeBatch(t, root, "oldest", 20, now.Add(-2*time.Hour))
	oldDir := filepath.Join(root, "oldest", runsSubdir)
	if err := os.Rename(filepath.Join(oldDir, "run_1"), filepath.Join(oldDir, "run_2")); err != nil {
		t.Fatal(err)
	}
	writeBatch(t, root, "older", 20, now.Add(-time.Hour))
	writeBatch(t, root, "latest", 20, now)
	runs, err := ScanRecordedRuns(root, 2)
	if err != nil || len(runs) != 2 || runs[0].Path != filepath.Join(oldDir, "run_2", "events.jsonl") || runs[1].Path != filepath.Join(root, "latest", runsSubdir, "run_1", "events.jsonl") {
		t.Fatalf("recent runs = %v, %v", runs, err)
	}
}
