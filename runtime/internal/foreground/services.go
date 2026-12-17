package foreground

import (
	"context"
	"errors"
	"fmt"

	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

// ImageAttachmentsEnabled reports whether the active runtime can consume
// pasted image attachments: natively (vision model) or through a configured
// image-understanding tool.
func (r *Runtime) ImageAttachmentsEnabled() bool {
	return readService(r, r.services.Models.ImageAttachmentsEnabled)
}

// VisionEnabled reports whether the active model accepts native image input,
// in which case pasted images are encoded as image content parts instead of
// only being reachable through the image_understand tool.
func (r *Runtime) VisionEnabled() bool {
	return readService(r, r.services.Models.VisionEnabled)
}

type mutationPolicy uint8

const (
	requireBackgroundIdle mutationPolicy = iota
	allowBackgroundWork
	// Renaming a saved session does not change the resources used by a run.
	metadataOnly
)

func (r *Runtime) mutation(op string, policy mutationPolicy, supported bool, fn func() error) error {
	return r.mutate(context.Background(), nil, op, policy, supported, func(context.Context) (core.Event, error) {
		return core.Event{}, fn()
	})
}

// Caller holds mutationMu through the session-specific operation.
func (r *Runtime) checkDisplayedSession(expected *string, op string) error {
	if expected == nil {
		return nil
	}
	r.mu.Lock()
	selecting := r.turn.execution != nil && r.turn.execution.selectsSession
	r.mu.Unlock()
	if selecting {
		return api.NewError(api.ErrorBusy, op, "session selection in progress")
	}
	if r.CurrentSessionID() != *expected {
		return api.NewError(api.ErrorConflict, op, "the displayed session is no longer current; check the active session and retry")
	}
	return nil
}

// Host changes produce their event while the selection is still exclusive.
func (r *Runtime) mutate(ctx context.Context, expected *string, op string, policy mutationPolicy, supported bool, fn func(context.Context) (core.Event, error)) (err error) {
	if err := r.mutationMu.LockContext(ctx); err != nil {
		return err
	}
	var event core.Event
	var cancel context.CancelFunc
	defer func() {
		if cancel != nil {
			cancel()
			r.contextView.invalidate()
			r.mu.Lock()
			r.cancelMutation = nil
			r.mu.Unlock()
			defer r.background.Signal()
		}
		r.releaseMutation(event)
	}()

	if err := r.checkDisplayedSession(expected, op); err != nil {
		return err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return api.NewError(api.ErrorClosed, op, "closed")
	}
	if !supported {
		r.mu.Unlock()
		return api.NewError(api.ErrorUnsupported, op, "capability unavailable")
	}
	if policy != metadataOnly && r.turn.status != core.RunIdle {
		id, status := r.turn.id, r.turn.status
		r.mu.Unlock()
		return api.NewError(api.ErrorBusy, op, fmt.Sprintf("run %s is %s", id, status))
	}
	if policy == requireBackgroundIdle && r.background.Busy() {
		r.mu.Unlock()
		return api.NewError(api.ErrorBusy, op, "background tasks are active; finish or cancel them before changing execution resources")
	}
	if policy != metadataOnly {
		ctx, cancel = context.WithCancel(ctx)
		r.cancelMutation = cancel
	}
	r.mu.Unlock()
	event, err = fn(ctx)
	return err
}

// Keep the next writer behind the event's history and ordered projections.
// Ordinary observers must be free to start another operation synchronously.
func (r *Runtime) releaseMutation(event core.Event) {
	if event.Type == "" {
		r.mutationMu.Unlock()
		return
	}
	r.events.PublishCommitted([]core.Event{event}, r.mutationMu.Unlock)
}

func (r *Runtime) SelectSkill(name string) error {
	return r.mutation("select_skill", allowBackgroundWork, r.services.Skills.SelectSkill != nil, func() error {
		return r.services.Skills.SelectSkill(name)
	})
}

func (r *Runtime) ClearSelectedSkill() error {
	return r.mutation("clear_selected_skill", allowBackgroundWork, r.services.Skills.ClearSelectedSkill != nil, func() error {
		r.services.Skills.ClearSelectedSkill()
		return nil
	})
}

func (r *Runtime) RefreshSkillManagement() (view api.SkillManagementView, err error) {
	refresh := r.services.Skills.RefreshSkillManagement
	err = r.mutate(context.Background(), nil, "refresh_extensions", requireBackgroundIdle, refresh != nil, func(ctx context.Context) (core.Event, error) {
		view = refresh()
		return core.Event{}, ctx.Err()
	})
	return view, err
}

func (r *Runtime) ApplyConfig(config api.ConfigView) (view api.ConfigView, err error) {
	err = r.mutation("apply_config", requireBackgroundIdle, r.services.Config.ApplyConfig != nil, func() error {
		view, err = r.services.Config.ApplyConfig(config)
		return err
	})
	return view, err
}

// ApplyConfigChanges merges a settings form under the same admission lock as model switches.
func (r *Runtime) ApplyConfigChanges(base, draft api.ConfigView) (view api.ConfigView, err error) {
	apply := r.services.Config.ApplyConfigChanges
	err = r.mutation("apply_config", requireBackgroundIdle, apply != nil, func() error {
		view, err = apply(base, draft)
		return err
	})
	return view, err
}

func (r *Runtime) ResumeSession(id string) error {
	resume := r.services.Sessions.ResumeSession
	return r.mutate(context.Background(), nil, "resume_session", allowBackgroundWork, resume != nil, func(context.Context) (core.Event, error) {
		return r.selectedSession("resume", id, resume(id))
	})
}

func (r *Runtime) NewSession() (session api.SessionMeta, err error) {
	create := r.services.Sessions.NewSession
	err = r.mutate(context.Background(), nil, "new_session", allowBackgroundWork, create != nil, func(context.Context) (core.Event, error) {
		session, err = create()
		return r.selectedSession("new", session.ID, err)
	})
	return session, err
}

func (r *Runtime) selectedSession(reason, id string, err error) (core.Event, error) {
	if !mutationApplied(err) {
		return core.Event{}, err
	}
	current := r.selectedSessionID()
	r.mu.Lock()
	r.sessionRestoreFailed = false
	delete(r.sessionDrafts, current)
	r.mu.Unlock()
	if id == "" {
		id = current
	}
	return sessionEvent(core.SessionPayload{ID: current, Reason: reason, ChangedID: id, CurrentChanged: true}), err
}

// An admitted operation can finish while Close waits for it to drain.
func (r *Runtime) selectedSessionID() string {
	if current := r.services.Sessions.CurrentSessionID; current != nil {
		return current()
	}
	return ""
}

func (r *Runtime) DeleteSession(id string) error {
	return r.deleteSession(id, false)
}

// DeleteInactiveSession serializes retention cleanup with all session changes.
func (r *Runtime) DeleteInactiveSession(id string) error {
	return r.deleteSession(id, true)
}

func (r *Runtime) deleteSession(id string, inactiveOnly bool) error {
	op := "delete_session"
	s := r.services.Sessions
	supported := s.DeleteSession != nil
	if inactiveOnly {
		op = "delete_inactive_session"
		supported = supported && s.CurrentSessionID != nil
	}
	return r.mutate(context.Background(), nil, op, allowBackgroundWork, supported, func(context.Context) (core.Event, error) {
		current := r.selectedSessionID()
		if inactiveOnly && current == id {
			return core.Event{}, api.NewError(api.ErrorConflict, op, "session is currently active")
		}
		if _, err := r.background.RefreshTransferred(id); err != nil {
			return core.Event{}, err
		}
		if r.background.SessionBusy(id) {
			return core.Event{}, api.NewError(api.ErrorBusy, op, "session has active background work")
		}
		err := s.DeleteSession(id)
		if !mutationApplied(err) {
			return core.Event{}, err
		}
		r.mu.Lock()
		delete(r.sessionDrafts, id)
		r.mu.Unlock()
		r.background.ForgetBudgets(id)
		return sessionEvent(core.SessionPayload{ID: r.selectedSessionID(), ChangedID: id, Reason: "delete", CurrentChanged: current == id}), err
	})
}

// ReplaceMCPServers atomically replaces transport-supplied MCP servers owned
// by source. The request context cancels process startup and discovery.
func (r *Runtime) ReplaceMCPServers(ctx context.Context, source string, servers []api.MCPServerSpec) error {
	return r.mutate(ctx, nil, "replace_mcp_servers", requireBackgroundIdle, r.services.MCP.ReplaceMCPServers != nil, func(ctx context.Context) (core.Event, error) {
		return core.Event{}, r.services.MCP.ReplaceMCPServers(ctx, source, servers)
	})
}

func sessionEvent(payload core.SessionPayload) core.Event {
	return core.Event{Type: core.EventSessionChanged, Source: core.SourceRef{Kind: "runtime"}, Payload: payload}
}

func mutationApplied(err error) bool {
	if err == nil {
		return true
	}
	type committed interface{ MutationCommitted() bool }
	var target committed
	return errors.As(err, &target) && target.MutationCommitted()
}

// Rewind restores checkpointed workspace files while the runtime is idle.
func (r *Runtime) Rewind(ctx context.Context, id string) (message string, err error) {
	err = r.mutate(ctx, nil, "rewind", allowBackgroundWork, r.services.Tools.Rewind != nil, func(ctx context.Context) (core.Event, error) {
		message, err = r.services.Tools.Rewind(ctx, id)
		return core.Event{}, err
	})
	return
}

func (r *Runtime) MCPAuthorizationAction(name, action, revision string) error {
	// Deliberately not wrapped in mutation: authorization starts or cancels a
	// background browser flow that touches no run state, and the 5-minute
	// authorization window regularly overlaps a running task.
	r.mu.Lock()
	closed, supported := r.closed, r.services.MCP.MCPAuthorizationAction != nil
	r.mu.Unlock()
	if closed {
		return api.NewError(api.ErrorClosed, "mcp_authorization", "closed")
	}
	if !supported {
		return api.NewError(api.ErrorUnsupported, "mcp_authorization", "capability unavailable")
	}
	return r.services.MCP.MCPAuthorizationAction(name, action, revision)
}

// RenameSession only changes the display name of a saved session.
func (r *Runtime) RenameSession(id, name string) error {
	rename := r.services.Sessions.RenameSession
	return r.mutate(context.Background(), nil, "rename_session", metadataOnly, rename != nil, func(context.Context) (core.Event, error) {
		err := rename(id, name)
		if !mutationApplied(err) {
			return core.Event{}, err
		}
		return sessionEvent(core.SessionPayload{ID: r.selectedSessionID(), Reason: "rename", ChangedID: id}), err
	})
}
