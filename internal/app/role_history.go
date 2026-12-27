package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"slices"

	"nekocode/agent/contextmgr"
	"nekocode/agent/mode"
	"nekocode/agent/policy/ledger"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session"
	"nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/permission"
)

// historyRole hashes stable role inputs. Run IDs and model cache counters do
// not participate. Credentials used by a binding are never written to history.
func (b *Bot) historyRole() types.RoleIdentity {
	return b.historyScope(b.permissions.current(), false).Role
}

// Capture the role configuration once. Each revision uses the historical byte
// layout so existing receipts can be checked without rewriting their owners.
func (b *Bot) historyScope(access permission.Mode, includeReports bool) protocol.TaskRoleScope {
	current := sha256.New()
	var lower [2]hash.Hash
	var sink io.Writer = current
	if includeReports && access > permission.ModeManual {
		writers := []io.Writer{current}
		for mode := permission.ModeManual; mode < access; mode++ {
			lower[mode] = sha256.New()
			writers = append(writers, lower[mode])
		}
		sink = io.MultiWriter(writers...)
	}
	enc := json.NewEncoder(sink)
	if b.role.declared != nil {
		profile := *b.role.declared
		if profile.Package != nil {
			pkg := *profile.Package
			// History follows the parsed manifest, independently of YAML formatting.
			pkg.Digest = [32]byte{}
			profile.Package = &pkg
		}
		_ = enc.Encode(profile)
	}
	var persisted []permission.WorkspaceRoot
	var grants string
	if b.cwd != "" {
		var err error
		persisted, grants, err = permission.NewStore(b.cwd).RoleAuthority()
		if err != nil {
			grants = "permission/store-unavailable"
		}
	}
	if b.cfg != nil {
		_ = enc.Encode(b.cfg.Permissions)
		_ = enc.Encode(b.configuredWorkspaceRoots(persisted))
	}
	_ = json.NewEncoder(current).Encode(access)
	for mode, h := range lower {
		if h != nil {
			_ = json.NewEncoder(h).Encode(permission.Mode(mode))
		}
	}
	if grants != "" {
		_ = enc.Encode(grants)
	}
	if b.policy != nil {
		_ = enc.Encode(b.policy.Configuration().Hash)
	}
	binding := b.role.binding.Load()
	if b.ext == nil {
		_ = enc.Encode(map[string]string{})
	} else {
		_ = b.ext.WriteRoleHistory(sink, binding)
	}
	if b.toolbox != nil {
		descriptors := b.toolbox.Registry.DescriptorsMatching(func(entry tools.Entry) bool {
			return b.role.declared == nil || binding != nil && slices.Contains(binding.Profile.Tools, entry.Tool.Name())
		})
		for _, tool := range descriptors {
			_ = enc.Encode(toolContract(tool))
		}
	}
	scope := protocol.TaskRoleScope{Role: types.RoleIdentity{ID: b.role.declared.HistoryID(), Revision: fmt.Sprintf("%x", current.Sum(nil))}}
	for mode, h := range lower {
		if h != nil {
			scope.ReportRevisions[mode] = fmt.Sprintf("%x", h.Sum(nil))
		}
	}
	return scope
}

// toolContract strips prose descriptions so wording edits do not invalidate
// role history while capability or parameter schema changes still do.
func toolContract(d core.Descriptor) core.Descriptor {
	out := core.Descriptor{Name: d.Name}
	if len(d.Parameters) > 0 {
		out.Parameters = make([]core.Parameter, len(d.Parameters))
		for i, p := range d.Parameters {
			out.Parameters[i] = core.Parameter{
				Name:       p.Name,
				Type:       p.Type,
				Required:   p.Required,
				Enum:       p.Enum,
				Items:      schemaContract(p.Items),
				Properties: schemaMapContract(p.Properties),
			}
		}
	}
	return out
}

func schemaContract(s *core.Schema) *core.Schema {
	if s == nil {
		return nil
	}
	return &core.Schema{
		Type:       s.Type,
		Enum:       s.Enum,
		Items:      schemaContract(s.Items),
		Properties: schemaMapContract(s.Properties),
		Required:   s.Required,
	}
}

func schemaMapContract(m map[string]core.Schema) map[string]core.Schema {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]core.Schema, len(m))
	for k, v := range m {
		out[k] = *schemaContract(&v)
	}
	return out
}

// Capture the role once for the history projection and the execution that
// consumes it. A skill or slash command can also switch the active revision.
func (b *Bot) prepareRoleHistory(ctx context.Context, runID string) (protocol.TaskRoleScope, error) {
	if err := ctx.Err(); err != nil {
		return protocol.TaskRoleScope{}, err
	}
	if b.sessions.ctxMgr == nil {
		return protocol.TaskRoleScope{}, nil
	}
	// Readers bind a role, its history and its output directory together.
	// Keep their session pinned until all three agree, including on skill selection.
	b.sessions.mu.Lock()
	defer b.sessions.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return protocol.TaskRoleScope{}, err
	}
	old, mixed := b.sessions.ctxMgr.RoleState()
	b.mu.Lock()
	if b.ag == nil || b.ext == nil {
		b.mu.Unlock()
		return protocol.TaskRoleScope{Role: old.RoleIdentity, Mixed: mixed}, nil
	}
	scope := b.historyScope(b.permissions.current(), runID != "")
	b.mu.Unlock()
	actor := types.MessageActor{RoleIdentity: scope.Role, RunID: runID}
	if old.RoleIdentity == scope.Role && (runID != "" || !b.sessions.ctxMgr.NeedsHistoryRepair(scope.Role)) {
		b.sessions.ctxMgr.SetRole(actor, nil)
		scope.Mixed = mixed
		return scope, nil
	}
	var projected *contextmgr.RoleHistory
	if window, ok := b.sessions.ctxMgr.RoleHistoryWindow(); ok {
		transcript := b.sessions.store.ActiveTranscript(b.sessions.ctxMgr)
		var err error
		projected, err = projectRoleHistory(ctx, scope.Role, window, transcript)
		if err != nil {
			return protocol.TaskRoleScope{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return protocol.TaskRoleScope{}, err
	}
	b.sessions.ctxMgr.SetRole(actor, projected)
	b.restoreActorState(nil, ledger.Snapshot{})
	b.bindSessionResources(false)
	_, scope.Mixed = b.sessions.ctxMgr.RoleState()
	return scope, nil
}

// Check the saved role and mode before project reload or any session change.
func (r *mainRole) resumeContext(snapshot *session.Snapshot) (contextmgr.ManagerSnapshot, error) {
	if err := r.checkMode(mode.ID(snapshot.InteractionMode)); err != nil {
		return contextmgr.ManagerSnapshot{}, fmt.Errorf("resume session %s without --role to change its saved mode: %w", snapshot.ID, err)
	}
	saved := snapshot.ContextSnapshot()
	if (saved.ContextRole.ID == "" || saved.ContextRole.Revision == "") && hasRoleHistory(&saved) {
		return contextmgr.ManagerSnapshot{}, &protocol.SessionError{Code: protocol.SessionCorrupt, Cause: fmt.Errorf("session %s has conversation history without a complete context role identity", snapshot.ID)}
	}
	return saved, nil
}

func hasRoleHistory(snap *contextmgr.ManagerSnapshot) bool {
	return snap.TranscriptBase > 0 || len(snap.Transcript) > 0 || len(snap.Messages) > 0 || snap.Archive != "" || snap.CompactionBlob != ""
}

func projectRoleHistory(ctx context.Context, role types.RoleIdentity, window int, transcript session.Transcript) (*contextmgr.RoleHistory, error) {
	projected := contextmgr.NewRoleHistory(window)
	err := transcript.Walk(ctx, func(msg types.Message) error {
		return projected.AddForRole(msg, role)
	})
	if err != nil {
		return nil, err
	}
	return projected, nil
}

// A selected command refers to message positions in the previous view.
// Session usage survives a role change, but workflow markers and audit
// state must come from the same history as the new working context.
func (b *Bot) restoreActorState(loaded []string, audit ledger.Snapshot) {
	if b.cmd != nil {
		b.cmd.ResetSkill()
	}
	if b.ext != nil {
		b.ext.SetSessionSkills(loaded)
	}
	if ag := b.getAgent(); ag != nil {
		ag.Governance().Restore(audit)
	} else {
		b.policy.Restore(audit)
	}
}

// TaskRoleScope reports the current host-selected actor for task menus and notifications.
func (b *Bot) TaskRoleScope() protocol.TaskRoleScope {
	b.mu.Lock()
	defer b.mu.Unlock()
	actor, mixed := b.sessions.ctxMgr.RoleState()
	if b.ext == nil || b.ag == nil {
		return protocol.TaskRoleScope{Role: actor.RoleIdentity, Mixed: mixed}
	}
	scope := b.historyScope(b.permissions.current(), true)
	if actor.RunID != "" && actor.RoleIdentity != scope.Role {
		return protocol.TaskRoleScope{Role: actor.RoleIdentity, Mixed: mixed}
	}
	scope.Mixed = mixed || actor.ID != "" && actor.RoleIdentity != scope.Role
	return scope
}
