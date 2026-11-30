//go:build !unix && !windows

package filelock

import (
	"errors"
	"os"
)

func lock(*os.File) error {
	return errors.New("file locking is unsupported on this platform")
}

func LockShared(file *os.File) error { return lock(file) }

// TryLock attempts an exclusive lock on an open file. Contention returns false
// without waiting; closing the file releases an acquired lock.
func TryLock(*os.File) (bool, error) {
	return false, errors.New("file locking is unsupported on this platform")
}

func TryShared(f *os.File) (bool, error) { return TryLock(f) }

func unlockFile(f *os.File) error { return errors.New("file locking is unsupported on this platform") }

func workspaceKeys(string) (workspacePath, error) {
	return workspacePath{}, errors.New("file locking is unsupported on this platform")
}

func workspaceName(path string) string { return path }
