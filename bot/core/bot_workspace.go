package core

import (
	"context"

	"nekocode/bot/extension/tool/runtime/permission"
	"nekocode/bot/extension/tool/runtime/workspace"
	"nekocode/bot/prompt"
	"nekocode/bot/worktree"
	"nekocode/protocol"
	"nekocode/util/filelock"
)

// An isolated worker opens only its checkout's remembered roots. Reserve each
// writable root on the running worker's lease before exposing it to tools.
func worktreeWorkspace(cwd string) (*workspace.Manager, error) {
	stored, err := permission.NewStore(cwd).WorkspaceRoots()
	if err != nil {
		return nil, err
	}
	return workspace.New(cwd, appendStoredWorkspaceRoots(nil, stored)), nil
}

func reserveWorktreeRoots(ctx context.Context, manager *workspace.Manager) error {
	primary := manager.Primary()
	for _, root := range manager.Snapshot() {
		if root.Access == workspace.AccessReadWrite && root.Path != primary {
			if err := filelock.WithWorkspaceWriteGrant(ctx, root.Path, func() error { return nil }); err != nil {
				return err
			}
		}
	}
	return nil
}

func workerEnvironment(manager *workspace.Manager, processes string) prompt.Environment {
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
