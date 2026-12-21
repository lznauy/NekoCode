package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nekocode/agent/prompt"
	"nekocode/agent/subagent"
	"nekocode/internal/fs"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/tools/catalog"
	toolcore "nekocode/tools/core"
	runner "nekocode/tools/executor"
	"nekocode/tools/permission"
	"nekocode/tools/workspace"
)

// workerTools owns a task-local toolbox and, for isolated work, its checkout.
// Shared foreground tasks use the parent's selected tools instead.
type workerTools struct {
	stop  func() error
	box   *catalog.Toolbox
	info  worktree.Info
	lease *worktree.Lease
}

func openWorkerTools(ctx context.Context, cwd, parentID, id string, media catalog.ToolboxConfig, checkout *taskCheckout) (*workerTools, error) {
	t := &workerTools{}
	if checkout == nil {
		media.Workspace = workspace.New(cwd, nil)
	} else {
		var err error
		t.info, t.lease, err = checkout.open(ctx, cwd, parentID, id)
		if err != nil {
			return nil, err
		}
		media.Workspace, err = worktreeWorkspace(t.info)
		if err != nil {
			return nil, errors.Join(err, t.lease.Close())
		}
	}
	t.box = catalog.NewToolboxWithConfig(media)
	t.box.SetSessionID(id)
	t.stop = sync.OnceValue(t.box.Close)
	return t, nil
}

func (t *workerTools) Close() error {
	// Stop the task's processes before releasing the checkout to another writer.
	err := t.stop()
	if t.lease != nil {
		err = errors.Join(err, t.lease.Close())
	}
	return err
}

// Bind the sandbox only when constructing the execution engine. A permission
// probe for resuming a task must not install its sandbox in the toolbox.
func (t *workerTools) bind(cfg *subagent.RunConfig) {
	configure := cfg.ConfigurePermissions
	cfg.ConfigurePermissions = func(e *runner.Executor) {
		configure(e)
		t.box.SetSandboxEngine(e.SandboxEngine())
	}
	cfg.Environment = func() prompt.Environment {
		return workspaceEnvironment(t.box.Workspace(), t.box.ManagedProcessSummary())
	}
	if t.lease != nil {
		cfg.Prompt = checkoutPrompt(t.info, cfg.Prompt)
	}
}

func checkoutPrompt(info worktree.Info, task string) string {
	// Resolve the execution location before presenting a task which may
	// quote an absolute parent path. Only Git metadata may be visible there.
	location := "[Worktree isolation] Work only in " + info.Cwd + ". Use relative paths and run Git read-only here (shared .git/index.lock is read-only; restore files with edit/write or git show HEAD:<path> > <path> instead of git checkout/add/apply). Put temporary scripts in $NEKOCODE_SCRATCH or /tmp, and avoid leaving unignored cache dirs (e.g. .pnpm-store/) inside the checkout. Leave your edits here for the parent agent to integrate. Do not enter the parent repository or remove this checkout."
	if info.Snapshot {
		location += " This snapshot includes inherited staged, unstaged and non-ignored untracked changes. Preserve them and report only your own changes. Untracked files present at startup belong to the user. Never clean them up to make git status look clean."
	} else {
		location += " This checkout starts at " + info.Base + ". Parent uncommitted changes are excluded."
		if info.Repository != "" {
			if c := worktree.Changes(info.Repository); c.Available && (c.Added > 0 || c.Deleted > 0 || c.Untracked > 0) {
				location += fmt.Sprintf(" [Parent workspace notice: parent repository has uncommitted/untracked changes (+%d/-%d lines, %d untracked) NOT present here. Do not inspect or copy them from the parent repository. If your task depends on existing uncommitted edits or any assigned file is missing/outdated here, stop immediately without editing and hand off as blocked requesting isolation=\"snapshot\".]", c.Added, c.Deleted, c.Untracked)
			}
		}
	}

	return location + "\n\n" + task
}

func sharedWorkerWorkspace(parent *workspace.Manager, outputs *toolcore.OutputStore, id string) (*workspace.Manager, error) {
	if outputs == nil {
		return nil, fmt.Errorf("worker output store is unavailable")
	}
	parentDir, err := outputs.Directory()
	if err != nil {
		return nil, err
	}
	output, err := outputs.Child("subagents").Child(id).Directory()
	if err != nil {
		return nil, err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	return parent.Delegate(id, output, fs.NekocodeDataDir("sessions"), fs.NekocodeDataDir("images"), filepath.Join(fs.NekocodeHome(), "tmp", "images"), filepath.Join(cache, "nekocode", "shell"), parentDir)
}

// A linked checkout points back into the common Git directory. Native
// shells overlay /tmp, hiding that directory even for read-only git diff.
// Use the validated lease identity, never a path parsed from worker files.
func worktreeWorkspace(info worktree.Info) (*workspace.Manager, error) {
	cwd := info.Cwd
	stored, err := permission.NewStore(cwd).WorkspaceRoots()
	if err != nil {
		return nil, err
	}
	roots := appendStoredWorkspaceRoots(nil, stored)
	if strings.HasPrefix(info.CommonDir, "/tmp/") && info.CommonDir == filepath.Join(info.Repository, ".git") {
		roots = append(roots, workspace.Root{Path: info.CommonDir, Access: workspace.AccessReadOnly, Canonical: true})
	}
	return workspace.New(cwd, roots), nil
}

func workspaceEnvironment(manager *workspace.Manager, processes string) prompt.Environment {
	env := prompt.Environment{Cwd: manager.Primary(), ManagedProcesses: processes}
	for _, root := range manager.Snapshot() {
		env.Roots = append(env.Roots, prompt.Root{Path: root.Path, Access: string(root.Access), FileOnly: root.FileOnly})
	}
	return env
}

// WorkspaceRoot is the directory shared by foreground turns and non-isolated workers.
func (b *Bot) WorkspaceRoot() string { return b.cwd }

// WorkspaceWriteRoots includes configured directories and active session grants.
func (b *Bot) WorkspaceWriteRoots() []string {
	if b.toolbox == nil {
		return nil
	}
	var paths []string
	for _, root := range b.toolbox.Workspace().Snapshot() {
		if root.Access == workspace.AccessReadWrite {
			paths = append(paths, root.Path)
		}
	}
	return paths
}

func (b *Bot) WorkspaceChanges() protocol.WorkspaceChanges {
	return worktree.Changes(b.cwd)
}

// Stop task processes before measuring the handoff, while the checkout
// lease is still exclusive. A failed observation never implies no edits.
func (t *workerTools) handoff(ctx context.Context) (protocol.WorktreeChanges, string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	stats := protocol.WorktreeChanges{State: "unknown"}
	if err := t.stop(); err == nil {
		stats, _ = t.lease.Summarize(ctx)
	}
	label := stats.State
	if stats.Files > 0 {
		label += fmt.Sprintf(" · %d files +%d -%d", stats.Files, stats.Added, stats.Deleted)
		if stats.Binary > 0 {
			label += fmt.Sprintf(" · %d binary", stats.Binary)
		}
	}
	return stats, fmt.Sprintf("\n[Worktree retained: task=%s · changes=%s]", t.info.TaskID, label)
}
