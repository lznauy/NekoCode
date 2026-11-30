package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/permission"
	"nekocode/bot/extension/tool/runtime/workspace"
	"nekocode/protocol"
	"nekocode/util/filelock"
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
	_, message, ok := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowRemembered() })
	if ok || !strings.Contains(message, "cannot save workspace approval") {
		t.Fatalf("workspace save failure hidden: ok=%t message=%s", ok, message)
	}
	if _, _, allowed, err := e.workspace.CheckWrite(call.Args["path"].(string)); err != nil || allowed {
		t.Fatalf("failed approval left a session grant: allowed=%t err=%v", allowed, err)
	}
	if _, message, ok := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowOnce() }); !ok {
		t.Fatalf("one-time workspace approval should work: %s", message)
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
			_, message, ok := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply {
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
			if ok {
				t.Fatalf("approval survived changed %s: %s", change, message)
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
	if _, _, ok := e.ensureWorkspaceAccess(t.Context(), call, nil); ok {
		t.Fatal("file-only grant authorized output directory")
	}
	if _, message, ok := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowOnce() }); !ok {
		t.Fatal(message)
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
	t.Cleanup(func() { os.Remove(tempFile.Name()) })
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
			_, message, ok := e.ensureWorkspaceAccess(t.Context(), call, func(req protocol.ConfirmRequest) protocol.ConfirmReply {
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
			if !called || !ok {
				t.Fatalf("called=%v ok=%v message=%s", called, ok, message)
			}
		})
	}
}

func TestWriteGrantWaitsForOtherWorkspaceWriter(t *testing.T) {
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
			check := func() (string, bool) {
				_, message, ok := e.ensureWorkspaceAccess(turn.Context(t.Context()), call, approve)
				return message, ok
			}
			if message, ok := check(); ok || !strings.Contains(message, filelock.ErrWorkspaceBusy.Error()) {
				t.Fatalf("expected competing writer, got %t %q", ok, message)
			}
			saved, err := e.permStore.WorkspaceRoots()
			if err != nil {
				t.Fatal(err)
			}
			if _, _, allowed, _ := e.workspace.CheckWrite(path); allowed || len(saved) != 0 {
				t.Fatal("competing workspace grant was installed or saved")
			}
			other.Close()
			if message, ok := check(); !ok {
				t.Fatalf("cannot use newly available workspace: %s", message)
			}
			if next, err := filelock.WorkspaceWriter(state, extra); !errors.Is(err, filelock.ErrWorkspaceBusy) {
				if next != nil {
					next.Close()
				}
				t.Fatalf("turn did not reserve approved root: %v", err)
			}
			turn.Close()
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
	_, msg, ok := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowRemembered() })
	if ok || !strings.Contains(msg, "project workspace approval was saved") || !strings.Contains(msg, "checkpoint is not writable") {
		t.Fatalf("partial approval: %q, ok=%t", msg, ok)
	}
	if _, _, allowed, err := e.workspace.CheckWrite(call.Args["path"].(string)); err != nil || allowed {
		t.Fatalf("failed checkpoint published access: allowed=%t, err=%v", allowed, err)
	}
	if _, msg, ok = e.ensureWorkspaceAccess(t.Context(), call, nil); !ok || checkpoints != 2 {
		t.Fatalf("retry with saved approval: ok=%t, checkpoints=%d, %s", ok, checkpoints, msg)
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
	if _, msg, ok := e.ensureWorkspaceAccess(t.Context(), call, func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowRemembered() }); ok || !strings.Contains(msg, "was saved") {
		t.Fatalf("expected a pending task binding: %v, %q", ok, msg)
	}
	if err := os.Remove(e.permStore.Path()); err != nil {
		t.Fatal(err)
	}
	e.workspace.BindAdditionalGrants(func(string) error { return nil })
	if _, msg, ok := e.ensureWorkspaceAccess(t.Context(), call, nil); ok || !strings.Contains(msg, "workspace access required") {
		t.Fatalf("retry after revocation: %v, %q", ok, msg)
	}
}

func TestWorktreeRememberWritesOnlyToDisplayedCheckout(t *testing.T) {
	project, checkout, extra := t.TempDir(), t.TempDir(), t.TempDir()
	parent := newPermTestExecutor(t)
	parent.SetProjectStore(project)
	child := newTestExecutor(fakeRegistry{"network-test": &permissionTool{fakeTool: fakeTool{name: "network-test"}}})
	parent.SetPermissionPolicy(permission.PermissionsDecl{Allow: []string{"network-test"}}, project, t.TempDir())
	parent.ConfigureChildPermissions(child)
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
	if _, msg, ok := child.ensureFilePathAccess(t.Context(), "write", "write-report", path, workspace.AccessReadWrite, child.ConfirmFn()); !ok {
		t.Fatal(msg)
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
