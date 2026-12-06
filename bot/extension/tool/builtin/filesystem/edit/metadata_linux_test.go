package edit

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestEditPreservesExtendedAttributes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	writeFile(t, path, "before")
	const key = "user.comment"
	if err := unix.Setxattr(path, key, []byte("reviewed"), 0); errors.Is(err, unix.ENOTSUP) {
		t.Skip("filesystem lacks extended attributes")
	} else if err != nil {
		t.Fatal(err)
	}
	// The caller owns this directory entry and can replace it atomically even
	// when the file itself does not allow in-place writes.
	if err := os.Chmod(path, 0444); err != nil {
		t.Fatal(err)
	}
	if _, err := (&EditTool{}).Execute(editTestContext(dir), map[string]any{
		"path": path, "oldString": "before", "newString": "after",
	}); err != nil {
		t.Fatal(err)
	}
	var data [16]byte
	n, err := unix.Getxattr(path, key, data[:])
	if err != nil || string(data[:n]) != "reviewed" {
		t.Fatalf("edit lost extended attribute: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0444 {
		t.Fatalf("edit changed read-only file mode: %v, %v", info, err)
	}
}
