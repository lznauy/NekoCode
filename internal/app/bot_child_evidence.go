package app

import (
	"context"
	"encoding/json"
	"fmt"

	"nekocode/protocol"
	"nekocode/session"
	toolcore "nekocode/tools/core"
	"nekocode/tools/refbridge"
)

// Hold sessions.mu for the entire read. One handoff can include several
// receipts, all bound to the same parent, role and committed attempt.
func (b *Bot) childEvidenceLocked(ctx context.Context, parent, task, attempt string) (refbridge.Reader, error) {
	if err := b.checkReferenceScopeLocked(ctx, parent); err != nil {
		return nil, err
	}
	if task == "" || attempt == "" || toolcore.OutputStoreFromContext(ctx) == nil {
		return nil, fmt.Errorf("invalid attempt evidence query")
	}
	source, first, last, err := session.SubagentEvidenceSource(protocol.WithTaskRole(ctx, b.TaskRoleScope()), parent, task, attempt)
	if cancelErr := ctx.Err(); cancelErr != nil {
		return nil, cancelErr
	}
	if err != nil {
		return nil, fmt.Errorf("child evidence unavailable")
	}
	scope := parent + "/subagents/" + task
	owner := protocol.ExecutionIdentity{TaskID: task, AttemptID: attempt}
	return func(ctx context.Context, q refbridge.Query) (refbridge.Page, error) {
		return source.ReadAttemptEvidence(ctx, scope, q, first, last, owner)
	}, nil
}

// This is a bounded projection for the parent, never a second evidence store.
func (b *Bot) handoffEvidence(ctx context.Context, parent, task, attempt string, ids []string) string {
	type association struct {
		ID              string `json:"id"`
		Status          string `json:"status"`
		ReceiptID       string `json:"receipt_id,omitempty"`
		ExecutionStatus string `json:"execution_status,omitempty"`
	}
	var read refbridge.Reader
	bindErr := checkReferenceCaller(ctx)
	if bindErr == nil && len(ids) != 0 {
		b.sessions.mu.RLock()
		defer b.sessions.mu.RUnlock()
		read, bindErr = b.childEvidenceLocked(ctx, parent, task, attempt)
	}
	results := make([]association, 0, len(ids))
	for _, id := range ids {
		item := association{ID: id, Status: "unknown"}
		var page refbridge.Page
		err := bindErr
		if err == nil {
			page, err = read(ctx, refbridge.Query{Kind: refbridge.EvidenceKind, TaskID: task, AttemptID: attempt, ID: id, Limit: 1})
		}
		switch {
		case err != nil:
			item.Status = "error"
		case page.Status == "wrong_scope":
			item.Status = "wrong_scope"
		case page.Status == "recorded" && len(page.Evidence) == 1:
			item.Status = "resolved"
			item.ReceiptID = page.Evidence[0].ReceiptID
			item.ExecutionStatus = page.Evidence[0].Status
		}
		results = append(results, item)
	}
	data, _ := json.Marshal(struct {
		TaskID       string        `json:"task_id"`
		AttemptID    string        `json:"attempt_id"`
		Associations []association `json:"associations"`
	}{task, attempt, results})
	return "\n\n[Execution evidence associations — association only, not task verification]\n" + string(data)
}
