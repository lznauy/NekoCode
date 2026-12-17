package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/filelock"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/permission"
	"nekocode/tools/workspace"
)

func TestWorkspaceApprovalSaveFailureDoesNotGrantAccess(t *testing.T) {
	e := newPermTestExecutor(t)
	primary, extra := t.TempDir(), t.TempDir()
	e.SetProjectStore(primary)
	e.workspace.Configure(primary, nil)
	dir := filepath.Dir(e.permStore.Path())
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "permissions.json"), []byte("broken JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	call := core.ToolCallItem{Name: "write", Args: map[string]any{"path": filepath.Join(extra, "output.txt")}}
	_, accessErr := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowRemembered() })
	if accessErr == nil || !strings.Contains(accessErr.Error(), "cannot save workspace approval") {
		t.Fatalf("workspace save failure hidden: %v", accessErr)
	}
	if _, _, allowed, err := e.workspace.CheckWrite(call.Args["path"].(string)); err != nil || allowed {
		t.Fatalf("failed approval left a session grant: allowed=%t err=%v", allowed, err)
	}
	if _, accessErr := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowOnce() }); accessErr != nil {
		t.Fatalf("one-time workspace approval should work: %v", accessErr)
	}
}

func TestWorkspaceApprovalRejectsChangedContext(t *testing.T) {
	for _, change := range []string{"project", "session", "session_aba", "configuration", "symlink"} {
		t.Run(change, func(t *testing.T) {
			e := newPermTestExecutor(t)
			primary, extra, other := t.TempDir(), t.TempDir(), t.TempDir()
			e.SetProjectStore(primary)
			e.workspace.Configure(primary, nil)
			e.workspace.SetSession("A")
			call := core.ToolCallItem{Name: "write", Args: map[string]any{"path": filepath.Join(extra, "output.txt")}}
			_, accessErr := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply {
				switch change {
				case "project":
					e.SetProjectStore(other)
				case "session":
					e.workspace.SetSession("B")
				case "session_aba":
					e.workspace.SetSession("B")
					e.workspace.SetSession("A")
				case "configuration":
					e.workspace.Configure(other, nil)
				case "symlink":
					if err := os.Rename(extra, extra+"-moved"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(other, extra); err != nil {
						t.Skipf("symlinks unavailable: %v", err)
					}
				}
				return protocol.AllowRemembered()
			})
			if accessErr == nil {
				t.Fatalf("approval survived changed %s", change)
			}
			for _, root := range []string{primary, other} {
				if saved, err := permission.NewStore(root).WorkspaceRoots(); err != nil || len(saved) != 0 {
					t.Fatalf("expected empty workspace permissions: roots=%v, err=%v", saved, err)
				}
			}
			if len(e.workspace.Snapshot()) != 1 {
				t.Fatalf("stale approval left an extra session root: %+v", e.workspace.Snapshot())
			}
		})
	}
}

func TestOutputDirectoryRequiresDirectoryApproval(t *testing.T) {
	e := newPermTestExecutor(t)
	path := filepath.Join(t.TempDir(), "output")
	e.workspace.Configure(t.TempDir(), []workspace.Root{{Path: path, Access: workspace.AccessReadWrite, FileOnly: true}})
	call := core.ToolCallItem{Name: "image_gen", Args: map[string]any{"output_dir": path}}
	if _, accessErr := e.ensureWorkspaceAccess(t.Context(), call, nil); accessErr == nil {
		t.Fatal("file-only grant authorized output directory")
	}
	if _, accessErr := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowOnce() }); accessErr != nil {
		t.Fatal(accessErr)
	}
	if _, _, ok, err := e.workspace.CheckWriteDirectory(path); !ok || err != nil {
		t.Fatalf("directory approval: %v %v", ok, err)
	}
}

func TestWorkspaceApprovalIdentifiesTargetOnWire(t *testing.T) {
	tempFile, err := os.CreateTemp("", "workspace-target-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testutil.Check(t, os.Remove(tempFile.Name())) })
	if err := tempFile.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, tc := range []struct{ request, target, kind string }{
		{tempFile.Name(), tempFile.Name(), "file"},
		{filepath.Join(dir, "new.txt"), dir, "directory"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			e := newPermTestExecutor(t)
			e.workspace.Configure(t.TempDir(), nil)
			call := core.ToolCallItem{Name: "write", Args: map[string]any{"path": tc.request}}
			called := false
			_, accessErr := e.ensureWorkspaceAccess(t.Context(), call, func(req protocol.ConfirmRequest) protocol.ConfirmReply {
				called = true
				raw, err := json.Marshal(req.Approval)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]any
				if err := json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				target, err := workspace.Resolve(tc.target)
				if err != nil {
					t.Fatal(err)
				}
				if fields["workspace"] != target || fields["workspace_target"] != tc.kind {
					t.Fatalf("approval for %s: %s", tc.request, raw)
				}
				return protocol.AllowOnce()
			})
			if !called || accessErr != nil {
				t.Fatalf("called=%v error=%v", called, accessErr)
			}
		})
	}
}

func TestWriteGrantDoesNotReserveAuthorizedDirectory(t *testing.T) {
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("full=%t", full), func(t *testing.T) {
			e := newPermTestExecutor(t)
			primary, extra := t.TempDir(), t.TempDir()
			state := filepath.Join(t.TempDir(), "session", "background.json")
			e.SetProjectStore(primary)
			e.workspace.Configure(primary, nil)
			e.SetFullAccess(full)
			hold := func(root string) *filelock.WorkspaceLease {
				t.Helper()
				l, err := filelock.WorkspaceWriter(state, root)
				if err != nil {
					t.Fatal(err)
				}
				return l
			}
			turn := hold(primary)
			defer turn.Close()
			other := hold(extra)
			defer other.Close()
			path := filepath.Join(extra, "notes.txt")
			call := core.ToolCallItem{Name: "write", Args: map[string]any{"path": path}}
			approve := func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowRemembered() }
			if _, err := e.ensureWorkspaceAccess(turn.Context(t.Context()), call, approve); err != nil {
				t.Fatal(err)
			}
			other.Close()
			hold(extra).Close()
		})
	}
}

func TestTaskRetriesCheckpointAfterWorkspaceApprovalIsSaved(t *testing.T) {
	e := newPermTestExecutor(t)
	primary, extra := t.TempDir(), t.TempDir()
	e.SetProjectStore(primary)
	e.workspace.Configure(primary, nil)
	checkpoints := 0
	e.workspace.BindAdditionalGrants(func(string) error {
		checkpoints++
		if checkpoints == 1 {
			return errors.New("checkpoint is not writable")
		}
		return nil
	})
	call := core.ToolCallItem{Name: "write", Args: map[string]any{"path": filepath.Join(extra, "report.txt")}}
	_, accessErr := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowRemembered() })
	if accessErr == nil || !strings.Contains(accessErr.Error(), "project workspace approval was saved") || !strings.Contains(accessErr.Error(), "checkpoint is not writable") {
		t.Fatalf("partial approval: %v", accessErr)
	}
	if _, _, allowed, err := e.workspace.CheckWrite(call.Args["path"].(string)); err != nil || allowed {
		t.Fatalf("failed checkpoint published access: allowed=%t, err=%v", allowed, err)
	}
	if _, accessErr = e.ensureWorkspaceAccess(t.Context(), call, nil); accessErr != nil || checkpoints != 2 {
		t.Fatalf("retry with saved approval: checkpoints=%d, %v", checkpoints, accessErr)
	}
	e.workspace.SetSession("next")
	if _, _, allowed, err := e.workspace.CheckWrite(call.Args["path"].(string)); err != nil || !allowed {
		t.Fatalf("retried project grant was only session-scoped: %v, %v", allowed, err)
	}
}

func TestTaskRetryRequiresStillRememberedWorkspaceApproval(t *testing.T) {
	e := newPermTestExecutor(t)
	primary, extra := t.TempDir(), t.TempDir()
	e.SetProjectStore(primary)
	e.workspace.Configure(primary, nil)
	e.workspace.BindAdditionalGrants(func(string) error { return errors.New("checkpoint unavailable") })
	call := core.ToolCallItem{Name: "read", Args: map[string]any{"path": filepath.Join(extra, "report.txt")}}
	if _, accessErr := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowRemembered() }); accessErr == nil || !strings.Contains(accessErr.Error(), "was saved") {
		t.Fatalf("expected a pending task binding: %v", accessErr)
	}
	if err := os.Remove(e.permStore.Path()); err != nil {
		t.Fatal(err)
	}
	e.workspace.BindAdditionalGrants(func(string) error { return nil })
	if _, accessErr := e.ensureWorkspaceAccess(t.Context(), call, nil); accessErr == nil || !strings.Contains(accessErr.Error(), "workspace access required") {
		t.Fatalf("retry after revocation: %v", accessErr)
	}
}

func TestWorktreeRememberWritesOnlyToDisplayedCheckout(t *testing.T) {
	project, checkout, extra := t.TempDir(), t.TempDir(), t.TempDir()
	parent := newPermTestExecutor(t)
	parent.SetProjectStore(project)
	child := newTestExecutor(fakeRegistry{"network-test": &permissionTool{fakeTool: fakeTool{name: "network-test"}}})
	parent.SetPermissionPolicy(permission.PermissionsDecl{Allow: []string{"network-test"}}, project, t.TempDir())
	parent.ChildPermissions()(child)
	child.workspace.Configure(checkout, nil)
	child.SetWorkspace(checkout, t.TempDir())
	var prompts []string
	child.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
		if !req.Approval.CanRemember() || req.Approval.RememberWorkspace != checkout {
			t.Fatalf("wrong approval scope: %+v", req.Approval)
		}
		prompts = append(prompts, req.ToolName)
		return protocol.AllowRemembered()
	})
	path := filepath.Join(extra, "report.txt")
	if _, accessErr := child.ensureFilePathAccess(t.Context(), "write", "write-report", path, workspace.AccessReadWrite, child.ConfirmFn()); accessErr != nil {
		t.Fatal(accessErr)
	}
	call := core.ToolCallItem{ID: "network", Name: "network-test"}
	for range 2 {
		if res := child.ExecuteBatch(t.Context(), []core.ToolCallItem{call})[0]; res.Error != "" {
			t.Fatal(res.Error)
		}
	}
	if len(prompts) != 2 || prompts[0] != "workspace" || prompts[1] != call.Name {
		t.Fatalf("unexpected prompts: %v", prompts)
	}
	for _, dir := range []string{checkout, project, t.TempDir()} {
		store := permission.NewStore(dir)
		decision := store.Decide(call.Name, core.PermissionRequest{Capabilities: []string{core.CapNetOutbound}})
		roots, err := store.WorkspaceRoots()
		if err != nil || decision.Err != nil || decision.Allow != (dir == checkout) || (len(roots) == 1) != (dir == checkout) {
			t.Fatalf("grants in %s: %+v, %+v, %v", dir, decision, roots, err)
		}
	}
}

func TestCancelledWorkspaceApprovalDoesNotGrantAccess(t *testing.T) {
	for name, reply := range map[string]protocol.ConfirmReply{"once": protocol.AllowOnce(), "remember": protocol.AllowRemembered()} {
		t.Run(name, func(t *testing.T) {
			e := newPermTestExecutor(t)
			root, extra := t.TempDir(), t.TempDir()
			e.SetProjectStore(root)
			e.SetPermissionPolicy(permission.PermissionsDecl{Allow: []string{"write"}}, root, root)
			e.workspace.Configure(root, nil)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
				if req.ToolName != "workspace" || !req.Approval.CanRemember() {
					t.Fatalf("unexpected approval: %+v", req)
				}
				cancel()
				return reply
			})
			path := filepath.Join(extra, "file.txt")
			result := e.ExecuteBatch(ctx, []core.ToolCallItem{{ID: "late", Name: "write", Args: map[string]any{"path": path, "content": "unused"}}})[0]
			if result.NonExecution.Outcome != "cancelled" || result.NonExecution.Stage != "workspace" || len(result.Evidence.Executions) != 0 {
				t.Errorf("unexpected result: %+v", result)
			}
			if _, _, allowed, err := e.workspace.CheckWrite(path); err != nil || allowed {
				t.Errorf("session grant after cancellation: allowed=%t err=%v", allowed, err)
			}
			if saved, err := permission.NewStore(root).WorkspaceRoots(); err != nil || len(saved) != 0 {
				t.Errorf("persisted grant after cancellation: %v, %v", saved, err)
			}
		})
	}
}

func TestFilePolicyPathsKeepCallerArguments(t *testing.T) {
	e := newPermTestExecutor(t)
	root := t.TempDir()
	e.workspace.Configure(root, nil)
	args := map[string]any{"old": "path:a", "new": "path:b", "path": "display"}
	for _, checked := range []map[string]any{
		e.normalizeFilePolicyPath(core.ToolCallItem{Name: "diff", Args: args}).Args,
		e.lexicalPreviewArgs(e.permissionSnapshot(), "diff", args),
	} {
		if checked["old"] != "path:"+filepath.Join(root, "a") || checked["new"] != "path:"+filepath.Join(root, "b") || checked["path"] != "display" {
			t.Fatalf("diff paths: %v", checked)
		}
	}
	if args["old"] != "path:a" || args["new"] != "path:b" {
		t.Fatalf("caller arguments changed: %v", args)
	}
	for _, name := range []string{"glob", "grep"} {
		if got := e.normalizeFilePolicyPath(core.ToolCallItem{Name: name}).Args["path"]; got != root {
			t.Fatalf("%s default path: %v", name, got)
		}
		if got := e.lexicalPreviewArgs(e.permissionSnapshot(), name, nil)["path"]; got != root {
			t.Fatalf("%s preview default path: %v", name, got)
		}
	}
}
