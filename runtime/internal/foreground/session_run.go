package foreground

import (
	"context"
	"errors"
	"fmt"

	"nekocode/agent/mode"
	"nekocode/internal/slash"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

// The run owns its temporary selection until it restores the foreground.
// A non-nil scope also applies the transport restrictions to same-session runs.
type scopedSession struct {
	foreground   string
	selected     string
	restoreDraft func() error
}

// Session-scoped protocol runs finish before restoring the foreground session.
// Super Agent tasks can outlive that boundary, so they need a separate protocol
// lifecycle before they can safely be admitted here.
func (s *scopedSession) validateMode(id mode.ID) error {
	if s != nil && id == mode.SuperAgent {
		return api.NewError(api.ErrorUnsupported, "start_run_in_session", "session-scoped runs do not support Super Agent mode")
	}
	return nil
}

func sessionModeRecoveryCommand(input string) bool {
	name, args := slash.Split(input)
	return name == "/mode" && (args == string(mode.Standard) || args == string(mode.Plan))
}

// Navigation commands can change the selection in the run goroutine.
func selectsSession(name, args string) bool {
	return name == "/new" || name == "/fork" || name == "/sessions" && args != ""
}

// Reject invalid requests before selecting a session.
func (r *Runtime) validateSessionRunInput(ctx context.Context, input core.Input) error {
	if err := r.validateRunInput(ctx, input, "start_run_in_session"); err != nil {
		return err
	}
	name, args := slash.Split(input.Text)
	if selectsSession(name, args) {
		return api.NewError(api.ErrorUnsupported, api.OpScopedSessionNavigation, "session navigation is unavailable during a session-scoped run")
	}
	if name == "/mode" && args == string(mode.SuperAgent) {
		return api.NewError(api.ErrorUnsupported, "start_run_in_session", "session-scoped runs do not support Super Agent mode")
	}
	return nil
}

// StartRunInSession atomically selects or creates a session and starts a run.
// The previously active session is restored before the runtime becomes idle.
func (r *Runtime) StartRunInSession(ctx context.Context, sessionID string, input core.Input) (core.RunID, string, error) {
	if err := r.mutationMu.LockContext(ctx); err != nil {
		return "", "", err
	}
	var recovery core.Event
	defer func() { r.releaseMutation(recovery) }()
	if err := r.validateSessionRunInput(ctx, input); err != nil {
		return "", "", err
	}
	if r.services.Sessions.CurrentSessionID == nil || r.services.Sessions.ResumeSession == nil || r.services.Sessions.NewSession == nil {
		return "", "", api.NewError(api.ErrorUnsupported, "start_run_in_session", "session capability unavailable")
	}
	r.mu.Lock()
	problem := r.checkRunStartLocked("start_run_in_session", "")
	active := r.turn
	r.mu.Unlock()
	if problem != nil {
		return "", "", problem
	}
	if active.status != core.RunIdle {
		return active.id, "", api.NewError(api.ErrorBusy, "start_run_in_session", fmt.Sprintf("run %s is %s", active.id, active.status))
	}

	scope := &scopedSession{foreground: r.selectedSessionID(), selected: sessionID}
	if r.background.Busy(scope.foreground, sessionID) {
		return "", "", api.NewError(api.ErrorBusy, "start_run_in_session", "background tasks are active in the current or requested session")
	}

	var err error
	if sessionID == "" || sessionID != scope.foreground {
		scope.restoreDraft, err = r.captureSessionDraft()
		if err != nil {
			return "", "", err
		}
		scope.selected, err = r.selectScopedSession(sessionID)
	}
	var turn foregroundTurn
	if err == nil {
		turn, err = r.startRunLocked(ctx, input, scope, "", nil)
	}
	// A rejected selection leaves the live foreground untouched. Reloading
	// it could discard its last readable state after another window deleted it.
	if err != nil && r.selectedSessionID() != scope.foreground {
		var restoreErr error
		_, recovery, restoreErr = r.restoreForeground(scope)
		err = errors.Join(err, restoreErr)
	}
	return turn.id, scope.selected, err
}

func (r *Runtime) selectScopedSession(id string) (string, error) {
	if id == "" {
		session, err := r.services.Sessions.NewSession()
		return session.ID, err
	}
	r.mu.Lock()
	restore := r.sessionDrafts[id]
	r.mu.Unlock()
	if restore != nil {
		return id, restore()
	}
	return id, r.services.Sessions.ResumeSession(id)
}

func (r *Runtime) captureSessionDraft() (func() error, error) {
	if r.services.Sessions.CaptureDraft == nil {
		return nil, nil
	}
	return r.services.Sessions.CaptureDraft()
}

func (r *Runtime) finishScopedSession(scope *scopedSession) (bool, error) {
	if scope.foreground == scope.selected {
		r.contextView.invalidate()
		return false, nil
	}
	draft, captureErr := r.captureSessionDraft()
	r.mu.Lock()
	if draft == nil {
		delete(r.sessionDrafts, scope.selected)
	} else {
		if r.sessionDrafts == nil {
			r.sessionDrafts = make(map[string]func() error)
		}
		r.sessionDrafts[scope.selected] = draft
	}
	r.mu.Unlock()
	fallback, change, restoreErr := r.restoreForeground(scope)
	if change.Type != "" {
		r.events.Publish(change)
	}
	return fallback, errors.Join(captureErr, restoreErr)
}

// Both failed admission and completed runs restore the same foreground. Only
// a permanent change of identity should be visible to list and history readers.
func (r *Runtime) restoreForeground(scope *scopedSession) (bool, core.Event, error) {
	var err error
	fallback := false
	switch {
	case scope.restoreDraft != nil:
		err = scope.restoreDraft()
	case scope.foreground == "":
		_, err = r.services.Sessions.NewSession()
	default:
		err = r.services.Sessions.ResumeSession(scope.foreground)
	}
	// A failed draft restoration must leave the draft recoverable. For a
	// missing saved session or empty foreground, allow one fresh fallback.
	if scope.restoreDraft == nil && !mutationApplied(err) {
		_, nextErr := r.services.Sessions.NewSession()
		if mutationApplied(nextErr) {
			fallback, err = true, nextErr
		} else {
			err = errors.Join(err, nextErr)
		}
	}
	// Both rejected and completed runs can have cached a temporary session.
	// Invalidate it before publishing a fallback or allowing a new run.
	r.contextView.invalidate()
	restored := mutationApplied(err)
	r.mu.Lock()
	r.sessionRestoreFailed = !restored
	r.mu.Unlock()
	if !restored {
		return false, core.Event{}, err
	}
	current := r.selectedSessionID()
	if current == scope.foreground {
		return fallback, core.Event{}, err
	}
	return fallback, sessionEvent(core.SessionPayload{ID: current, ChangedID: current, Reason: "new", CurrentChanged: true}), err
}
