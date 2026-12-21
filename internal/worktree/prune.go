package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
)

type PruneResult struct {
	Parent, Task, Path, Status, Reason string
}

// Prune scans only this repository. A single explicit parent/task can be
// discarded, but a batch can only remove copies with no unique changes.
func Prune(ctx context.Context, cwd, current string, execute bool, discard string) ([]PruneResult, error) {
	if discard != "" {
		parent, id, ok := strings.Cut(discard, "/")
		if execute || !ok || !fs.ValidWorktreeID(parent) || !fs.ValidWorktreeID(id) || parent == current {
			return nil, fmt.Errorf("expected one deleted session/task: %w", os.ErrInvalid)
		}
		return pruneOrphan(ctx, cwd, parent, id, true)
	}
	entries, err := os.ReadDir(fs.NekocodeDataDir("worktrees"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var results []PruneResult
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		if !entry.IsDir() || !fs.ValidWorktreeID(entry.Name()) || entry.Name() == current {
			continue
		}
		rows, err := pruneOrphan(ctx, cwd, entry.Name(), "", execute)
		if err != nil {
			return results, err
		}
		results = append(results, rows...)
	}
	return results, nil
}

func pruneOrphan(ctx context.Context, cwd, parent, target string, execute bool) ([]PruneResult, error) {
	dir := filepath.Join(fs.NekocodeDataDir("sessions"), parent)
	// A draft, corrupt session or session without session.json still owns its
	// directory. Require absence of the whole directory under the activity lock.
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		if target != "" {
			return nil, fmt.Errorf("session is not a confirmed orphan")
		}
		return nil, nil
	}
	lock, err := filelock.SessionActivity(dir, true)
	if err != nil {
		if target == "" && errors.Is(err, filelock.ErrSessionActive) {
			return nil, nil
		}
		return nil, err
	}
	defer cleanup.Close(lock)
	return pruneParent(ctx, cwd, parent, target, execute)
}

// PruneDeleted runs only after session deletion commits, while the caller
// still owns the exclusive session activity lock.
func PruneDeleted(ctx context.Context, cwd, parent string) ([]PruneResult, error) {
	if !fs.ValidWorktreeID(parent) {
		return nil, nil
	}
	return pruneParent(ctx, cwd, parent, "", true)
}

func pruneParent(ctx context.Context, cwd, parent, target string, execute bool) ([]PruneResult, error) {
	if _, err := os.Lstat(filepath.Join(fs.NekocodeDataDir("sessions"), parent)); !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("cannot confirm session deletion")
	}
	items, err := list(parent, true)
	if err != nil {
		return nil, err
	}
	var results []PruneResult
	if len(items) > 0 {
		root, _, err := repository(ctx, cwd)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if err := ctx.Err(); err != nil {
				return results, err
			}
			if item.Repository != root || target != "" && item.TaskID != target {
				continue
			}
			row := PruneResult{Parent: parent, Task: item.TaskID, Path: item.Path, Status: "eligible"}
			if err := pruneTask(ctx, root, parent, item.TaskID, removal{prune: true, orphan: true, preview: !execute, discard: target != ""}); err != nil {
				row.Status, row.Reason = "retained", err.Error()
				if target != "" {
					return nil, err
				}
			} else if execute {
				row.Status = "removed"
			}
			results = append(results, row)
		}
	}
	if target != "" && len(results) == 0 {
		return nil, fmt.Errorf("orphan not found in this repository: %w", os.ErrNotExist)
	}
	return results, ctx.Err()
}

func pruneTask(ctx context.Context, cwd, parent, id string, opt removal) error {
	lease, err := AcquireExisting(parent, id)
	if err != nil {
		return err
	}
	defer cleanup.Close(lease)
	info, err := lease.loadMetadata(ctx, cwd, id, opt.orphan)
	if err != nil {
		return err
	}
	if info.Removed {
		return lease.forgetRemoved(opt.preview)
	}
	if err := lease.pruneCheckout(ctx, opt); err != nil || !opt.orphan || opt.preview {
		return err
	}
	return lease.forgetRemoved(false)
}

// Only after session deletion, under exclusive session and task locks, can
// the permanent resume guard be retired. Never recursively delete this directory.
func (l *Lease) forgetRemoved(preview bool) error {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return err
	}
	if !l.Info.Removed || len(entries) != 2 || entries[0].Name() != "active.lock" || entries[1].Name() != "meta.json" || !entries[0].Type().IsRegular() || !entries[1].Type().IsRegular() {
		return fmt.Errorf("unexpected files in removed task directory")
	}
	if preview {
		return nil
	}
	for _, name := range []string{"meta.json", "active.lock"} {
		if err := os.Remove(filepath.Join(l.dir, name)); err != nil {
			return err
		}
	}
	if err := os.Remove(l.dir); err != nil {
		return err
	}
	// Other tasks may still own the parent.
	_ = os.Remove(filepath.Dir(l.dir))
	return nil
}

func (lease *Lease) pruneCheckout(ctx context.Context, opt removal) error {
	info := lease.Info
	ctx, release, err := filelock.UseWorkspaceWriter(ctx, lease.workspaceState, []string{info.Path})
	if err != nil {
		return err
	}
	defer release()
	if info.Removing {
		// Finish an interrupted ref cleanup only when no files have reappeared.
		if _, err := os.Lstat(info.Path); errors.Is(err, os.ErrNotExist) {
			opt.prune, opt.discard = false, false
			return lease.removeCheckout(ctx, opt)
		}
		lease.Info.Removing = false
	}
	if err := lease.validateCheckout(ctx, info.Repository, info.CommonDir, info.TaskID); err != nil {
		return err
	}
	return lease.removeCheckout(ctx, opt)
}

// ReclaimDeletedTask runs after a task tombstone has made resume unavailable.
// Missing, busy or unverifiable copies are left for later inspection.
func ReclaimDeletedTask(ctx context.Context, cwd, parent, id string) error {
	return pruneTask(ctx, cwd, parent, id, removal{prune: true})
}
