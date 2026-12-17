package executor

import (
	"context"
	"testing"

	"nekocode/protocol"
	tools "nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/permission"
)

// escFixture wires a minimal executor for direct escalation tests and counts
// confirm-dialog invocations.
func escFixture(t *testing.T) (*Executor, *int) {
	t.Helper()
	e := newTestExecutor(fakeRegistry{})
	e.workspace.Configure("/repo", nil)
	e.SetPermissionPolicy(permission.PermissionsDecl{}, "/repo", "/home/user")
	e.SetPermissionMode(permission.ModeAuto)
	confirmCalls := 0
	e.SetConfirmFn(func(protocol.ConfirmRequest) protocol.ConfirmReply {
		confirmCalls++
		return protocol.Deny()
	})
	return e, &confirmCalls
}

// permErrFor builds the error a privileged tool returns when the sandbox
// cannot satisfy it.
func permErrFor() error {
	return core.RequiredPermissionError{Request: core.PermissionRequest{
		Reason:       "test needs write outside workspace",
		Capabilities: []string{core.CapFsWritePath},
	}}
}

// privilegedOK is a PrivilegedFunc that succeeds when invoked.
func privilegedOK(context.Context, map[string]any, core.PermissionRequest) (core.ToolOutput, error) {
	return core.ToolOutput{Text: "escalated-ok"}, nil
}

func TestJevSafeEscalationSkipsDialog(t *testing.T) {
	e, confirmCalls := escFixture(t)
	tc := core.ToolCallItem{ID: "1", Name: "shell", Args: map[string]any{"command": "echo hi"}}

	out, failure := e.tryPermissionEscalation(
		context.Background(), &callRecord{call: tc}, privilegedOK, permErrFor(),
		e.ConfirmFn(), escalationApproval{jevSafe: true})
	if failure != nil {
		t.Fatalf("jev-safe escalation should succeed, failure=%v", failure)
	}
	if out.Text != "escalated-ok" {
		t.Fatalf("out = %q", out.Text)
	}
	if *confirmCalls != 0 {
		t.Fatalf("confirm dialog must not fire for a jev-safe grant, got %d calls", *confirmCalls)
	}
}

func TestJevVerdictMissingStillPrompts(t *testing.T) {
	e, confirmCalls := escFixture(t)
	tc := core.ToolCallItem{ID: "1", Name: "shell", Args: map[string]any{"command": "echo hi"}}

	_, failure := e.tryPermissionEscalation(
		context.Background(), &callRecord{call: tc}, privilegedOK, permErrFor(),
		e.ConfirmFn(), escalationApproval{})
	if failure == nil {
		t.Fatal("without a jev verdict the escalation must go through the dialog")
	}
	if failure.reason != failUserDenied {
		t.Fatalf("reason = %v, want failUserDenied (fixture denies)", failure.reason)
	}
	if *confirmCalls != 1 {
		t.Fatalf("confirm dialog should fire exactly once, got %d", *confirmCalls)
	}
}

func TestJevSafeGrantsHostExecutionWithoutDialog(t *testing.T) {
	e, confirmCalls := escFixture(t)
	// Host execution (full sandbox removal) follows the same jev-safe fast
	// path: the owner opted into auto mode, and the judge's verdict is about
	// the command itself, not the execution environment. Deny rules and
	// ask-rule hits still keep the dialog mandatory.
	hostErr := core.RequiredPermissionError{Request: core.PermissionRequest{
		Reason:       "test needs host execution",
		Capabilities: []string{core.CapProcessHost},
	}}
	tc := core.ToolCallItem{ID: "1", Name: "shell", Args: map[string]any{"command": "echo hi"}}

	out, failure := e.tryPermissionEscalation(
		context.Background(), &callRecord{call: tc}, privilegedOK, hostErr,
		e.ConfirmFn(), escalationApproval{jevSafe: true})
	if failure != nil {
		t.Fatalf("jev-safe host execution should be granted, failure=%v", failure)
	}
	if out.Text != "escalated-ok" {
		t.Fatalf("out = %q", out.Text)
	}
	if *confirmCalls != 0 {
		t.Fatalf("dialog must not fire for a jev-safe host grant, got %d calls", *confirmCalls)
	}
}

// The fixture must keep the tools import even as assertions evolve.
var _ tools.PrivilegedFunc = privilegedOK
