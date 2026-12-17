// Package cleanup handles best-effort resource release.
package cleanup

import (
	"io"
	"os"
)

// Close releases a read handle or a resource whose operation has already
// finished. Writers must check Close themselves before reporting success.
func Close(c io.Closer) {
	_ = c.Close()
}

// Remove discards a temporary file which may already have been renamed.
func Remove(path string) { _ = os.Remove(path) }

// RemoveSameFile skips a missing or replaced path. The check is best effort:
// filesystems do not guarantee an atomic comparison and removal by identity.
func RemoveSameFile(path string, original os.FileInfo) error {
	current, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || original == nil || !original.Mode().IsRegular() || !os.SameFile(original, current) {
		return err
	}
	return os.Remove(path)
}

// RemoveAll discards a temporary working directory.
func RemoveAll(path string) { _ = os.RemoveAll(path) }
