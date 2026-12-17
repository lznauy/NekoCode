package mcp

import (
	"context"
	"os"
	"path/filepath"

	"nekocode/internal/filelock"
)

// Keep the lock inode separate from atomically replaced credential files.
// Every process coordinates refresh, replacement and logout on this file.
func withCredentialLock(ctx context.Context, path string, fn func() error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}
	unlock, err := filelock.AcquireContext(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}
