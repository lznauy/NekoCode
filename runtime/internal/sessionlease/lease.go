// Package sessionlease manages ownership of a session's background scheduler across processes.
package sessionlease

import (
	"errors"
	"os"
	"path/filepath"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
)

// Lease is installed after recovery. Its caller serializes pin and dirty-state
// changes with the same mutex that protects the session's task inventory.
type Lease struct {
	release func()
	users   int
	recheck bool
	Dirty   bool
}

func Acquire(statePath string) (*Lease, error) {
	l := &Lease{users: 1}
	if statePath != "" {
		release, err := filelock.BackgroundOwner(filepath.Dir(statePath))
		if err != nil {
			return nil, err
		}
		l.release = release
	}
	return l, nil
}

func (l *Lease) Pin() { l.users++ }

// Unpin reports whether the last reader should wake the idle-owner check.
func (l *Lease) Unpin() bool {
	l.users--
	return l.users == 0 && l.recheck
}

// InUse registers interest in the last pin dropping when release is deferred.
func (l *Lease) InUse() bool {
	l.recheck = l.users != 0
	return l.recheck
}

func (l *Lease) Persistent() bool { return l.release != nil }

func (l *Lease) Close() {
	if l.release != nil {
		l.release()
		l.release = nil
	}
}

// OpenSnapshot returns a complete revision and whether its scheduler was absent
// at open. The probe is released before the caller decodes or recovers records.
// A missing state file has no revision and does not need a lock directory.
func OpenSnapshot(path string) (*os.File, bool, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	probe, err := filelock.BackgroundProbe(filepath.Dir(path))
	orphan := err == nil
	if err != nil && !errors.Is(err, filelock.ErrSessionActive) {
		return nil, false, err
	}
	if probe != nil {
		defer cleanup.Close(probe)
	}
	file, err := fs.OpenRegularFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return file, orphan, err
}
