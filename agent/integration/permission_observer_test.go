package integration_test

import (
	"context"
	"testing"

	"nekocode/agent"
	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/agent/policy/builtin"
	"nekocode/protocol"
	"nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/permission"
	"nekocode/tools/shell"
)

func newShellAgent(t *testing.T) *agent.Agent {
	registry := tools.New()
	gov := policy.New()
	builtin.Register(gov)
	a := agent.New(t.Context(), agent.Config{
		Context: contextmgr.New(contextmgr.Config{SystemPrompt: "test", ContextWindow: 128000}),
		Tools:   registry, Policy: gov,
	})
	registry.Register(&shell.ShellTool{})
	return a
}

func TestMainAgentPermissionObserverIsWired(t *testing.T) {
	a := newShellAgent(t)
	a.Executor().SetPermissionPolicy(permission.PermissionsDecl{Deny: []string{"shell"}}, t.TempDir(), t.TempDir())
	observed := false
	if err := a.Governance().Register(policy.Hook{Name: "observe-denial", Point: policy.PermissionDenied, Run: func(_ context.Context, state policy.State) (*policy.Result, error) {
		observed = state.Facts().ActorID == "main"
		return nil, nil
	}}); err != nil {
		t.Fatal(err)
	}
	result := a.Executor().ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: "call", Name: "shell", Args: map[string]any{"command": "true"}}})[0]
	if result.Error == "" || !observed {
		t.Fatalf("wired=%v result=%+v", observed, result)
	}
}

func TestMainAgentWithoutApprovalHandlerDoesNotReportUserDenial(t *testing.T) {
	a := newShellAgent(t)
	a.Executor().SetPermissionPolicy(permission.PermissionsDecl{Ask: []string{"shell"}}, t.TempDir(), t.TempDir())
	events := 0
	for _, point := range []policy.HookPoint{policy.PermissionRequest, policy.PermissionDenied} {
		if err := a.Governance().Register(policy.Hook{Name: string(point), Point: point, Run: func(context.Context, policy.State) (*policy.Result, error) { events++; return nil, nil }}); err != nil {
			t.Fatal(err)
		}
	}
	if a.ConfirmFn() != nil {
		t.Fatal("missing UI was replaced with denial callback")
	}
	a.Executor().ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: "call", Name: "shell", Args: map[string]any{"command": "fixture"}}})
	if events != 0 {
		t.Fatalf("headless execution fabricated %d approval events", events)
	}
	restore := a.BindInteraction(agent.Interaction{Confirm: func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.Deny() }})
	a.Executor().ExecuteBatch(t.Context(), []core.ToolCallItem{{ID: "call", Name: "shell", Args: map[string]any{"command": "fixture"}}})
	if events != 2 {
		t.Fatalf("real interaction did not emit events: %d", events)
	}
	restore()
	if a.ConfirmFn() != nil {
		t.Fatal("restoring interaction lost missing-handler state")
	}
}
