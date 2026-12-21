package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"nekocode/internal/command"
	"nekocode/internal/slash"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/session/checkpoint"
)

func taskIsolation(requested, role string) (string, error) {
	mode := cmp.Or(requested, role, "shared")
	if mode != "shared" && mode != "worktree" {
		return "", fmt.Errorf("invalid isolation mode")
	}
	if role == "worktree" && mode != "worktree" {
		return "", fmt.Errorf("profile requires worktree isolation")
	}
	return mode, nil
}

type taskCheckout struct {
	note             string
	resume, snapshot bool
	preflight        func(context.Context, string) string
}

func (p taskCheckout) open(ctx context.Context, cwd, parentID, id string) (worktree.Info, *worktree.Lease, error) {
	var info worktree.Info
	if p.preflight != nil {
		if reason := p.preflight(ctx, cwd); reason != "" {
			return info, nil, fmt.Errorf("automatic worktree preflight changed: %s; no worker model was started. Resubmit with isolation=shared to inspect the current working copy", reason)
		}
	}
	acquire := worktree.Acquire
	if p.resume {
		acquire = worktree.AcquireExisting
	}
	lease, err := acquire(parentID, id)
	if err != nil {
		return info, nil, err
	}
	if p.snapshot {
		info, err = lease.OpenSnapshot(ctx, cwd, id)
	} else {
		info, err = lease.Open(ctx, cwd, id, p.resume)
	}
	if err != nil {
		return info, nil, errors.Join(err, lease.Close())
	}
	return info, lease, nil
}

func (b *Bot) loadTaskWorktree(ctx context.Context, sessionID, id string, forRemoval bool) (*worktree.Lease, error) {
	lease, err := worktree.AcquireExisting(sessionID, id)
	if err != nil {
		return nil, err
	}
	load := lease.LoadForReview
	if forRemoval {
		load = lease.LoadForRemoval
	}
	if _, err := load(ctx, b.cwd, id); err != nil {
		return nil, errors.Join(err, lease.Close())
	}
	lease.CheckWrites = b.getAgent().Executor().CheckPatchWrites
	return lease, nil
}

func worktreeTaskAction(action string) bool {
	switch action {
	case "diff", "verify", "apply", "remove":
		return true
	}
	return false
}

func (b *Bot) registerWorktreeCommands(p *command.Parser) {
	p.RegisterAction("worktree", "Manage isolated task results: list, diff, verify, apply, remove, prune", func(ctx context.Context, argText string) (protocol.CommandResult, error) {
		const usage = "Usage: /worktree list [--all] | diff <task-id> | verify <task-id> | apply <task-id> | remove <task-id> [--discard] | prune [--apply | --discard <session>/<task>]"
		action, target := slash.CutWord(argText)
		q := protocol.WorktreeRequest{Action: action, SessionID: b.sessions.store.CurrentID()}
		switch action {
		case "prune":
			option, key := slash.CutWord(target)
			if target != "" && target != "--apply" && (option != "--discard" || key == "") {
				return command.Handled(usage)
			}
			q.Execute, q.DiscardTarget = target == "--apply", key
		case "", "list":
			if target != "" && target != "--all" {
				return command.Handled(usage)
			}
			q.Action, q.All = "list", target == "--all"
		default:
			id, option := slash.CutWord(target)
			q.TaskID, q.Discard = id, action == "remove" && option == "--discard"
			if !worktreeTaskAction(action) || id == "" || option != "" && !q.Discard {
				return command.Handled(usage)
			}
		}
		r, err := b.runWorktree(ctx, q, false)
		if err != nil {
			if action == "apply" && (r.Applied == nil || !*r.Applied) {
				return command.Handled("Worktree apply failed; result retained: " + err.Error())
			}
			return command.Handled(err.Error())
		}
		return command.Handled(formatWorktreeCommand(q, r, b.sessions.checkpoints != nil))
	})
}

func formatWorktreeCommand(q protocol.WorktreeRequest, r worktreeResult, checkpoint bool) string {
	var out strings.Builder
	switch q.Action {
	case "prune":
		if len(r.Items) == 0 {
			return "No orphan worktrees in this repository."
		}
		for _, row := range r.Items {
			fmt.Fprintf(&out, "%s  %s/%s  %s  %s\n", row.Status, row.SessionID, row.TaskID, row.Path, row.Reason)
		}
		if !q.Execute && q.DiscardTarget == "" {
			out.WriteString("Preview only. Use /worktree prune --apply for eligible copies. To permanently discard one retained copy after review, use /worktree prune --discard <session>/<task>.")
		}
	case "list":
		if len(r.Items) == 0 {
			if q.All {
				return "No retained worktrees."
			}
			return "No retained worktrees in this session."
		}
		for _, item := range r.Items {
			if q.All {
				fmt.Fprintf(&out, "%s/%s  session=%s  git=%s  changes=%s  repo=%q\n", item.SessionID, item.TaskID, item.Session, item.Registration, item.Changes, item.Repository)
				continue
			}
			fmt.Fprintf(&out, "%s  %s  base=%s\n", item.TaskID, item.Path, item.Base)
			if item.Removing {
				fmt.Fprintf(&out, "  Cleanup pending: retry /worktree remove %s\n", item.TaskID)
			}
		}
	case "diff":
		return cmp.Or(string(r.patch), "No changes relative to the task base.")
	case "verify":
		return formatWorktreeStatus(q.TaskID, *r.Verification)
	case "remove":
		return "Worktree removed. Task history retained; this task can no longer resume."
	case "apply":
		if !*r.Applied {
			return "No changes to apply."
		}
		out.WriteString("Applied worktree changes to the main working copy. Test the combined result there. Worktree retained for resume.")
		if checkpoint {
			out.WriteString(" Use /rewind to restore the pre-apply files.")
		}
	}
	return out.String()
}

func formatWorktreeStatus(id string, status protocol.WorktreeVerification) string {
	switch {
	case status.Empty:
		return "No changes relative to the task base."
	case status.Forward && status.Reverse:
		return "Ambiguous patch. Both directions apply. Review /worktree diff " + id
	case status.Reverse:
		return "Reverse patch check passed in the main working copy. Review and run relevant tests there."
	case status.Forward:
		return "Patch can be applied to the main working copy. Review /worktree diff " + id + " before /worktree apply " + id
	default:
		return "Neither direction applies cleanly. Check for conflicting or partially integrated changes with /worktree diff " + id
	}
}

type worktreeApplyCheckpoint struct {
	*checkpoint.Manager
	session string
	message string
	begun   bool
}

func (c *worktreeApplyCheckpoint) Begin() error {
	_, err := c.BeginMessage(c.session, c.message)
	c.begun = err == nil
	return err
}

// Both slash commands and structured management own a standalone checkpoint.
func (b *Bot) applyWithCheckpoint(ctx context.Context, lease *worktree.Lease, sessionID, reviewed string) (changed bool, err error) {
	id := lease.Info.TaskID
	cp := worktreeApplyCheckpoint{Manager: b.sessions.checkpoints, session: sessionID, message: "/worktree apply " + id}
	var hook worktree.ApplyCheckpoint
	if cp.Manager != nil {
		hook = &cp
	}
	if reviewed == "" {
		changed, err = lease.Apply(ctx, hook)
	} else {
		changed, err = lease.ApplyReviewed(ctx, hook, reviewed)
	}
	if cp.begun {
		err = errors.Join(err, cp.Finish(sessionID))
		// Only an opened checkpoint changes the session index. Even a
		// partial apply must retain its recovery point.
		err = errors.Join(err, b.saveSession())
	}
	return changed, err
}
