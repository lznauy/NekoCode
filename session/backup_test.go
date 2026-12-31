package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"nekocode/provider/types"
)

func TestBackupCurrentPrunesOldBackupsBeyondRetentionCap(t *testing.T) {
	isolateSaveTestHome(t)
	m := New(t.TempDir())
	s := m.Current()
	s.Messages = []types.Message{{Role: "user", Content: "snapshot content"}}
	s.Transcript = types.CloneMessages(s.Messages)
	if err := m.Save(s); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for i := range maxPreCompactBackups + 2 {
		p, err := m.BackupCurrent("compact-" + string(rune('a'+i)))
		if err != nil {
			t.Fatal(err)
		}
		// Give each backup a distinct mtime so retention order is deterministic.
		ts := time.Now().Add(time.Duration(i-10) * time.Minute)
		if err := os.Chtimes(filepath.Dir(p), ts, ts); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	backupDir := filepath.Join(dir(), s.ID, "backups")
	entries, err := filepath.Glob(filepath.Join(backupDir, "pre-compact-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != maxPreCompactBackups {
		t.Fatalf("retained backups = %d, want %d (%v)", len(entries), maxPreCompactBackups, entries)
	}
	if _, err := os.Stat(paths[len(paths)-1]); err != nil {
		t.Fatalf("newest backup was unexpectedly removed: %v", err)
	}
	if _, err := os.Stat(paths[0]); !os.IsNotExist(err) {
		t.Fatalf("oldest backup was not pruned: %v", err)
	}
}
