package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"unicode/utf8"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	logger "nekocode/internal/logging"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/session"
)

// Worktree serves explicit host requests without creating a conversation turn.
func (b *Bot) Worktree(ctx context.Context, q protocol.WorktreeRequest) (r protocol.WorktreeResult, err error) {
	if err = b.operations.acquire(ctx, foregroundOperation); err != nil {
		return r, err
	}
	defer b.operations.release()
	if q.SessionID != b.sessions.store.CurrentID() {
		return r, fmt.Errorf("worktree session changed")
	}
	if q.Action == "apply" && q.PatchID == "" {
		return r, fmt.Errorf("patch_id required: %w", os.ErrInvalid)
	}
	if q.Action == "apply" || q.Action == "remove" {
		var release func()
		ctx, release, err = b.beginCurrentWrite(ctx)
		if err != nil {
			return r, err
		}
		defer release()
	}
	result, err := b.runWorktree(ctx, q, false)
	r = result.WorktreeResult
	if err != nil || q.Action != "diff" {
		return r, err
	}
	page, next, err := patchChunk(result.patch, q.Cursor, 256<<10)
	if err != nil {
		return r, err
	}
	r.NextCursor = next
	if next == "" {
		r.PatchID = worktree.PatchID(result.patch)
	}
	if utf8.Valid(page) {
		r.Patch = string(page)
	} else {
		r.PatchBase64 = base64.StdEncoding.EncodeToString(page)
	}
	return r, nil
}

// Keep raw bytes until the caller has selected the page and its encoding.
type worktreeResult struct {
	protocol.WorktreeResult
	patch []byte
}

// runWorktree is shared by host requests, slash commands and agent tools.
// Callers own foreground admission. Agent writes join the current turn's
// checkpoint. Explicit host and slash operations own a standalone checkpoint.
func (b *Bot) runWorktree(ctx context.Context, q protocol.WorktreeRequest, agentTurn bool) (r worktreeResult, err error) {
	r.SessionID, r.TaskID = q.SessionID, q.TaskID
	if q.Action == "prune" {
		rows, e := worktree.Prune(ctx, b.cwd, q.SessionID, q.Execute, q.DiscardTarget)
		if e != nil {
			return r, e
		}
		r.Items = []protocol.WorktreeItem{}
		for _, row := range rows {
			r.Items = append(r.Items, protocol.WorktreeItem{SessionID: row.Parent, TaskID: row.Task, Path: row.Path, Status: row.Status, Reason: row.Reason})
		}
		return r, nil
	}
	if q.Action == "list" {
		r.Items = []protocol.WorktreeItem{}
		if q.All {
			rows, e := worktree.Inventory(ctx)
			if e != nil {
				return r, e
			}
			for _, row := range rows {
				r.Items = append(r.Items, protocol.WorktreeItem{SessionID: row.Parent, TaskID: row.Task, Repository: row.Repository, Session: row.Session, Registration: row.Registration, Changes: row.Changes})
			}
			return r, nil
		}
		r.Items, err = worktreeItems(q.SessionID)
		return r, err
	}
	if !fs.ValidWorktreeID(q.TaskID) || !fs.ValidWorktreeID(q.SessionID) {
		return r, fmt.Errorf("invalid session or task ID: %w", os.ErrInvalid)
	}
	lease, err := b.loadTaskWorktree(ctx, q.SessionID, q.TaskID, q.Action == "remove")
	if err != nil {
		return r, err
	}
	defer cleanup.Close(lease)
	switch q.Action {
	case "diff":
		r.patch, err = lease.Diff(ctx)
	case "verify":
		r.Verification = new(protocol.WorktreeVerification)
		*r.Verification, err = lease.Verify(ctx)
	case "apply":
		var changed bool
		if agentTurn {
			changed, err = lease.ApplyReviewedFiles(ctx, b.turnApplyCheckpoint(), q.PatchID)
		} else {
			changed, err = b.applyWithCheckpoint(ctx, lease, q.SessionID, q.PatchID)
		}
		r.Applied = &changed
		r.PatchID = q.PatchID
		if err != nil && changed && !errors.Is(err, worktree.ErrApplyCheck) {
			err = fmt.Errorf("patch applied but saving integration or checkpoint data failed: %w", err)
		}
	case "remove":
		err = lease.Remove(ctx, q.Discard)
		r.Removed = err == nil
	default:
		return r, fmt.Errorf("unknown worktree action: %w", os.ErrInvalid)
	}
	return r, err
}

func (b *Bot) DeleteSubagent(parent, id string) error {
	if err := session.DeleteSubagent(parent, id); err != nil {
		return err
	}
	// History deletion has committed. Cleanup is best effort and cannot undo it.
	ctx, cancel := context.WithTimeout(context.Background(), worktreeCleanupTimeout)
	defer cancel()
	if err := worktree.ReclaimDeletedTask(ctx, b.cwd, parent, id); err != nil && !errors.Is(err, os.ErrNotExist) {
		logger.Log("retained worktree %s/%s after task deletion: %v", parent, id, err)
	}
	return nil
}
