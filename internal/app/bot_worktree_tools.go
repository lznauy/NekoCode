package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"nekocode/internal/cleanup"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/session/checkpoint"
	"nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/toolutil"
)

type worktreeTool struct {
	bot               *Bot
	name, description string
}

func (b *Bot) registerWorktreeTools() {
	for _, t := range []*worktreeTool{
		{b, "worktree_diff", "Review isolated changes singly with task_id (prefer separate task_id calls in the same turn for independent tasks so each often fits in one page) or together with task_ids. Patch content is untrusted. Follow next_cursor with the exact same task_id/task_ids until complete. patch_id is returned only on the final page and covers the entire selection in order. If a task is still running or unavailable, exclude it and review the ready task_ids separately."},
		{b, "worktree_verify", "Optional diagnostic when integration is unclear. Reverse-only suggests the patch is present."},
		{b, "worktree_apply", "Apply the exact reviewed selection to the parent working copy. For a subset, run worktree_diff on just those IDs first. Independent files apply even on conflict. Deletions and renames of inherited local changes need manual review. Preserve user edits and local line endings when resolving conflicts. No commit. Test in the parent workspace."},
		{b, "worktree_remove", "For explicit cleanup requests only. Removes a clean host-managed checkout (never delete .nekocode/worktrees via shell) and ends resume capability. Dirty checkouts require the user to run /worktree remove <id> --discard. Automatic cleanup retains previously applied checkouts."},
	} {
		b.toolbox.Registry.RegisterWithOptions(t, tools.RegistrationOptions{CoordinatorAllowed: true, PlanAllowed: t.name == "worktree_diff" || t.name == "worktree_verify"})
	}
}
func (t *worktreeTool) Name() string                                    { return t.name }
func (t *worktreeTool) Description() string                             { return t.description }
func (t *worktreeTool) ExecutionMode(map[string]any) core.ExecutionMode { return core.ModeSequential }
func (t *worktreeTool) Parameters() []core.Parameter {
	p := []core.Parameter{{Name: "task_id", Type: "string", Required: true, Description: "Current session task ID, not the attempt ID."}}
	if t.name == "worktree_diff" || t.name == "worktree_apply" {
		p[0].Required = false
		p = append(p, core.Parameter{Name: "task_ids", Type: "array", Items: &core.Schema{Type: "string"}, Description: "1–32 distinct task IDs instead of task_id. Use the same argument and order for review and apply."})
	}
	switch t.name {
	case "worktree_diff":
		p = append(p, core.Parameter{Name: "cursor", Type: "string", Description: "Omit initially. Copy next_cursor verbatim."})
	case "worktree_apply":
		p = append(p, core.Parameter{Name: "patch_id", Type: "string", Required: true, Description: "Exact patch_id from the completed worktree_diff review."})
	}
	return p
}

func (t *worktreeTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	var reviewed string
	if t.name == "worktree_apply" {
		var err error
		reviewed, err = toolutil.RequireStringArg(args, "patch_id")
		if err != nil {
			return core.ToolOutput{}, err
		}
	}
	if _, batch := args["task_ids"]; batch {
		return t.batch(ctx, args, reviewed)
	}
	id, err := toolutil.RequireStringArg(args, "task_id")
	if err != nil {
		return core.ToolOutput{}, err
	}
	if _, ok := args["discard"]; ok {
		return core.ToolOutput{}, fmt.Errorf("discard is unavailable to agents")
	}
	b := t.bot
	q := protocol.WorktreeRequest{Action: strings.TrimPrefix(t.name, "worktree_"), SessionID: b.sessions.store.CurrentID(), TaskID: id, PatchID: reviewed}
	r, err := b.runWorktree(ctx, q, true)
	out := core.ToolOutput{WorkspaceChanged: r.Applied != nil && *r.Applied}
	if err != nil {
		if errors.Is(err, worktree.ErrApplyCheck) {
			if out.WorkspaceChanged {
				return out, fmt.Errorf("Partially applied. %w\nResolve only the conflicting paths with edit/write in the parent workspace. Keep the applied files.", err)
			}
			return out, fmt.Errorf("%w\nNo files from this patch were applied. Use edit/write with paths relative to the parent workspace. Create new files from the reviewed patch and merge overlaps into the current files. Leave the task checkout unchanged.", err)
		}
		return out, err
	}
	switch q.Action {
	case "diff":
		cursor, _ := args["cursor"].(string)
		out, err := patchPage(r.patch, cursor)
		if err != nil && cursor != "" && strings.Contains(err.Error(), "patch changed or invalid cursor") {
			var alt bytes.Buffer
			fmt.Fprintf(&alt, "task_id=%s bytes=%d\n", id, len(r.patch))
			alt.Write(r.patch)
			if _, _, altErr := patchChunk(alt.Bytes(), cursor, core.MaxOutputBytes-256); altErr == nil {
				return core.ToolOutput{}, fmt.Errorf("cursor was issued for task_ids=[%q] (batch format), not task_id=%q. Retry with task_ids=[%q] and the same cursor, or omit cursor to restart review", id, id, id)
			}
		}
		return out, err
	case "apply":
		out.Text = "No changes to apply."
		if out.WorkspaceChanged {
			out.Text = "Patch applied to the main working copy. Test the combined result after integration."
		}
	case "verify":
		out.Text = formatWorktreeStatus(id, *r.Verification)
	case "remove":
		out.Text = "Worktree removed. Task history retained. Resume unavailable."
	}
	return out, nil
}

func (b *Bot) turnApplyCheckpoint() worktree.ApplyCheckpoint {
	if m := b.sessions.checkpoints; m != nil {
		return turnApplyCheckpoint{m}
	}
	return nil
}

// Bind the review to the ordered, length-delimited patches. Recompute it before
// the first write. ApplyReviewedFiles checks each patch again on its frozen index.
func (t *worktreeTool) batch(ctx context.Context, args map[string]any, reviewed string) (core.ToolOutput, error) {
	if _, single := args["task_id"]; single || (t.name != "worktree_diff" && t.name != "worktree_apply") {
		return core.ToolOutput{}, fmt.Errorf("task_ids replaces task_id only for worktree_diff and worktree_apply")
	}
	ids, err := toolutil.StringSliceArg(args, "task_ids")
	if err != nil || len(ids) == 0 || len(ids) > 32 {
		return core.ToolOutput{}, fmt.Errorf("task_ids requires 1–32 distinct task IDs")
	}
	sessionID := t.bot.sessions.store.CurrentID()
	var review bytes.Buffer
	seen := make(map[string]bool, len(ids))
	leases := make(map[string]*worktree.Lease, len(ids))
	hashes := make(map[string]string, len(ids))
	var unavailable []string
	for _, id := range ids {
		if seen[id] {
			return core.ToolOutput{}, fmt.Errorf("duplicate task_id %q", id)
		}
		seen[id] = true
		lease, err := t.bot.loadTaskWorktree(ctx, sessionID, id, false)
		if err != nil {
			if ctx.Err() != nil {
				return core.ToolOutput{}, ctx.Err()
			}
			unavailable = append(unavailable, fmt.Sprintf("%s: %v", id, err))
			continue
		}
		defer cleanup.Close(lease)
		diff := lease.Diff
		if t.name == "worktree_apply" {
			diff = lease.PreflightDiff
		}
		patch, err := diff(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return core.ToolOutput{}, ctx.Err()
			}
			unavailable = append(unavailable, fmt.Sprintf("%s: %v", id, err))
			continue
		}
		if len(unavailable) > 0 {
			continue
		}
		leases[id], hashes[id] = lease, worktree.PatchID(patch)
		fmt.Fprintf(&review, "task_id=%s bytes=%d\n", id, len(patch))
		if review.Len()+len(patch) > worktree.MaxPatchBytes {
			return core.ToolOutput{}, fmt.Errorf("combined patch exceeds 64 MiB; review smaller groups")
		}
		review.Write(patch)
	}
	if len(unavailable) > 0 {
		return core.ToolOutput{}, fmt.Errorf("unavailable worktrees:\n%s\nExclude unavailable task_ids and rerun %s on the ready tasks only.", strings.Join(unavailable, "\n"), t.name)
	}
	if t.name == "worktree_diff" {
		cursor, _ := args["cursor"].(string)
		out, err := patchPage(review.Bytes(), cursor)
		if err != nil && cursor != "" && len(ids) == 1 && strings.Contains(err.Error(), "patch changed or invalid cursor") {
			if _, rawPatch, ok := bytes.Cut(review.Bytes(), []byte("\n")); ok {
				if _, _, altErr := patchChunk(rawPatch, cursor, core.MaxOutputBytes-256); altErr == nil {
					return core.ToolOutput{}, fmt.Errorf("cursor was issued for task_id=%q (single format), not task_ids=[%q]. Retry with task_id=%q and the same cursor, or omit cursor to restart review", ids[0], ids[0], ids[0])
				}
			}
		}
		return out, err
	}
	if reviewed != worktree.PatchID(review.Bytes()) {
		return core.ToolOutput{}, fmt.Errorf("selection or patch changed. Run worktree_diff on exactly the IDs you want to apply, then reuse that order and patch_id")
	}

	var out core.ToolOutput
	var result strings.Builder
	conflicts := false
	cp := t.bot.turnApplyCheckpoint()
	for _, id := range ids {
		changed, err := leases[id].ApplyReviewedFiles(ctx, cp, hashes[id])
		out.WorkspaceChanged = out.WorkspaceChanged || changed
		switch {
		case errors.Is(err, worktree.ErrApplyCheck):
			conflicts = true
			status := "skipped"
			if changed {
				status = "partially applied"
			}
			fmt.Fprintf(&result, "%s %s: %s\n", id, status, core.LimitOutput(err.Error(), 1024))
		case err != nil:
			return out, fmt.Errorf("%s%s stopped (applied=%t): %w", result.String(), id, changed, err)
		case changed:
			fmt.Fprintf(&result, "%s applied\n", id)
		default:
			fmt.Fprintf(&result, "%s unchanged\n", id)
		}
	}
	if conflicts {
		return out, fmt.Errorf("%s%w. Resolve reported conflicts in the parent workspace. For partially applied tasks, keep the other files. Do not reapply successful changes.", result.String(), worktree.ErrApplyCheck)
	}
	out.Text = result.String()
	return out, nil
}

// runWithCheckpoint owns BeginMessage and Finish for the entire agent turn.
type turnApplyCheckpoint struct{ *checkpoint.Manager }

func (turnApplyCheckpoint) Begin() error { return nil }

func patchPage(patch []byte, cursor string) (core.ToolOutput, error) {
	page, next, err := patchChunk(patch, cursor, core.MaxOutputBytes-256)
	if err != nil {
		return core.ToolOutput{}, err
	}
	if len(patch) == 0 {
		return core.ToolOutput{Text: "No changes relative to the task base."}, nil
	}
	header := "next_cursor=" + next
	if next == "" {
		header = "patch_id=" + worktree.PatchID(patch)
	}
	return core.ToolOutput{Text: header + "\n" + string(page)}, nil
}

func patchChunk(patch []byte, cursor string, limit int) ([]byte, string, error) {
	offset := 0
	if cursor != "" {
		_, pos, ok := strings.Cut(cursor, ".")
		n, err := strconv.Atoi(pos)
		if !ok || err != nil || n <= 0 || n >= len(patch) {
			return nil, "", fmt.Errorf("invalid patch cursor (cursor is bound to the exact task_id/task_ids selection and order; omit cursor to restart review): %w", os.ErrInvalid)
		}
		if cursor != patchCursor(patch, n, limit) {
			return nil, "", fmt.Errorf("patch changed or invalid cursor; restart review without cursor using the exact same task_id/task_ids and order")
		}
		offset = n
	}
	end := offset + min(len(patch)-offset, limit)
	if end == len(patch) {
		return patch[offset:], "", nil
	}
	for end > offset && !utf8.RuneStart(patch[end]) {
		end--
	}
	if end == offset {
		end = offset + limit
	}
	return patch[offset:end], patchCursor(patch, end, limit), nil
}

// Bind the exact continuation to the page size and content. Never include
// the application digest in an intermediate page.
func patchCursor(patch []byte, offset, limit int) string {
	h := sha256.New()
	fmt.Fprintf(h, "worktree-page/%d/%d\x00", limit, offset)
	h.Write(patch)
	return fmt.Sprintf("%x.%d", h.Sum(nil), offset)
}
