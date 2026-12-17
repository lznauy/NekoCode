package app

import (
	"context"
	"slices"

	"nekocode/agent/contextmgr"
	"nekocode/protocol"
	"nekocode/tools/taskbridge"
)

// Reuse the same metadata projection as task_list, including its attempt merge.
// No transcript bodies or additional persisted index are needed for task refs.
func (b *Bot) taskReferences(ctx context.Context, sessionID string) contextmgr.TaskReferences {
	if b.role.declared != nil && !slices.Contains(b.role.tools(), "task_list") {
		return contextmgr.TaskReferences{}
	}
	list := b.toolbox.TaskLister()
	if list == nil || sessionID == "" {
		return contextmgr.TaskReferences{}
	}
	refs := contextmgr.TaskReferences{SessionID: sessionID}
	// A review turn already has its own inventory. Unrelated active tasks
	// must not evict that group's references from the bounded request.
	if c := protocol.CoordinationFromContext(ctx); c.Notification {
		if c.GroupID == "" {
			return contextmgr.TaskReferences{}
		}
		refs.GroupID = c.GroupID
	}
	if b.sessions.ctxMgr != nil {
		ctx = protocol.WithTaskRole(ctx, b.TaskRoleScope())
	}
	page, err := list(ctx, taskbridge.TaskListFilter{GroupID: refs.GroupID, SessionID: sessionID, PrioritizeActive: true, Limit: contextmgr.MaxTaskReferences})
	if err != nil || page.SessionID != sessionID || b.sessions.store.CurrentID() != sessionID {
		refs.Unavailable = true
		return refs
	}
	refs.Total = max(page.Total, len(page.Items))
	for _, item := range page.Items[:min(len(page.Items), contextmgr.MaxTaskReferences)] {
		if refs.GroupID != "" && item.GroupID != refs.GroupID {
			return contextmgr.TaskReferences{SessionID: sessionID, GroupID: refs.GroupID, Unavailable: true}
		}
		ref := contextmgr.TaskReference{ID: item.ID, Recorded: item.Recorded, Profile: item.Profile, Title: item.Title, Status: item.Status}
		if attempt := item.LatestAttempt; attempt != nil && !protocol.TaskAwaitingAttempt(item.Status, item.BeforeAttempt) {
			ref.AttemptID, ref.AttemptSeq = attempt.ID, attempt.Seq
		}
		refs.Items = append(refs.Items, ref)
	}
	return refs
}
