package app

import (
	"context"
	"fmt"

	"nekocode/agent/contextmgr"
	"nekocode/protocol"
	"nekocode/provider/types"
	toolcore "nekocode/tools/core"
	"nekocode/tools/refbridge"
)

func (b *Bot) readContextReferences(ctx context.Context, q refbridge.Query) (refbridge.Page, error) {
	if toolcore.OutputStoreFromContext(ctx) == nil {
		return refbridge.Page{}, fmt.Errorf("reference actor unavailable")
	}
	return b.contextReferences(ctx, b.sessions.store.CurrentID(), q)
}

// contextReferences binds history, cursor and scope under the existing history
// lock. No new reference index or file permission is created.
func (b *Bot) contextReferences(ctx context.Context, sessionID string, q refbridge.Query) (refbridge.Page, error) {
	if err := checkReferenceCaller(ctx); err != nil {
		return refbridge.Page{}, err
	}
	b.sessions.mu.RLock()
	defer b.sessions.mu.RUnlock()
	if q.TaskID != "" || q.AttemptID != "" {
		if q.Kind != refbridge.EvidenceKind {
			return refbridge.Page{}, fmt.Errorf("invalid attempt evidence query")
		}
		read, err := b.childEvidenceLocked(ctx, sessionID, q.TaskID, q.AttemptID)
		if err != nil {
			return refbridge.Page{}, err
		}
		return read(ctx, q)
	}
	if err := b.checkReferenceScopeLocked(ctx, sessionID); err != nil {
		return refbridge.Page{}, err
	}
	actor, mixed := b.sessions.ctxMgr.RoleState()
	base, tail, lazy := b.sessions.ctxMgr.TranscriptTail()
	if !lazy {
		base = 0
	}
	source := refbridge.Source{Page: b.sessions.store.ReferencePage, Record: b.sessions.store.ReferenceRecord, Skill: b.referenceSkill, Conversation: contextmgr.ConversationExcerpt}
	if mixed {
		source.Visible = func(msg types.Message) bool { return msg.Actor.RoleIdentity == actor.RoleIdentity }
		scope := protocol.TaskRoleFromContext(ctx)
		if q.Kind == refbridge.EvidenceKind && scope.Role.ID != "" && scope.Role == actor.RoleIdentity {
			source.EvidenceSummary = func(msg types.Message) bool { return scope.AllowsApprovalUpgrade(msg.Actor.RoleIdentity) }
		}
	}
	return source.Read(ctx, sessionID, q, base, tail)
}

// Reject cancelled and child callers before waiting on a session switch.
func checkReferenceCaller(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if protocol.ExecutionFromContext(ctx).TaskID != "" {
		return fmt.Errorf("context_refs is limited to the main session actor")
	}
	return nil
}

func (b *Bot) checkReferenceScopeLocked(ctx context.Context, sessionID string) error {
	if sessionID == "" || b.sessions.store.CurrentID() != sessionID {
		return fmt.Errorf("reference scope unavailable")
	}
	// Output ownership also rejects legacy/standalone children with no TaskID.
	if store := toolcore.OutputStoreFromContext(ctx); store != nil && store != b.sessions.output.store {
		return fmt.Errorf("reference actor unavailable")
	}
	return nil
}

func (b *Bot) referenceSkill(name string) (string, bool) {
	if b.role.declared != nil {
		if bound := b.role.binding.Load(); bound != nil {
			return bound.SkillContent(name)
		}
		return "", false
	}
	if b.ext == nil {
		return "", false
	}
	skill, ok := b.ext.Skill(name)
	return skill.Context, ok
}
