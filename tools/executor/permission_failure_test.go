package executor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/permission"
)

func TestCorruptCapabilityStoreFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		mode                           permission.Mode
		preapproved, remember, jevSafe bool
	}{
		{name: "manual", mode: permission.ModeManual},
		{name: "full", mode: permission.ModeFull},
		{name: "auto", mode: permission.ModeAuto, jevSafe: true},
		{name: "preapproved once", mode: permission.ModeManual, preapproved: true},
		{name: "preapproved remembered", mode: permission.ModeManual, preapproved: true, remember: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPermTestExecutor(t)
			root := t.TempDir()
			e.SetProjectStore(root)
			e.SetPermissionMode(tc.mode)
			req := core.PermissionRequest{Capabilities: []string{core.CapProcessHost}}
			path := e.permStore.Path()
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(map[string]any{"version": 3, "projects": map[string]any{root: map[string]any{"capability_grants": []permission.Grant{{Effect: "deny", Tool: "shell", Capabilities: req.Capabilities, Workspace: root}}}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			tool := &permissionTool{}
			confirmed := false
			confirm := func(protocol.ConfirmRequest) protocol.ConfirmReply {
				confirmed = true
				return protocol.AllowRemembered()
			}
			policy := e.permissionSnapshot()
			approved := escalationApproval{remember: tc.remember, policy: &policy, jevSafe: tc.jevSafe}
			if tc.preapproved {
				approved.predicted = &req
			}
			_, failure := e.tryPermissionEscalation(t.Context(), &callRecord{call: core.ToolCallItem{Name: "shell"}}, tool.ExecuteWithPermission, testPermissionError{req: req}, confirm, approved)
			if failure == nil || tool.privilegedCalls != 0 || confirmed || failure.reason != failDeniedByRule {
				t.Fatalf("baseline deny was ineffective: failure=%v calls=%d confirmed=%v", failure, tool.privilegedCalls, confirmed)
			}
			if err := os.WriteFile(path, []byte("broken JSON"), 0600); err != nil {
				t.Fatal(err)
			}
			_, failure = e.tryPermissionEscalation(t.Context(), &callRecord{call: core.ToolCallItem{Name: "shell"}}, tool.ExecuteWithPermission, testPermissionError{req: req}, confirm, approved)
			if failure == nil || tool.privilegedCalls != 0 || confirmed || failure.reason != failPermissionStore || failure.cause == nil {
				t.Fatalf("corrupt policy must fail before approval or dispatch: failure=%v calls=%d confirmed=%v", failure, tool.privilegedCalls, confirmed)
			}
		})
	}
}

func TestInheritedModeEpochInvalidatesApproval(t *testing.T) {
	root, child, grandchild := newPermTestExecutor(t), newPermTestExecutor(t), newPermTestExecutor(t)
	root.SetPermissionMode(permission.ModeAuto)
	root.ChildPermissions()(child)
	child.ChildPermissions()(grandchild)
	executors := []*Executor{root, child, grandchild}
	snapshots := make([]permissionSnapshot, len(executors))
	for i, e := range executors {
		snapshots[i] = e.permissionSnapshot()
	}
	root.SetPermissionMode(permission.ModeManual)
	root.SetPermissionMode(permission.ModeAuto)
	for i, e := range executors {
		if snapshots[i].current(e) {
			t.Errorf("executor %d retained approval across mode ABA", i)
		}
		if err := e.rememberApprovedRules(snapshots[i], nil); err == nil {
			t.Errorf("executor %d committed stale approval", i)
		}
	}
}

func TestPermissionSourceSwitchSeparatesSessionApprovals(t *testing.T) {
	first, second := new(PermissionSource), new(PermissionSource)
	first.SetMode(permission.ModeAuto)
	second.SetMode(permission.ModeAuto)
	root, worker := newPermTestExecutor(t), newPermTestExecutor(t)
	root.BindPermissionSource(first)
	inherit := root.ChildPermissions()
	inherit(worker)
	foreground, background := root.permissionSnapshot(), worker.permissionSnapshot()
	root.BindPermissionSource(first)
	if !foreground.current(root) {
		t.Fatal("rebinding the current session invalidated a pending approval")
	}
	root.BindPermissionSource(second)
	if foreground.current(root) || root.rememberApprovedRules(foreground, nil) == nil {
		t.Fatal("an approval crossed sessions with identical mode and epoch")
	}
	root.SetPermissionMode(permission.ModeFull)
	queued := newPermTestExecutor(t)
	inherit(queued)
	if queued.PermissionMode() != permission.ModeAuto {
		t.Fatal("queued task took its mode from the wrong session")
	}
	if second.Mode() != permission.ModeFull || worker.PermissionMode() != permission.ModeAuto || !background.current(worker) {
		t.Fatal("another session changed the detached worker's approval")
	}
	first.SetMode(permission.ModeManual)
	if queued.PermissionMode() != permission.ModeManual {
		t.Fatal("queued task missed a revocation in its own session")
	}
	first.SetMode(permission.ModeAuto)
	if background.current(worker) || worker.rememberApprovedRules(background, nil) == nil {
		t.Fatal("worker retained a stale approval after revocation and restoration")
	}
}

func TestNoopModeUpdatesPreserveApproval(t *testing.T) {
	root, child, grandchild := newPermTestExecutor(t), newPermTestExecutor(t), newPermTestExecutor(t)
	root.SetPermissionMode(permission.ModeAuto)
	root.ChildPermissions()(child)
	child.ChildPermissions()(grandchild)
	for _, e := range []*Executor{root, child, grandchild} {
		snapshot := e.permissionSnapshot()
		root.SetPermissionMode(permission.ModeAuto)
		root.SetFullAccess(false)
		if !snapshot.current(e) {
			t.Fatal("no-op mode update invalidated approval")
		}
		if err := e.rememberApprovedRules(snapshot, nil); err != nil {
			t.Fatal(err)
		}
	}
	root.SetFullAccess(true)
	snapshot := grandchild.permissionSnapshot()
	root.SetFullAccess(true)
	if !snapshot.current(grandchild) {
		t.Fatal("no-op full access invalidated delegated approval")
	}
	root.SetFullAccess(false)
	root.SetFullAccess(true)
	if snapshot.current(grandchild) {
		t.Fatal("full-access ABA retained delegated approval")
	}
}

func TestCheckoutRechecksParentDenialAfterCapabilityPrompt(t *testing.T) {
	root, checkout := t.TempDir(), t.TempDir()
	parent, child := newPermTestExecutor(t), newPermTestExecutor(t)
	parent.SetProjectStore(root)
	parent.ChildPermissions()(child)
	child.SetWorkspace(checkout, t.TempDir())
	req := core.PermissionRequest{Scope: "project", Reason: "network permission", Capabilities: []string{core.CapNetOutbound}}
	tool := &permissionTool{}
	confirm := func(protocol.ConfirmRequest) protocol.ConfirmReply {
		if err := os.MkdirAll(filepath.Dir(parent.permStore.Path()), 0700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(map[string]any{"version": 3, "projects": map[string]any{root: map[string]any{"capability_grants": []permission.Grant{{Effect: "deny", Tool: "shell", Capabilities: req.Capabilities, Workspace: root}}}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(parent.permStore.Path(), data, 0600); err != nil {
			t.Fatal(err)
		}
		return protocol.AllowRemembered()
	}
	_, failure := child.tryPermissionEscalation(t.Context(), &callRecord{call: core.ToolCallItem{Name: "shell"}}, tool.ExecuteWithPermission, testPermissionError{req: req}, confirm, escalationApproval{})
	if failure == nil || failure.reason != failDeniedByRule || tool.privilegedCalls != 0 {
		t.Fatalf("capability accepted after parent denied the request: failure=%v calls=%d", failure, tool.privilegedCalls)
	}
	if d := permission.NewStore(checkout).Decide("shell", req); d.Err != nil || d.Allow {
		t.Fatalf("persisted checkout grant after parent denial: %+v", d)
	}
}
