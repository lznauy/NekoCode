//go:build windows

package filelock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func lock(file *os.File) error {
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &windows.Overlapped{})
}

// LockShared waits for shared access to an open file, including a read-only handle.
func LockShared(file *os.File) error {
	return windows.LockFileEx(windows.Handle(file.Fd()), 0, 0, 1, 0, &windows.Overlapped{})
}

// TryLock attempts an exclusive lock on an open file. Contention returns false
// without waiting; closing the file releases an acquired lock.
func TryLock(f *os.File) (bool, error) {
	return tryLock(f, windows.LOCKFILE_EXCLUSIVE_LOCK)
}

func TryShared(f *os.File) (bool, error) { return tryLock(f, 0) }

func tryLock(f *os.File, flags uint32) (bool, error) {
	err := windows.LockFileEx(windows.Handle(f.Fd()), flags|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return err == nil, err
}

func unlockFile(f *os.File) error {
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &windows.Overlapped{})
}

func openWorkspaceAttributes(path string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

func workspaceName(path string) string {
	name := strings.ToLower(path)
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		h, err := openWorkspaceAttributes(dir)
		if errors.Is(err, os.ErrNotExist) && dir != filepath.Dir(dir) {
			continue
		}
		if err == nil {
			var flags uint32
			err = windows.GetFileInformationByHandleEx(h, windows.FileCaseSensitiveInfo, (*byte)(unsafe.Pointer(&flags)), uint32(unsafe.Sizeof(flags)))
			windows.CloseHandle(h)
			if err == nil && flags&windows.FILE_CS_FLAG_CASE_SENSITIVE_DIR != 0 {
				name = path
			}
		}
		break
	}
	return name
}

func workspaceKeys(path string) (workspacePath, error) {
	name := workspaceName(path)
	h, err := openWorkspaceAttributes(path)
	if errors.Is(err, os.ErrNotExist) {
		return workspacePath{name: name}, nil
	}
	if err != nil {
		return workspacePath{}, err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return workspacePath{}, err
	}
	return workspacePath{name: name, object: fmt.Sprintf("object:%d:%d:%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), aliasable: info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 || info.NumberOfLinks > 1}, nil
}
