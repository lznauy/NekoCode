package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"nekocode/internal/fs"
)

// InventoryRow describes a retained checkout even when its parent session or
// Git registration is gone. Unknown state never implies safe removal.
type InventoryRow struct {
	Parent, Task, Repository, Session, Registration, Changes string
}

func Inventory(ctx context.Context) ([]InventoryRow, error) {
	home := fs.NekocodeHome()
	root := filepath.Join(home, "worktrees")
	parents, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rows []InventoryRow
	for _, parent := range parents {
		if !parent.IsDir() || !fs.ValidWorktreeID(parent.Name()) {
			continue
		}
		session := "unreadable"
		info, err := os.Lstat(filepath.Join(home, "sessions", parent.Name(), "session.json"))
		switch {
		case errors.Is(err, os.ErrNotExist):
			session = "missing"
		case err == nil && info.Mode().IsRegular():
			session = "present"
		}
		dir := filepath.Join(root, parent.Name())
		tasks, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, task := range tasks {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !task.IsDir() || !fs.ValidWorktreeID(task.Name()) {
				continue
			}
			row := InventoryRow{Parent: parent.Name(), Task: task.Name(), Session: session, Registration: "unknown", Changes: "unknown"}
			if inspectCheckout(ctx, filepath.Join(dir, task.Name()), &row) {
				rows = append(rows, row)
			}
		}
	}
	return rows, ctx.Err()
}

func inspectCheckout(ctx context.Context, dir string, row *InventoryRow) bool {
	tree := filepath.Join(dir, "tree")
	b, err := fs.ReadRegularFile(ctx, filepath.Join(dir, "meta.json"), 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		// Looking up an unknown task can leave just its persistent lock.
		// Preserve incomplete checkouts with any other recovery evidence.
		entries, readErr := os.ReadDir(dir)
		if readErr == nil && (len(entries) == 0 || len(entries) == 1 && entries[0].Name() == "active.lock" && entries[0].Type().IsRegular()) {
			return false
		}
	}
	var info Info
	if err != nil || json.Unmarshal(b, &info) != nil || info.TaskID != row.Task || info.Path != tree {
		return true
	}
	row.Repository = info.Repository
	if info.Removed {
		if _, err := os.Lstat(tree); errors.Is(err, os.ErrNotExist) {
			return false
		}
		return true
	}
	real, err := filepath.EvalSymlinks(tree)
	if errors.Is(err, os.ErrNotExist) {
		row.Registration = "checkout-missing"
		return true
	}
	if err != nil || real != tree {
		return true
	}
	b, err = fs.ReadRegularFile(ctx, filepath.Join(tree, ".git"), 64<<10)
	if err != nil {
		return true
	}
	admin, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if !ok {
		return true
	}
	if !filepath.IsAbs(admin) {
		admin = filepath.Join(tree, admin)
	}
	// Git's backlink distinguishes a valid linked checkout from a directory
	// left behind after a registration was removed or reused elsewhere.
	if filepath.Dir(filepath.Dir(admin)) != info.CommonDir || filepath.Base(filepath.Dir(admin)) != "worktrees" {
		return true
	}
	b, err = fs.ReadRegularFile(ctx, filepath.Join(admin, "gitdir"), 64<<10)
	if errors.Is(err, os.ErrNotExist) {
		row.Registration = "missing"
		return true
	}
	if err != nil {
		return true
	}
	back := strings.TrimSuffix(string(b), "\n")
	if !filepath.IsAbs(back) {
		back = filepath.Join(admin, back)
	}
	if filepath.Clean(back) != filepath.Join(tree, ".git") {
		row.Registration = "mismatch"
		return true
	}
	repo, err := openGit(ctx, tree)
	if err != nil {
		return true
	}
	root, common, err := repo.repository(ctx)
	if err != nil || root != tree || common != info.CommonDir {
		return true
	}
	row.Registration = "registered"
	if !validBase.MatchString(info.Base) {
		return true
	}
	head, err := repo.output(ctx, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return true
	}
	status, err := repo.run(ctx, []string{"--no-optional-locks", "status", "--porcelain=v1", "--untracked-files=normal", "--ignored=matching", "--ignore-submodules=all", "-z"}, nil, nil)
	if err != nil {
		return true
	}
	switch {
	case len(status) != 0 && head != info.initialHEAD():
		row.Changes = "working-copy-and-HEAD-changed"
	case len(status) != 0:
		row.Changes = "working-copy-changed"
	case head != info.initialHEAD():
		row.Changes = "HEAD-differs-from-base"
	default:
		// Status can omit changes to Git links and files carrying index flags.
		index, err := repo.run(ctx, []string{"ls-files", "--stage", "-v", "-z"}, nil, nil)
		if err != nil {
			return true
		}
		switch snapshotIndexReason(index) {
		case "":
			row.Changes = "clean-at-base"
		case "submodules":
			row.Changes = "submodules-not-checked"
		case "index_flags":
			row.Changes = "index-flags-not-checked"
		}
	}
	return true
}
