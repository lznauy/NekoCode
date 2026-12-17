//go:build unix

package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"nekocode/internal/fs"
)

func TestSaveRejectsNonRegularSettingsLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := configLockPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Save(Default.Clone()); !errors.Is(err, fs.ErrNotRegular) {
		t.Fatalf("Save with FIFO lock = %v, want ErrNotRegular", err)
	}
	if _, err := os.Stat(Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected main configuration after rejected save: %v", err)
	}
}
