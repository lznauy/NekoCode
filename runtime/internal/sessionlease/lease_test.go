package sessionlease

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/internal/testutil"
)

func TestObserverReleasesProbeBeforeSnapshotIsConsumed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions", "s", "background.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	reader, orphan, err := OpenSnapshot(path)
	if err != nil || !orphan || reader == nil {
		t.Fatalf("unowned snapshot: orphan=%v err=%v", orphan, err)
	}
	defer testutil.Cleanup(t, reader.Close)
	writer, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if second, err := Acquire(path); !errors.Is(err, filelock.ErrSessionActive) {
		if second != nil {
			second.Close()
		}
		t.Fatalf("second scheduler acquired an active session: %v", err)
	}
	live, orphan, err := OpenSnapshot(path)
	if err != nil || orphan || live == nil {
		t.Fatalf("owned snapshot: orphan=%v err=%v", orphan, err)
	}
	testutil.Cleanup(t, live.Close)
}

func TestObserverRejectsSpecialSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "background.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	file, _, err := OpenSnapshot(path)
	if file != nil {
		testutil.Cleanup(t, file.Close)
	}
	if !errors.Is(err, fs.ErrNotRegular) {
		t.Fatalf("open directory as scheduler revision: %v", err)
	}
}
