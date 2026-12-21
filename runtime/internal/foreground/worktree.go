package foreground

import (
	"context"
	"encoding/hex"
	"errors"
	"os"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

// Bind selection and operation under the same admission lock as session changes.
func (r *Runtime) Worktree(ctx context.Context, q protocol.WorktreeRequest) (out protocol.WorktreeResult, err error) {
	op := "worktrees." + q.Action
	invalid := func(msg string) error { return api.NewError(api.ErrorInvalidInput, op, msg) }
	switch q.Action {
	case "list", "prune", "diff", "verify", "remove":
	case "apply":
		if _, e := hex.DecodeString(q.PatchID); len(q.PatchID) != 64 || e != nil {
			return out, invalid("review the diff and supply its SHA-256 patch_id")
		}
	default:
		return out, invalid("unknown worktree action")
	}
	if (q.Execute || q.DiscardTarget != "") && q.Action != "prune" || q.Execute && q.DiscardTarget != "" {
		return out, invalid("execute and discard_target are separate prune actions")
	}
	if q.Action == "list" || q.Action == "prune" {
		if q.TaskID != "" {
			return out, invalid("collection operations do not take a task_id")
		}
		if q.SessionID == "" {
			q.SessionID = r.CurrentSessionID()
		}
	} else if q.SessionID == "" || q.TaskID == "" {
		return out, invalid("session_id and task_id are required")
	}
	if q.All && q.Action != "list" || q.Discard && q.Action != "remove" || q.Cursor != "" && q.Action != "diff" || q.PatchID != "" && q.Action != "apply" {
		return out, invalid("unexpected worktree parameters")
	}
	run := r.services.Commands.Worktree
	err = r.mutate(ctx, &q.SessionID, op, allowBackgroundWork, run != nil && r.services.Sessions.CurrentSessionID != nil, func(ctx context.Context) (core.Event, error) {
		result, e := run(ctx, q)
		if e != nil {
			var typed *api.ProtocolError
			if errors.As(e, &typed) || ctx.Err() != nil {
				return core.Event{}, e
			}
			code := api.ErrorConflict
			if errors.Is(e, os.ErrNotExist) {
				code = api.ErrorNotFound
			}
			if errors.Is(e, os.ErrInvalid) {
				code = api.ErrorInvalidInput
			}
			return core.Event{}, api.NewError(code, op, e.Error())
		}
		out = result
		return core.Event{}, nil
	})
	return out, err
}
