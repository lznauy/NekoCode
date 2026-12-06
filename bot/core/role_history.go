package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"slices"

	"nekocode/bot/contextmgr"
	"nekocode/bot/extension/skill"
	"nekocode/bot/extension/tool/runtime/permission"
	"nekocode/bot/policy/ledger"
	"nekocode/bot/provider/types"
	"nekocode/protocol"
)

// historyRole hashes stable role inputs. Run IDs and model cache counters do
// not participate. Credentials used by a binding are never written to history.
func (b *Bot) historyRole() types.RoleIdentity {
	return b.historyRoleWithPermission(permission.Mode(b.permissionMode.Load()))
}

func (b *Bot) historyRoleWithPermission(access permission.Mode) types.RoleIdentity {
	return b.historyScope(access, false).Role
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
	if b.role != nil {
		profile := *b.role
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
	var selected []*skill.Skill
	if binding := b.roleBinding.Load(); binding != nil {
		_ = enc.Encode(binding.Always)
		selected = binding.OnDemand
		_ = enc.Encode(binding.MCP.BindingDigest())
	} else if b.ext != nil {
		snap := b.ext.Snapshot()
		selected = snap.Skills
		_ = enc.Encode(b.ext.CaptureDelegatedMCP().BindingDigest())
	}
	names := map[string]string{}
	for _, sk := range selected {
		names[sk.Name] = skill.FormatForContext(sk)
	}
	_ = enc.Encode(names)
	if b.toolbox != nil {
		for _, tool := range b.toolbox.Registry.Descriptors() {
			if b.role == nil || slices.Contains(b.boundRoleTools(), tool.Name) {
				_ = enc.Encode(tool)
			}
		}
	}
	scope := protocol.TaskRoleScope{Role: types.RoleIdentity{ID: b.role.HistoryID(), Revision: fmt.Sprintf("%x", current.Sum(nil))}}
	for mode, h := range lower {
		if h != nil {
			scope.ReportRevisions[mode] = fmt.Sprintf("%x", h.Sum(nil))
		}
	}
	return scope
}

// prepareRoleHistory rebuilds just the working history when the actor or its
// bindings change. It rebuilds compacted history from the original journal.
func (b *Bot) prepareRoleHistory(ctx context.Context, runID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.ag == nil || b.ext == nil {
		return nil
	}
	role := b.historyRole()
	actor := types.MessageActor{RoleIdentity: role, RunID: runID}
	old, _ := b.ctxMgr.RoleState()
	if old.RoleIdentity == role && (runID != "" || !b.ctxMgr.NeedsHistoryRepair(role)) {
		b.ctxMgr.SetRole(actor, nil)
		return nil
	}
	snap := b.ctxMgr.Snapshot()
	projected, err := projectRoleHistory(ctx, role, snap, b.sess.WalkHistoryContext)
	if err == nil {
		b.applyRoleHistory(actor, projected)
	}
	return err
}

func projectRoleHistory(ctx context.Context, role types.RoleIdentity, snap contextmgr.ManagerSnapshot, walk func(context.Context, int, func(types.Message) error) error) (*contextmgr.RoleHistory, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if snap.TranscriptBase == 0 && len(snap.Transcript) == 0 && snap.Archive == "" && len(snap.Messages) == 0 {
		return nil, nil
	}
	projected := contextmgr.NewRoleHistory(snap.Budget)
	add := func(msg types.Message) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return projected.AddForRole(msg, role)
	}
	if err := walk(ctx, snap.TranscriptBase, add); err != nil {
		return nil, err
	}
	for _, msg := range snap.Transcript {
		if err := add(msg); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return projected, nil
}

func (b *Bot) applyRoleHistory(actor types.MessageActor, projected *contextmgr.RoleHistory) {
	b.ctxMgr.SetRole(actor, projected)
	if projected == nil {
		return
	}
	if b.cmd != nil {
		// The selected skill's message range belonged to the previous view.
		b.cmd.ResetSkill()
	}
	b.ext.ClearLoadedSkills()
	b.restoreLedger(ledger.Snapshot{})
}

// TaskRoleScope reports the current host-selected actor for task menus and notifications.
func (b *Bot) TaskRoleScope() protocol.TaskRoleScope {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.taskRoleScopeLocked()
}

func (b *Bot) taskRoleScopeLocked() protocol.TaskRoleScope {
	actor, mixed := b.ctxMgr.RoleState()
	if b.ext == nil || b.ag == nil {
		return protocol.TaskRoleScope{Role: actor.RoleIdentity, Mixed: mixed}
	}
	scope := b.historyScope(permission.Mode(b.permissionMode.Load()), true)
	if actor.RunID != "" && actor.RoleIdentity != scope.Role {
		return protocol.TaskRoleScope{Role: actor.RoleIdentity, Mixed: mixed}
	}
	scope.Mixed = mixed || actor.ID != "" && actor.RoleIdentity != scope.Role
	return scope
}
