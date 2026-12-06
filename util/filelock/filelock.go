// Package filelock coordinates local processes through stable lock files.
package filelock

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"nekocode/util/fs"
)

// Acquire waits for exclusive access to path. Call the returned function to
// release the lock. The file must remain in place across releases so that all
// waiters lock the same file, including while application data is replaced.
func Acquire(path string) (func(), error) {
	return AcquireContext(context.Background(), path)
}

// AcquireContext stops waiting for the lock when ctx is cancelled.
func AcquireContext(ctx context.Context, path string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	return acquireInDir(ctx, path)
}

// AcquireInExistingDir acquires a lock without recreating its parent directory.
func AcquireInExistingDir(path string) (func(), error) {
	return AcquireInExistingDirContext(context.Background(), path)
}

// AcquireInExistingDirContext waits without recreating the directory and honors cancellation.
func AcquireInExistingDirContext(ctx context.Context, path string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return acquireInDir(ctx, path)
}

func acquireInDir(ctx context.Context, path string) (func(), error) {
	file, err := fs.OpenRegularFileWithFlags(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := wait(ctx, file); err != nil {
		file.Close()
		return nil, err
	}
	return func() { file.Close() }, nil
}

func wait(ctx context.Context, file *os.File) error {
	if ctx.Done() == nil {
		return lock(file)
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		locked, err := TryLock(file)
		if err != nil || locked {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// OpenInRoot refuses aliases and verifies the identity of existing locks.
func OpenInRoot(root *os.Root, path string) (*os.File, error) {
	f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if os.IsExist(err) {
		info, statErr := root.Lstat(path)
		if statErr != nil {
			return nil, statErr
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("lock file is not a regular file")
		}
		f, err = root.OpenFile(path, os.O_RDWR, 0600)
		if err == nil {
			opened, statErr := f.Stat()
			if statErr != nil || !os.SameFile(info, opened) {
				f.Close()
				return nil, fmt.Errorf("lock file changed while opening")
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}
