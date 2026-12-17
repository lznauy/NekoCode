package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"nekocode/internal/cleanup"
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

func worktreeTaskAction(action string) bool {
	switch action {
	case "diff", "verify", "apply", "remove":
		return true
	}
	return false
}

func (b *Bot) registerWorktreeCommands(p *command.Parser) {
	p.RegisterAction("worktree", "Manage isolated task results: list, diff, verify, apply, remove", func(ctx context.Context, argText string) (protocol.CommandResult, error) {
		const usage = "Usage: /worktree list [--all] | diff <task-id> | verify <task-id> | apply <task-id> | remove <task-id> [--discard]"
		action, target := slash.CutWord(argText)
		sessionID := b.sessions.store.CurrentID()
		if action == "" || action == "list" {
			if target != "" && target != "--all" {
				return command.Handled(usage)
			}
			return listWorktrees(ctx, sessionID, target == "--all")
		}
		id, option := slash.CutWord(target)
		discard := action == "remove" && option == "--discard"
		if !worktreeTaskAction(action) || id == "" || option != "" && !discard {
			return command.Handled(usage)
		}
		lease, err := worktree.AcquireExisting(sessionID, id)
		if err != nil {
			return command.Handled(err.Error())
		}
		defer cleanup.Close(lease)
		load := lease.Load
		if action == "remove" {
			load = lease.LoadForRemoval
		}
		if _, err := load(ctx, b.cwd, id); err != nil {
			return command.Handled(err.Error())
		}
		switch action {
		case "diff":
			patch, err := lease.Diff(ctx)
			if err != nil {
				return command.Handled(err.Error())
			}
			if len(patch) == 0 {
				return command.Handled("No changes relative to the task base.")
			}
			return command.Handled(string(patch))
		case "verify":
			return verifyWorktree(ctx, lease)
		case "apply":
			return b.applyWorktree(ctx, lease, sessionID)
		case "remove":
			if err := lease.Remove(ctx, discard); err != nil {
				return command.Handled(err.Error())
			}
			return command.Handled("Worktree removed. Task history retained; this task can no longer resume.")
		}
		return command.Handled(usage)
	})
}

func listWorktrees(ctx context.Context, sessionID string, all bool) (protocol.CommandResult, error) {
	if all {
		rows, err := worktree.Inventory(ctx)
		if err != nil {
			return command.Handled(err.Error())
		}
		if len(rows) == 0 {
			return command.Handled("No retained worktrees.")
		}
		var out strings.Builder
		for _, r := range rows {
			fmt.Fprintf(&out, "%s/%s  session=%s  git=%s  changes=%s\n", r.Parent, r.Task, r.Session, r.Registration, r.Changes)
		}
		return command.Handled(out.String())
	}
	items, err := worktree.List(sessionID)
	if err != nil {
		return command.Handled(err.Error())
	}
	if len(items) == 0 {
		return command.Handled("No retained worktrees in this session.")
	}
	var out strings.Builder
	for _, i := range items {
		fmt.Fprintf(&out, "%s  %s  base=%s\n", i.TaskID, i.Path, i.Base)
		if i.Removing {
			fmt.Fprintf(&out, "  Cleanup pending: retry /worktree remove %s\n", i.TaskID)
		}
	}
	return command.Handled(out.String())

}

func verifyWorktree(ctx context.Context, lease *worktree.Lease) (protocol.CommandResult, error) {
	id := lease.Info.TaskID
	status, err := lease.Verify(ctx)
	switch {
	case err != nil:
		return command.Handled("Worktree verification failed: " + err.Error())
	case status.Empty:
		return command.Handled("No changes relative to the task base.")
	case status.Forward && status.Reverse:
		return command.Handled("Ambiguous patch. Both directions apply. Review /worktree diff " + id)
	case status.Reverse:
		return command.Handled("Reverse patch check passed in the main working copy. Review and run relevant tests there.")
	case status.Forward:
		return command.Handled("Patch can be applied to the main working copy. Review /worktree diff " + id + " before /worktree apply " + id)
	default:
		return command.Handled("Neither direction applies cleanly. Check for conflicting or partially integrated changes with /worktree diff " + id)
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

func (b *Bot) applyWorktree(ctx context.Context, lease *worktree.Lease, sessionID string) (protocol.CommandResult, error) {
	id := lease.Info.TaskID
	cp := worktreeApplyCheckpoint{Manager: b.sessions.checkpoints, session: sessionID, message: "/worktree apply " + id}
	var hook worktree.ApplyCheckpoint
	if cp.Manager != nil {
		hook = &cp
	}
	changed, err := lease.Apply(ctx, hook)
	if cp.begun {
		err = errors.Join(err, cp.Finish(sessionID))
		// Only an opened checkpoint changes the session index. Even a
		// partial apply must retain its recovery point.
		if saveErr := b.saveSession(); saveErr != nil {
			if changed {
				saveErr = fmt.Errorf("worktree changes applied but saving the checkpoint to the session failed: %w", saveErr)
			}
			return protocol.CommandResult{}, errors.Join(err, saveErr)
		}
	}
	if err != nil {
		if changed {
			return command.Handled("Worktree changes were applied, but checkpoint finalization failed: " + err.Error())
		}
		return command.Handled("Worktree apply failed; result retained: " + err.Error())
	}
	if !changed {
		return command.Handled("No changes to apply.")
	}
	message := "Applied worktree changes to the main working copy. Check with /worktree verify " + id + " and run relevant tests there. Worktree retained until explicitly removed."
	if cp.begun {
		message += " Use /rewind to restore the pre-apply files."
	}
	return command.Handled(message)
}
