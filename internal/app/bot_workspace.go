package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	return t, nil
}

func (t *workerTools) Close() error {
	// Stop the task's processes before releasing the checkout to another writer.
	err := t.box.Close()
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
	location := "[Worktree isolation] Work only in " + info.Cwd + ". Use relative paths and run git here. Never cd or git -C into the parent repository. Its files may be hidden even when .git is visible. Leave results here for review. Do not apply or remove this worktree yourself."
	if info.Snapshot {
		location += " This snapshot preserves staged, unstaged and non-ignored untracked changes. Compare both sides of the diff, using git diff -w HEAD for alignment and git show HEAD:<path> for moved definitions. /worktree diff shows only changes since this snapshot."
	} else {
		location += " This checkout starts at " + info.Base + ". Parent uncommitted changes are excluded."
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
