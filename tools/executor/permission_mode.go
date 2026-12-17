package executor

import (
	"sync/atomic"

	"nekocode/tools/permission"
)

// PermissionSource belongs to a session. Workers retain only this mode and
// its approval epoch, even when the foreground executor is replaced.
type PermissionSource struct {
	state atomic.Pointer[permissionModeState]
}

type permissionModeState struct {
	mode  permission.Mode
	epoch uint64
}

func (s *PermissionSource) load() permissionModeState {
	if s != nil {
		if state := s.state.Load(); state != nil {
			return *state
		}
	}
	return permissionModeState{}
}

func (s *PermissionSource) Mode() permission.Mode { return s.load().mode }

// A round trip through another mode invalidates pending approvals. Setting
// the same mode again preserves them.
func (s *PermissionSource) SetMode(mode permission.Mode) {
	for {
		prev := s.state.Load()
		var state permissionModeState
		if prev != nil {
			state = *prev
		}
		if mode == state.mode {
			return
		}
		next := &permissionModeState{mode: mode, epoch: state.epoch + 1}
		if s.state.CompareAndSwap(prev, next) {
			return
		}
	}
}

// BindPermissionSource switches the foreground executor to a session.
// Existing children retain their original source and permission ceilings.
func (e *Executor) BindPermissionSource(source *PermissionSource) {
	e.fnMu.Lock()
	defer e.fnMu.Unlock()
	if source == nil {
		source = new(PermissionSource)
	}
	if e.localMode != source {
		e.localMode = source
		e.permRevision++
	}
}

// A child inherits a read-only source. Reading it while holding the child
// lock must never require the parent lock.
func (e *Executor) permissionSourceLocked() func() permissionModeState {
	if e.modeSource != nil {
		return e.modeSource
	}
	return e.localMode.load
}

func (e *Executor) permissionModeStateLocked() permissionModeState {
	return e.permissionSourceLocked()()
}

func (e *Executor) PermissionMode() permission.Mode {
	e.fnMu.RLock()
	defer e.fnMu.RUnlock()
	return e.permissionModeStateLocked().mode
}

func (e *Executor) FullAccess() bool { return e.PermissionMode() == permission.ModeFull }

func (e *Executor) SetFullAccess(on bool) {
	e.fnMu.Lock()
	defer e.fnMu.Unlock()
	if on {
		e.localMode.SetMode(permission.ModeFull)
	} else if e.localMode.Mode() == permission.ModeFull {
		e.localMode.SetMode(permission.ModeManual)
	}
}

func (e *Executor) SetPermissionMode(mode permission.Mode) {
	e.fnMu.Lock()
	defer e.fnMu.Unlock()
	e.localMode.SetMode(mode)
}
