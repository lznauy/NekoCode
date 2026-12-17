package filelock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"nekocode/internal/cleanup"
)

var ErrSessionActive = errors.New("session has active background work in another runtime")

// SessionActivity holds the parent alive for workers and schedulers. Deletion
// takes the exclusive form and marks the file before removing the session.
// The stable file lives outside the tree that deletion removes.
func SessionActivity(directory string, deleting bool) (*os.File, error) {
	f, err := trySessionLock(directory, "activity", !deleting)
	if err != nil {
		return nil, err
	}
	if !deleting {
		info, err := f.Stat()
		if err != nil || info.Size() != 0 {
			_ = f.Close()
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("session was deleted: %w", os.ErrNotExist)
		}
	}
	return f, nil
}

// BackgroundOwner elects one scheduler for this session's durable receipts.
func BackgroundOwner(directory string) (func(), error) {
	activity, err := SessionActivity(directory, false)
	if err != nil {
		return nil, err
	}
	for {
		owner, err := trySessionLock(directory, "scheduler", false)
		if err == nil {
			return func() { _ = owner.Close(); _ = activity.Close() }, nil
		}
		if errors.Is(err, ErrSessionActive) {
			probe, probeErr := BackgroundProbe(directory)
			if probeErr == nil {
				// Only observers are acquiring the immutable state file. They release
				// the shared probe before decoding or consulting child usage.
				_ = probe.Close()
				time.Sleep(time.Millisecond)
				continue
			}
			err = probeErr
		}
		_ = activity.Close()
		return nil, err
	}
}

// BackgroundProbe takes a shared lock while opening a receipt snapshot.
// Only a live scheduler can exclude it.
func BackgroundProbe(directory string) (*os.File, error) {
	return trySessionLock(directory, "scheduler", true)
}

func trySessionLock(directory, kind string, shared bool) (*os.File, error) {
	namespace := filepath.Dir(directory)
	// Use the session's directory name as the lock filename so both follow
	// the same filesystem's case rules, including for durable deletion marks.
	lockDir := filepath.Join(filepath.Dir(namespace), ".session-locks", kind, filepath.Base(namespace))
	if err := os.MkdirAll(lockDir, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(lockDir)
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(root)
	f, err := OpenInRoot(root, filepath.Base(directory))
	if err != nil {
		return nil, err
	}
	try := TryLock
	if shared {
		try = TryShared
	}
	ok, err := try(f)
	if err != nil || !ok {
		_ = f.Close()
		if err == nil {
			err = ErrSessionActive
		}
		return nil, err
	}
	return f, nil
}
