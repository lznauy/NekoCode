package executor

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/permission"
	"nekocode/tools/toolutil"
	"nekocode/tools/workspace"
)

func (e *Executor) ensureWorkspaceAccess(ctx context.Context, tc core.ToolCallItem, confirmFn protocol.ConfirmFunc) (core.ToolCallItem, error) {
	if tc.Name == "image_understand" {
		paths, err := toolutil.ImageUnderstandingPaths(tc.Args)
		if err != nil {
			return tc, err
		}
		for i, path := range paths {
			if err := validateLocalImagePath(path); err != nil {
				return tc, err
			}
			safe, _, allowed, err := e.workspace.CheckReadLexical(path)
			if err != nil {
				return tc, err
			}
			if !allowed {
				return tc, fmt.Errorf("image path is outside configured workspaces: %s", safe)
			}
			paths[i] = safe
		}
		next := maps.Clone(tc.Args)
		if _, batch := tc.Args["paths"]; batch {
			next["paths"] = paths
		} else {
			next["path"] = paths[0]
		}
		tc.Args = next
		return tc, nil
	}
	// Each target gets its own workspace check; diff's display header is
	// never a filesystem authority or an execution argument to rewrite.
	access, ok := fileToolAccess(tc.Name)
	if !ok {
		return tc, nil
	}
	targets := permission.FileToolTargets(tc.Name, tc.Args)
	if len(targets) > 0 {
		tc.Args = copyFileArgs(tc.Args)
	}
	for _, target := range targets {
		if target.Path == "" {
			return tc, errors.New("file path must not be empty")
		}
		safe, err := e.ensureFilePathAccess(ctx, tc.Name, tc.ID, target.Path, access, confirmFn)
		if err != nil {
			return tc, err
		}
		target.Set(tc.Args, safe)
	}
	return tc, nil
}

func (e *Executor) ensureFilePathAccess(ctx context.Context, toolName, callID, path string, access workspace.Access, confirmFn protocol.ConfirmFunc) (string, error) {
	policy := e.permissionSnapshot()
	var safePath string
	var allowed bool
	var err error
	if toolName == "image_gen" {
		safePath, _, allowed, err = e.workspace.CheckWriteDirectory(path)
	} else if access == workspace.AccessReadWrite {
		safePath, _, allowed, err = e.workspace.CheckWrite(path)
	} else {
		safePath, _, allowed, err = e.workspace.CheckRead(path)
	}
	if err != nil {
		return "", err
	}
	if allowed {
		return safePath, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	grant := workspace.Root{Path: safePath, Access: access}
	if toolName != "image_gen" {
		grant, err = workspace.CandidateGrant(safePath, access)
		if err != nil {
			return "", err
		}
	}
	rootApproval, err := e.workspace.PrepareGrant(grant)
	if err != nil {
		return "", err
	}
	if policy.store != nil && e.workspace.BindingPending(rootApproval) {
		var restored bool
		err := e.withWorkspaceApproval(ctx, policy, func() error {
			var err error
			restored, err = e.workspace.RetryRootBinding(rootApproval, func(root workspace.Root) (bool, error) {
				return policy.store.HasWorkspaceRoot(root.Path, string(root.Access), root.FileOnly)
			})
			return err
		})
		if err != nil {
			return "", err
		}
		if restored {
			return safePath, nil
		}
	}
	if e.FullAccess() {
		if err := e.commitWorkspaceApproval(ctx, policy, rootApproval, false); err != nil {
			return "", err
		}
		return safePath, nil
	}
	if confirmFn == nil {
		return "", fmt.Errorf("workspace access required for %s: %s", access, safePath)
	}
	root := rootApproval.Root()
	target := "directory"
	if root.FileOnly {
		target = "file"
	}
	approval := &protocol.ApprovalContext{
		Source:            "workspace",
		Reason:            fmt.Sprintf("add %s workspace for %s", access, toolName),
		Scope:             protocol.ApprovalScopeProject,
		Workspace:         root.Path,
		WorkspaceTarget:   target,
		RememberWorkspace: policy.workspace,
	}
	if policy.store == nil || policy.workspace == "" {
		approval.Scope = protocol.ApprovalScopeOnce
	}
	if access == workspace.AccessReadWrite {
		approval.WritePaths = []string{root.Path}
	}
	req := protocol.NewApprovalRequest("workspace", map[string]any{
		"path":           root.Path,
		"access":         string(access),
		"requested_path": safePath,
	}, protocol.ConfirmKindPermission, approval)
	req.CallID = callID
	canRemember := approval.CanRemember()
	reply := confirmFn(req)
	if !reply.Allowed {
		return "", errors.New("workspace access denied by user; do not retry the same request — ask the user how to proceed")
	}
	if err := e.commitWorkspaceApproval(ctx, policy, rootApproval, canRemember && reply.Remember); err != nil {
		return "", err
	}
	return safePath, nil
}

func (e *Executor) commitWorkspaceApproval(ctx context.Context, policy permissionSnapshot, approval workspace.RootApproval, remember bool) error {
	var persist func(workspace.Root) error
	if remember {
		if policy.store == nil {
			return fmt.Errorf("cannot save workspace approval: project permission store is unavailable")
		}

		persist = func(root workspace.Root) error {
			if err := policy.store.RememberWorkspaceRoot(permission.WorkspaceRoot{Path: root.Path, Access: string(root.Access), FileOnly: &root.FileOnly}); err != nil {
				return fmt.Errorf("cannot save workspace approval; access was not granted: %w", err)
			}
			return nil
		}
	}
	return e.withWorkspaceApproval(ctx, policy, func() error {
		_, err := e.workspace.CommitRootApproval(approval, persist)
		return err
	})
}

func (e *Executor) withWorkspaceApproval(ctx context.Context, policy permissionSnapshot, commit func() error) error {
	e.fnMu.Lock()
	defer e.fnMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !policy.currentLocked(e) {
		return errApprovalContextChanged
	}
	return commit()
}

func fileToolAccess(toolName string) (workspace.Access, bool) {
	switch toolName {
	case "read", "list", "tree", "grep", "glob", "diff", "image_understand":
		return workspace.AccessReadOnly, true
	case "write", "edit", "image_gen":
		return workspace.AccessReadWrite, true
	default:
		return "", false
	}
}

func (e *Executor) normalizeFilePolicyPath(tc core.ToolCallItem) core.ToolCallItem {
	targets := permission.FileToolTargets(tc.Name, tc.Args)
	if len(targets) == 0 {
		return tc
	}
	tc.Args = copyFileArgs(tc.Args)
	e.normalizeFileTargets(tc.Args, targets, e.permissionSnapshot().home)
	return tc
}

// A pathless glob or grep needs a writable map for its default path.
func copyFileArgs(args map[string]any) map[string]any {
	next := make(map[string]any, len(args)+1)
	maps.Copy(next, args)
	return next
}

// Only rewrite detached arguments.
func (e *Executor) normalizeFileTargets(args map[string]any, targets []permission.FileTarget, home string) {
	root := e.workspace.Primary()
	for _, target := range targets {
		target.Set(args, permission.LexicalPath(target.Path, root, home))
	}
}
