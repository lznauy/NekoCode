package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/session/checkpoint"
	"nekocode/tools/core"
	"nekocode/tools/permission"
)

type dispatchModeChangeContext struct {
	context.Context
	executor *Executor
	checks   int
}

func (c *dispatchModeChangeContext) Err() error {
	c.checks++
	if c.checks == 2 {
		c.executor.SetPermissionMode(permission.ModeManual)
	}
	return nil
}

func TestModeChangeAtDispatchInvalidatesApproval(t *testing.T) {
	e := newPermTestExecutor(t)
	root := t.TempDir()
	e.workspace.Configure(root, nil)
	e.SetProjectStore(root)
	e.SetPermissionPolicy(permission.PermissionsDecl{Ask: []string{"write"}}, root, root)
	e.SetPermissionMode(permission.ModeFull)
	ctx := &dispatchModeChangeContext{Context: t.Context(), executor: e}
	result := e.executeOne(ctx, core.ToolCallItem{Name: "write", Args: map[string]any{"path": filepath.Join(root, "file"), "content": "unused"}})
	if result.Error != errApprovalContextChanged.Error() || len(result.Evidence.Executions) != 0 {
		t.Fatalf("stale full-mode approval reached dispatch: checks=%d result=%+v", ctx.checks, result)
	}
}

func TestPrivilegedRetryRejectsChangedFileTargetBeforeRemembering(t *testing.T) {
	for _, remember := range []bool{false, true} {
		t.Run(map[bool]string{false: "once", true: "remember"}[remember], func(t *testing.T) {
			root := t.TempDir()
			public, private := filepath.Join(root, "public"), filepath.Join(root, "private")
			for _, dir := range []string{public, private} {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			probe := filepath.Join(root, "probe")
			if err := os.Symlink(private, probe); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if err := os.Remove(probe); err != nil {
				t.Fatal(err)
			}
			req := core.PermissionRequest{Capabilities: []string{core.CapNetOutbound}, Scope: "project"}
			tool := &permissionTool{fakeTool: fakeTool{name: "write", mode: core.ModeSequential}, req: req}
			e := newTestExecutor(fakeRegistry{"write": tool})
			e.workspace.Configure(root, nil)
			e.SetProjectStore(root)
			e.SetPermissionPolicy(permission.PermissionsDecl{Deny: []string{"write(/private/**)"}}, root, root)
			confirmed := false
			e.SetConfirmFn(func(protocol.ConfirmRequest) protocol.ConfirmReply {
				confirmed = true
				if err := os.Rename(public, public+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(private, public); err != nil {
					t.Fatal(err)
				}
				if remember {
					return protocol.AllowRemembered()
				}
				return protocol.AllowOnce()
			})
			result := e.ExecuteBatch(t.Context(), []core.ToolCallItem{{Name: "write", Args: map[string]any{"path": filepath.Join(public, "file"), "content": "unused"}}})[0]
			if !confirmed || tool.privilegedCalls != 0 || !strings.Contains(result.Error, "file target changed") || len(result.Evidence.Executions) != 1 {
				t.Errorf("changed target reached privileged dispatch: confirmed=%t calls=%d result=%+v", confirmed, tool.privilegedCalls, result)
			}
			if decision := e.permStore.Decide("write", req); decision.Err != nil || decision.Allow {
				t.Errorf("changed target left an authorization behind: %+v", decision)
			}
		})
	}
}

func TestCancellationDuringEscalationPreservesOnlyFirstReceipt(t *testing.T) {
	for _, reply := range []protocol.ConfirmReply{protocol.AllowOnce(), protocol.AllowRemembered()} {
		root := t.TempDir()
		req := core.PermissionRequest{Capabilities: []string{core.CapNetOutbound}, Scope: "project", Details: map[string]any{"workspace": root}}
		tool := &permissionTool{fakeTool: fakeTool{name: "shell", mode: core.ModeSequential}, req: req}
		e := newTestExecutor(fakeRegistry{"shell": tool})
		e.SetProjectStore(root)
		e.SetPermissionPolicy(permission.PermissionsDecl{Allow: []string{"shell(*)"}}, root, root)
		ctx, cancel := context.WithCancel(t.Context())
		e.SetConfirmFn(func(protocol.ConfirmRequest) protocol.ConfirmReply {
			cancel()
			return reply
		})
		result := e.ExecuteBatch(ctx, []core.ToolCallItem{{ID: "retry", Name: "shell", Args: map[string]any{"command": "echo check"}}})[0]
		cancel()
		receipts := result.Evidence.Executions
		if tool.privilegedCalls != 0 || len(receipts) != 1 || receipts[0].Status != "blocked" || result.NonExecution.Stage != "" {
			t.Errorf("remember=%t retries=%d receipts=%d stage=%q", reply.Remember, tool.privilegedCalls, len(receipts), result.NonExecution.Stage)
		}
		if !errors.Is(result.Cause, context.Canceled) || !strings.Contains(result.Error, context.Canceled.Error()) {
			t.Errorf("cancellation lost: error=%q cause=%v", result.Error, result.Cause)
		}
		if d := e.permStore.Decide("shell", req); d.Err != nil || d.Allow {
			t.Errorf("cancelled approval left a grant: %+v", d)
		}
	}
}

func TestCancelledCommandApprovalDoesNotSaveRule(t *testing.T) {
	e := newPermTestExecutor(t)
	root := t.TempDir()
	e.SetProjectStore(root)
	e.SetPermissionPolicy(permission.PermissionsDecl{}, root, root)
	e.workspace.Configure(root, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
		if len(req.Approval.RememberRules) == 0 {
			t.Fatal("approval did not offer a persistent rule")
		}
		cancel()
		return protocol.AllowRemembered()
	})
	result := e.ExecuteBatch(ctx, []core.ToolCallItem{{ID: "late", Name: "shell", Args: map[string]any{"command": "curl https://a.test"}}})[0]
	if result.NonExecution.Outcome != "cancelled" || len(result.Evidence.Executions) != 0 {
		t.Fatalf("unexpected execution: %+v", result)
	}
	if rules, err := permission.NewStore(root).RememberedRules(); err != nil || len(rules) != 0 {
		t.Fatalf("cancelled approval persisted rules: %+v, %v", rules, err)
	}
}

func TestModeChangeDuringFileLockStopsBeforeCheckpoint(t *testing.T) {
	e := newPermTestExecutor(t)
	root := t.TempDir()
	e.workspace.Configure(root, nil)
	e.SetProjectStore(root)
	e.SetPermissionPolicy(permission.PermissionsDecl{Ask: []string{"write"}}, root, root)
	e.SetPermissionMode(permission.ModeFull)
	cp := checkpoint.New(t.TempDir())
	testutil.Check(t, cp.Activate("session", nil, 0))
	if _, err := cp.BeginMessage("session", "write"); err != nil {
		t.Fatal(err)
	}
	e.ExecutionState().Checkpoints = cp
	// A directory makes Capture fail visibly if it runs under stale authority.
	path := filepath.Join(root, "directory")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	ctx := &dispatchModeChangeContext{Context: t.Context(), executor: e}
	result := e.executeOne(ctx, core.ToolCallItem{Name: "write", Args: map[string]any{"path": path, "content": "unused"}})
	if result.Error != errApprovalContextChanged.Error() || result.NonExecution.Stage != "checkpoint" || len(result.Evidence.Executions) != 0 {
		t.Fatalf("stale approval reached checkpoint capture: checks=%d stage=%s error=%s", ctx.checks, result.NonExecution.Stage, result.Error)
	}
}
