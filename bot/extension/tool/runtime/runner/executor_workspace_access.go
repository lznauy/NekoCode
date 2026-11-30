package runner

import (
	"context"
	"fmt"
	"strings"

	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/permission"
	"nekocode/bot/extension/tool/runtime/toolutil"
	"nekocode/bot/extension/tool/runtime/workspace"
	"nekocode/protocol"
	"nekocode/util/filelock"
)

func (e *Executor) ensureWorkspaceAccess(ctx context.Context, tc core.ToolCallItem, confirmFn protocol.ConfirmFunc) (core.ToolCallItem, string, bool) {
	if tc.Name == "image_understand" {
		paths, err := toolutil.ImageUnderstandingPaths(tc.Args)
		if err != nil {
			return tc, err.Error(), false
		}
		for i, path := range paths {
			if err := validateLocalImagePath(path); err != nil {
				return tc, err.Error(), false
			}
			safe, _, allowed, err := e.workspace.CheckReadLexical(path)
			if err != nil {
				return tc, err.Error(), false
			}
			if !allowed {
				return tc, fmt.Sprintf("image path is outside configured workspaces: %s", safe), false
			}
			paths[i] = safe
		}
		next := make(map[string]any, len(tc.Args))
		for k, v := range tc.Args {
			next[k] = v
		}
		if _, batch := tc.Args["paths"]; batch {
			next["paths"] = paths
		} else {
			next["path"] = paths[0]
		}
		tc.Args = next
		return tc, "", true
	}
	// Each target gets its own workspace check; diff's display header is
	// never a filesystem authority or an execution argument to rewrite.
	access, ok := fileToolAccess(tc.Name)
	if !ok {
		return tc, "", true
	}
	for _, target := range permission.FileToolTargets(tc.Name, tc.Args) {
		if target.Path == "" {
			return tc, "file path must not be empty", false
		}
		safe, message, allowed := e.ensureFilePathAccess(ctx, tc.Name, tc.ID, target.Path, access, confirmFn)
		if !allowed {
			return tc, message, false
		}
		tc.Args = permission.SetFileTarget(tc.Args, target, safe)
	}
	return tc, "", true
}

func (e *Executor) ensureFilePathAccess(ctx context.Context, toolName, callID, path string, access workspace.Access, confirmFn protocol.ConfirmFunc) (string, string, bool) {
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
		return "", err.Error(), false
	}
	if allowed {
		return safePath, "", true
	}
	grant := workspace.Root{Path: safePath, Access: access}
	if toolName != "image_gen" {
		grant, err = workspace.CandidateGrant(safePath, access)
		if err != nil {
			return "", err.Error(), false
		}
	}
	rootApproval, err := e.workspace.PrepareGrant(grant)
	if err != nil {
		return "", err.Error(), false
	}
	if policy.store != nil && e.workspace.BindingPending(rootApproval) {
		var restored bool
		err := e.withWorkspaceApproval(ctx, policy, rootApproval, func() error {
			var err error
			restored, err = e.workspace.RetryRootBinding(rootApproval, func(root workspace.Root) (bool, error) {
				return policy.store.HasWorkspaceRoot(root.Path, string(root.Access), root.FileOnly)
			})
			return err
		})
		if err != nil {
			return "", err.Error(), false
		}
		if restored {
			return safePath, "", true
		}
	}
	if e.FullAccess() {
		if err := e.commitWorkspaceApproval(ctx, policy, rootApproval, false); err != nil {
			return "", err.Error(), false
		}
		return safePath, "", true
	}
	if confirmFn == nil {
		return "", fmt.Sprintf("workspace access required for %s: %s", access, safePath), false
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
	if !canRemember {
		reply.Remember = false
	}
	if !reply.Allowed {
		return "", "workspace access denied by user; do not retry the same request — ask the user how to proceed", false
	}
	if err := e.commitWorkspaceApproval(ctx, policy, rootApproval, reply.Remember); err != nil {
		return "", err.Error(), false
	}
	return safePath, "", true
}

func (e *Executor) commitWorkspaceApproval(ctx context.Context, policy permissionSnapshot, approval workspace.RootApproval, remember bool) error {
	var persist func(workspace.Root) error
	if remember && policy.store == nil {
		return fmt.Errorf("cannot save workspace approval: project permission store is unavailable")
	}
	if remember && policy.store != nil {
		persist = func(root workspace.Root) error {
			if err := policy.store.RememberWorkspaceRoot(permission.WorkspaceRoot{Path: root.Path, Access: string(root.Access), FileOnly: &root.FileOnly}); err != nil {
				return fmt.Errorf("cannot save workspace approval; access was not granted: %w", err)
			}
			return nil
		}
	}
	return e.withWorkspaceApproval(ctx, policy, approval, func() error {
		_, err := e.workspace.CommitRootApproval(approval, persist)
		return err
	})
}

func (e *Executor) withWorkspaceApproval(ctx context.Context, policy permissionSnapshot, approval workspace.RootApproval, commit func() error) error {
	e.fnMu.Lock()
	defer e.fnMu.Unlock()
	if !policy.currentLocked(e) {
		return errApprovalContextChanged
	}
	if approval.Root().Access == workspace.AccessReadWrite {
		return filelock.WithWorkspaceWriteGrant(ctx, approval.Root().Path, commit)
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

// fileToolPath identifies all target arguments for detecting canonical changes.
// It is not used to resolve a batch as though it were a single path.
func fileToolPath(tc core.ToolCallItem) string {
	targets := permission.FileToolTargets(tc.Name, tc.Args)
	paths := make([]string, len(targets))
	for i, target := range targets {
		paths[i] = target.Path
	}
	return strings.Join(paths, "\x00")
}

func (e *Executor) normalizeFilePolicyPath(tc core.ToolCallItem) core.ToolCallItem {
	policy := e.permissionSnapshot()
	for _, target := range permission.FileToolTargets(tc.Name, tc.Args) {
		tc.Args = permission.SetFileTarget(tc.Args, target, permission.LexicalPath(target.Path, e.workspace.Primary(), policy.home))
	}
	return tc
}
