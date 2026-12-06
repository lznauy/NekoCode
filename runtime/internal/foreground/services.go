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
	r.mu.Lock()
	service, closed := r.services.Models.ImageAttachmentsEnabled, r.closed
	r.mu.Unlock()
	return !closed && service != nil && service()
}

// VisionEnabled reports whether the active model accepts native image input,
// in which case pasted images are encoded as image content parts instead of
// only being reachable through the image_understand tool.
func (r *Runtime) VisionEnabled() bool {
	r.mu.Lock()
	service, closed := r.services.Models.VisionEnabled, r.closed
	r.mu.Unlock()
	return !closed && service != nil && service()
}

func (r *Runtime) mutation(op string, supported bool, fn func() error) error {
	return r.mutationForSession(context.Background(), nil, op, supported, fn)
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

func (r *Runtime) mutationForSession(ctx context.Context, expected *string, op string, supported bool, fn func() error) error {
	if err := r.mutationMu.LockContext(ctx); err != nil {
		return err
	}
	defer r.mutationMu.Unlock()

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
	if r.turn.status != core.RunIdle {
		id, status := r.turn.id, r.turn.status
		r.mu.Unlock()
		return api.NewError(api.ErrorBusy, op, fmt.Sprintf("run %s is %s", id, status))
	}
	if op != "delete_session" && op != "delete_inactive_session" && op != "rewind" && !backgroundSnapshotMutation(op) && r.background.Busy() {
		r.mu.Unlock()
		return api.NewError(api.ErrorBusy, op, "background tasks are active; finish or cancel them before changing execution resources")
	}
	r.mutating = true
	r.mu.Unlock()
	defer func() {
		r.invalidateContext()
		r.mu.Lock()
		r.mutating = false
		r.mu.Unlock()
		if op != "resume_session" && op != "new_session" {
			r.background.Signal()
		}
	}()
	return fn()
}

// These operations replace foreground selections only. Destructive resource
// mutations retain their barrier while any captured execution holds a lease.
func backgroundSnapshotMutation(op string) bool {
	switch op {
	case "set_full_access", "resume_session", "new_session", "set_interaction_mode", "switch_model", "switch_session_model", "set_reasoning_effort", "set_session_reasoning", "apply_session_settings", "select_skill", "clear_selected_skill":
		return true
	}
	return false
}

func (r *Runtime) SwitchModel(name string) (selection api.ModelSelection, err error) {
	err = r.mutation("switch_model", r.services.Models.SwitchModel != nil, func() error {
		selection, err = r.services.Models.SwitchModel(name)
		return err
	})
	return selection, err
}

// SwitchSessionModel changes the active model without persisting a global
// preference. Session-aware transports own restoring it at session switches.
func (r *Runtime) SwitchSessionModel(name string) (selection api.ModelSelection, err error) {
	err = r.mutation("switch_session_model", r.services.Models.SwitchSessionModel != nil, func() error {
		selection, err = r.services.Models.SwitchSessionModel(name)
		return err
	})
	return selection, err
}

// ModelOptions reports the selectable model configurations and the name of
// the active one. It is a read-only projection for session config surfaces.
func (r *Runtime) ModelOptions() ([]api.ModelOption, string) {
	r.mu.Lock()
	service, closed := r.services.Models.ModelOptions, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return nil, ""
	}
	return service()
}

// SetReasoningEffort changes the active model's reasoning effort. It is
// rejected while a run is active.
func (r *Runtime) SetReasoningEffort(effort string) error {
	return r.mutation("set_reasoning_effort", r.services.Models.SetReasoningEffort != nil, func() error {
		return r.services.Models.SetReasoningEffort(effort)
	})
}

// SetSessionReasoning changes reasoning depth without persisting it globally.
func (r *Runtime) SetSessionReasoning(effort string) error {
	return r.mutation("set_session_reasoning", r.services.Models.SetSessionReasoning != nil, func() error {
		return r.services.Models.SetSessionReasoning(effort)
	})
}

// SetFullAccess toggles the full-takeover permission mode. It is rejected
// while a run is active.
func (r *Runtime) SetFullAccess(on bool) error {
	return r.mutation("set_full_access", r.services.Permissions.SetFullAccess != nil, func() error {
		r.services.Permissions.SetFullAccess(on)
		return nil
	})
}

func (r *Runtime) SelectSkill(name string) error {
	return r.changeSelectedSkill(nil, &name)
}

func (r *Runtime) ClearSelectedSkill() error {
	return r.changeSelectedSkill(nil, nil)
}

// SetSelectedSkillIfCurrent applies the displayed selection. An empty name clears it.
func (r *Runtime) SetSelectedSkillIfCurrent(sessionID, name string) error {
	if name == "" {
		return r.changeSelectedSkill(&sessionID, nil)
	}
	return r.changeSelectedSkill(&sessionID, &name)
}

func (r *Runtime) changeSelectedSkill(expected, name *string) error {
	if name != nil {
		return r.mutationForSession(context.Background(), expected, "select_skill", r.services.Skills.SelectSkill != nil, func() error {
			return r.services.Skills.SelectSkill(*name)
		})
	}
	return r.mutationForSession(context.Background(), expected, "clear_selected_skill", r.services.Skills.ClearSelectedSkill != nil, func() error {
		r.services.Skills.ClearSelectedSkill()
		return nil
	})
}

func (r *Runtime) RefreshSkillManagement() (view api.SkillManagementView, err error) {
	err = r.mutation("refresh_extensions", r.services.Skills.RefreshSkillManagement != nil, func() error {
		view = r.services.Skills.RefreshSkillManagement()
		return nil
	})
	return view, err
}

func (r *Runtime) ApplyConfig(config api.ConfigView) (view api.ConfigView, err error) {
	err = r.mutation("apply_config", r.services.Config.ApplyConfig != nil, func() error {
		view, err = r.services.Config.ApplyConfig(config)
		return err
	})
	return view, err
}

// ApplyConfigChanges merges a settings form under the same admission lock as model switches.
func (r *Runtime) ApplyConfigChanges(base, draft api.ConfigView) (view api.ConfigView, err error) {
	apply := r.services.Config.ApplyConfigChanges
	err = r.mutation("apply_config", apply != nil, func() error {
		view, err = apply(base, draft)
		return err
	})
	return view, err
}

func (r *Runtime) ResumeSession(id string) error {
	return r.resumeSession(nil, id)
}

// ResumeSessionIfCurrent changes the selection only while its original owner still matches.
func (r *Runtime) ResumeSessionIfCurrent(expected, id string) error {
	return r.resumeSession(&expected, id)
}

func (r *Runtime) resumeSession(expected *string, id string) error {
	err := r.mutationForSession(context.Background(), expected, "resume_session", r.services.Sessions.ResumeSession != nil, func() error {
		return r.services.Sessions.ResumeSession(id)
	})
	if err == nil || mutationCommitted(err) {
		r.mu.Lock()
		r.sessionRestoreFailed = false
		r.mu.Unlock()
		r.publishSessionChanged("resume", id, true)
		r.background.Signal()
	}
	return err
}

func (r *Runtime) NewSession() (session api.SessionMeta, err error) {
	err = r.mutation("new_session", r.services.Sessions.NewSession != nil, func() error {
		session, err = r.services.Sessions.NewSession()
		return err
	})
	if err == nil || mutationCommitted(err) {
		r.mu.Lock()
		r.sessionRestoreFailed = false
		r.mu.Unlock()
		r.publishSessionChanged("new", session.ID, true)
		r.background.Signal()
	}
	return session, err
}

func (r *Runtime) DeleteSession(id string) error {
	previousID := ""
	err := r.mutation("delete_session", r.services.Sessions.DeleteSession != nil, func() error {
		if r.services.Sessions.CurrentSessionID != nil {
			previousID = r.services.Sessions.CurrentSessionID()
		}
		return r.deleteSessionLocked(id, "delete_session")
	})
	if err == nil || mutationCommitted(err) {
		r.publishSessionChanged("delete", id, previousID == id)
	}
	return err
}

// Caller holds mutationMu so task admission and session selection cannot race deletion.
func (r *Runtime) deleteSessionLocked(id, op string) error {
	if _, err := r.background.RefreshTransferred(id); err != nil {
		return err
	}
	if r.background.SessionBusy(id) {
		return api.NewError(api.ErrorBusy, op, "session has active background work")
	}
	err := r.services.Sessions.DeleteSession(id)
	if err == nil || mutationCommitted(err) {
		r.mu.Lock()
		delete(r.sessionDrafts, id)
		r.mu.Unlock()
		r.background.ForgetBudgets(id)
	}
	return err
}

// ReplaceMCPServers atomically replaces transport-supplied MCP servers owned
// by source. The request context cancels process startup and discovery.
func (r *Runtime) ReplaceMCPServers(ctx context.Context, source string, servers []api.MCPServerSpec) error {
	return r.mutationForSession(ctx, nil, "replace_mcp_servers", r.services.MCP.ReplaceMCPServers != nil, func() error {
		return r.services.MCP.ReplaceMCPServers(ctx, source, servers)
	})
}

func (r *Runtime) publishSessionChanged(reason, changedID string, currentChanged bool) {
	r.publishSessionChange(r.sessionChangedPayload(reason, changedID, currentChanged))
}

func (r *Runtime) publishSessionChange(payload core.SessionPayload) {
	r.events.Publish(core.Event{
		Type: core.EventSessionChanged, Source: core.SourceRef{Kind: "runtime"},
		Payload: payload,
	})
}

func (r *Runtime) sessionChangedPayload(reason, changedID string, currentChanged bool) core.SessionPayload {
	sessionID := ""
	if r.services.Sessions.CurrentSessionID != nil {
		sessionID = r.services.Sessions.CurrentSessionID()
	}
	return core.SessionPayload{ID: sessionID, Reason: reason, ChangedID: changedID, CurrentChanged: currentChanged}
}

func mutationCommitted(err error) bool {
	type committed interface{ MutationCommitted() bool }
	var target committed
	return errors.As(err, &target) && target.MutationCommitted()
}

// Rewind restores checkpointed workspace files while the runtime is idle.
func (r *Runtime) Rewind(ctx context.Context, id string) (message string, err error) {
	err = r.mutationForSession(ctx, nil, "rewind", r.services.Tools.Rewind != nil, func() error {
		message, err = r.services.Tools.Rewind(ctx, id)
		return err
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
	if err := r.renameSessionMetadata(id, name); err != nil {
		return err
	}
	// Observers can reenter the runtime after the metadata write commits.
	r.publishSessionChanged("rename", id, false)
	return nil
}

func (r *Runtime) renameSessionMetadata(id, name string) error {
	// Serialize with session changes and shutdown. Updating a saved label
	// does not change the resources owned by an active run.
	r.mutationMu.Lock()
	defer r.mutationMu.Unlock()
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return api.NewError(api.ErrorClosed, "rename_session", "closed")
	}
	if r.services.Sessions.RenameSession == nil {
		return api.NewError(api.ErrorUnsupported, "rename_session", "capability unavailable")
	}
	return r.services.Sessions.RenameSession(id, name)
}
