//go:build unix

package filelock

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func lock(file *os.File) error {
	return flock(file, unix.LOCK_EX)
}

// LockShared waits for shared access to an open file, including a read-only handle.
func LockShared(file *os.File) error { return flock(file, unix.LOCK_SH) }

func flock(file *os.File, how int) error {
	for {
		err := unix.Flock(int(file.Fd()), how)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// TryLock attempts an exclusive lock on an open file. Contention returns false
// without waiting; closing the file releases an acquired lock.
func TryLock(f *os.File) (bool, error) {
	return tryLock(f, unix.LOCK_EX)
}

func TryShared(f *os.File) (bool, error) { return tryLock(f, unix.LOCK_SH) }

func tryLock(f *os.File, mode int) (bool, error) {
	err := flock(f, mode|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return false, nil
	}
	return err == nil, err
}

func unlockFile(f *os.File) error { return flock(f, unix.LOCK_UN) }

func workspaceKeys(path string) (workspacePath, error) {
	name := workspaceName(path)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return workspacePath{name: name}, nil
	}
	if err != nil {
		return workspacePath{}, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	return workspacePath{name: name, object: fmt.Sprintf("object:%d:%d", stat.Dev, stat.Ino), aliasable: info.IsDir() || stat.Nlink > 1}, nil
}
