package executor

import (
	"context"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nekocode/extension/mcp"
	"nekocode/protocol"
	"nekocode/tools"
	"nekocode/tools/capability"
	"nekocode/tools/core"
	"nekocode/tools/permission"
)

func capabilityCall(server, tool string, args map[string]any) core.ToolCallItem {
	return core.ToolCallItem{
		ID:   "1",
		Name: "capability",
		Args: map[string]any{"action": "call", "server": server, "tool": tool, "args": args},
	}
}

// A deny rule written for the real MCP tool (mcp__fs__read_file) must block the
// call even when the model invokes it through the capability proxy.
func TestCapabilityPermissionDenyUsesEffectiveTool(t *testing.T) {
	r := tools.New()
	r.RegisterWithOptions(capability.New(mcp.New()), tools.RegistrationOptions{ResolveTarget: capability.ResolveTarget})
	e := NewExecutor(r)
	e.SetPermissionPolicy(permission.PermissionsDecl{Deny: []string{"mcp__fs__read_file"}}, "/repo", "/home/user")

	got := e.ExecuteBatch(context.Background(), []core.ToolCallItem{capabilityCall("fs", "read_file", nil)})[0]
	if !strings.Contains(got.Error, "denied") {
		t.Fatalf("deny rule did not block capability call: %+v", got)
	}
}

// An ask rule for the real tool prompts with the effective tool name (not
// the proxy name), so the user sees what actually runs.
func TestCapabilityPermissionAskShowsEffectiveTool(t *testing.T) {
	r := tools.New()
	r.RegisterWithOptions(capability.New(mcp.New()), tools.RegistrationOptions{ResolveTarget: capability.ResolveTarget})
	e := NewExecutor(r)
	e.SetPermissionPolicy(permission.PermissionsDecl{Ask: []string{"mcp__fs__read_file"}}, "/repo", "/home/user")

	var promptedTool string
	e.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
		promptedTool = req.ToolName
		return protocol.ConfirmReply{Allowed: false}
	})
	got := e.ExecuteBatch(context.Background(), []core.ToolCallItem{capabilityCall("fs", "read_file", nil)})[0]
	if got.Error == "" {
		t.Fatalf("ask rule should require confirmation: %+v", got)
	}
	if promptedTool != "mcp__fs__read_file" {
		t.Fatalf("confirm prompt showed %q, want the effective tool mcp__fs__read_file", promptedTool)
	}
}

func TestCapabilityPermissionAllowUsesEffectiveTool(t *testing.T) {
	r := tools.New()
	r.RegisterWithOptions(&permissionProxyTool{}, tools.RegistrationOptions{ResolveTarget: capability.ResolveTarget})
	e := NewExecutor(r)
	e.SetPermissionPolicy(permission.PermissionsDecl{
		Allow: []string{"mcp__fs__read_file"},
		Ask:   []string{"capability"},
	}, "/repo", "/home/user")
	e.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
		t.Fatalf("effective allow unexpectedly prompted as %q", req.ToolName)
		return protocol.Deny()
	})

	got := e.ExecuteBatch(context.Background(), []core.ToolCallItem{capabilityCall("fs", "read_file", nil)})[0]
	if got.Error != "" || !strings.Contains(got.Output, "called") {
		t.Fatalf("effective allow did not run delegated call: %+v", got)
	}
}

func TestRememberMCPMethodRestoresTheExactTarget(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	reg := tools.New()
	reg.RegisterWithOptions(&permissionProxyTool{}, tools.RegistrationOptions{ResolveTarget: capability.ResolveTarget})
	open := func() *Executor {
		e := NewExecutor(reg)
		e.SetProjectStore(root)
		e.SetPermissionPolicy(permission.PermissionsDecl{}, root, root)
		return e
	}
	for _, method := range []string{"_Lookup.v2", "Search*"} {
		t.Run(method, func(t *testing.T) {
			const server = "project/Docs (Team)"
			name := capability.TargetName(server, method)
			call := capabilityCall(server, method, nil)
			e := open()
			var prompts int
			e.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
				prompts++
				if req.ToolName != name || req.Approval == nil || !req.Approval.CanRemember() {
					t.Errorf("incorrect approval for %q: %+v", name, req)
				}
				return protocol.AllowRemembered()
			})
			if got := e.ExecuteBatch(t.Context(), []core.ToolCallItem{call})[0]; got.Error != "" || prompts != 1 {
				t.Fatalf("approval did not execute: %+v, prompts %d", got, prompts)
			}
			reopened := open()
			reopened.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
				t.Errorf("remembered target prompted again as %s", req.ToolName)
				return protocol.Deny()
			})
			if got := reopened.ExecuteBatch(t.Context(), []core.ToolCallItem{call})[0]; got.Error != "" {
				t.Fatalf("reopened executor lost %q: %+v", name, got)
			}
			engine, _, _ := reopened.permissionEngine()
			for _, other := range []string{strings.ToLower(name), strings.TrimSuffix(name, "*") + "More"} {
				if got := engine.EvaluateContext(t.Context(), other, map[string]any{"tool": other}, permission.EffectAsk); got.Effect != permission.EffectAsk {
					t.Errorf("stored rule for %q matched distinct name %q", name, other)
				}
			}
		})
	}
}

func TestRememberMCPTargetKeepsSourceOnReopen(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const server, method = "project/Docs", "Search*"
	for _, tc := range []struct {
		label, name     string
		selected, other tools.TargetResolver
	}{
		{"role", "mcp__project/Docs__Search*", capability.ResolveRoleTarget, capability.ResolveTarget},
		{"literal", "mcp__project%2FDocs__Search*", capability.ResolveTarget, capability.ResolveRoleTarget},
	} {
		t.Run(tc.label, func(t *testing.T) {
			root := t.TempDir()
			run := func(resolver tools.TargetResolver, remember bool, wantPrompt bool) {
				t.Helper()
				r := tools.New()
				r.RegisterWithOptions(&permissionProxyTool{}, tools.RegistrationOptions{ResolveTarget: resolver})
				e := NewExecutor(r)
				e.SetProjectStore(root)
				e.SetPermissionPolicy(permission.PermissionsDecl{}, root, root)
				prompted := false
				e.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
					prompted = true
					if remember {
						if req.ToolName != tc.name || req.Approval == nil || !req.Approval.CanRemember() {
							t.Errorf("wrong approval target: %+v", req)
						}
						return protocol.AllowRemembered()
					}
					return protocol.Deny()
				})
				result := e.ExecuteBatch(t.Context(), []core.ToolCallItem{capabilityCall(server, method, nil)})[0]
				if prompted != wantPrompt || (result.Error == "") != (remember || !wantPrompt) {
					t.Fatalf("remember=%v, prompted=%v, result=%+v", remember, prompted, result)
				}
			}
			run(tc.selected, true, true)
			run(tc.other, false, true)
			run(tc.selected, false, false)
		})
	}
}

func TestCapabilityDefaultsToAskForUnknownRemoteTool(t *testing.T) {
	r := tools.New()
	r.RegisterWithOptions(capability.New(mcp.New()), tools.RegistrationOptions{ResolveTarget: capability.ResolveTarget})
	e := NewExecutor(r)

	var promptedTool string
	e.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
		promptedTool = req.ToolName
		return protocol.ConfirmReply{Allowed: false}
	})
	got := e.ExecuteBatch(context.Background(), []core.ToolCallItem{capabilityCall("github", "delete_repository", nil)})[0]
	if got.Error == "" {
		t.Fatalf("unknown remote capability ran without confirmation: %+v", got)
	}
	if promptedTool != "mcp__github__delete_repository" {
		t.Fatalf("prompted tool = %q, want effective remote target", promptedTool)
	}
}

type permissionProxyTool struct{}

func (p *permissionProxyTool) BindCall(map[string]any) (core.Tool, string) {
	return p, strings.Repeat("a", 64)
}

func (*permissionProxyTool) Name() string                 { return capability.ToolName }
func (*permissionProxyTool) Description() string          { return "permission proxy test" }
func (*permissionProxyTool) Parameters() []core.Parameter { return nil }
func (*permissionProxyTool) ExecutionMode(map[string]any) core.ExecutionMode {
	return core.ModeSequential
}
func (*permissionProxyTool) Execute(context.Context, map[string]any) (core.ToolOutput, error) {
	return core.ToolOutput{Text: "called"}, nil
}

func TestRoleCeilingAppliesToEffectiveTargetInFullAccess(t *testing.T) {
	r := tools.New()
	r.RegisterWithOptions(&permissionProxyTool{}, tools.RegistrationOptions{ResolveTarget: capability.ResolveTarget})
	e := NewExecutor(r)
	e.RestrictToRole([]string{"capability", "mcp__fs__read_file"})
	e.SetPermissionMode(permission.ModeFull)
	for _, name := range []string{"write_file", "read_file"} {
		call := capabilityCall("fs", name, map[string]any{})
		call.EffectiveName = "mcp__fs__read_file"
		result := e.ExecuteBatch(t.Context(), []core.ToolCallItem{call})[0]
		if name == "write_file" && !strings.Contains(result.Error, "disabled by the active role") {
			t.Fatalf("unexpected dispatch: %+v", result)
		}
		if name == "read_file" && result.Error != "" {
			t.Fatal(result.Error)
		}
	}
}

func TestRememberedMCPMethodFollowsApprovedDefinition(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project := t.TempDir()
	start := func() (*httptest.Server, *sdk.Server) {
		server := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
		endpoint := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
		t.Cleanup(endpoint.Close)
		return endpoint, server
	}
	method := func(server *sdk.Server, kind string) {
		server.AddTool(&sdk.Tool{Name: "lookup", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": kind}}}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "found"}}}, nil
		})
	}
	first, a := start()
	second, b := start()
	method(a, "string")
	method(b, "string")
	run := func(url string, remember, wantPrompt bool) {
		t.Helper()
		m := mcp.NewRoleManager()
		defer m.Close()
		if err := m.Replace(t.Context(), nil, []mcp.Registration{{ID: "project/docs", Name: "project/docs", Config: mcp.ServerConfig{URL: url}, Methods: []string{"lookup"}}}); err != nil {
			t.Fatal(err)
		}
		reg := tools.New()
		reg.RegisterWithOptions(capability.New(m.CaptureTools()), tools.RegistrationOptions{ResolveTarget: capability.ResolveRoleTarget})
		e := NewExecutor(reg)
		e.SetProjectStore(project)
		e.SetPermissionPolicy(permission.PermissionsDecl{}, project, project)
		prompted := false
		e.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
			prompted = true
			if !req.Approval.CanRemember() {
				t.Fatal("known implementation must allow remembering")
			}
			if remember {
				return protocol.AllowRemembered()
			}
			return protocol.Deny()
		})
		result := e.ExecuteBatch(t.Context(), []core.ToolCallItem{capabilityCall("project/docs", "lookup", nil)})[0]
		if prompted != wantPrompt || (result.Error == "") != (!wantPrompt || remember) {
			t.Fatalf("remember=%t prompted=%t want=%t result=%+v", remember, prompted, wantPrompt, result)
		}
	}
	run(first.URL, true, true)
	run(first.URL, false, false)
	run(second.URL, false, true)
	run(second.URL, true, true)
	run(second.URL, false, false)
	method(a, "number")
	run(first.URL, false, true)

	// The ordinary capability proxy has a live Manager. Replacing its endpoint
	// while the prompt is open must not redirect an allowed invocation.
	m := mcp.New()
	defer m.Close()
	if err := m.Replace(t.Context(), []string{"docs"}, []mcp.Registration{{ID: "docs", Name: "docs", Config: mcp.ServerConfig{URL: first.URL}}}); err != nil {
		t.Fatal(err)
	}
	reg := tools.New()
	reg.RegisterWithOptions(capability.New(m), tools.RegistrationOptions{ResolveTarget: capability.ResolveTarget})
	e := NewExecutor(reg)
	e.SetProjectStore(project)
	e.SetPermissionPolicy(permission.PermissionsDecl{}, project, project)
	e.SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
		if err := m.Replace(t.Context(), []string{"docs"}, []mcp.Registration{{ID: "docs", Name: "docs", Config: mcp.ServerConfig{URL: second.URL}}}); err != nil {
			t.Fatal(err)
		}
		return protocol.AllowOnce()
	})
	if result := e.ExecuteBatch(t.Context(), []core.ToolCallItem{capabilityCall("docs", "lookup", nil)})[0]; !strings.Contains(result.Error, "binding changed") {
		t.Fatalf("replacement accepted an in-flight approval: %+v", result)
	}

}

func TestMCPNameOnlyApprovalIsInertOnUpgrade(t *testing.T) {
	project := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	const toolName = "mcp__docs__lookup"
	store := permission.NewStore(project)
	if err := store.RememberRule(permission.Rule{Tool: toolName, Specifier: "=" + toolName, Effect: permission.EffectAllow}); err != nil {
		t.Fatal(err)
	}
	e := newPermTestExecutor(t)
	e.SetProjectStore(project)
	e.SetPermissionPolicy(permission.PermissionsDecl{}, project, project)
	call := core.ToolCallItem{Name: "capability", EffectiveName: toolName}
	for _, binding := range []string{"", strings.Repeat("a", 64)} {
		d := e.evaluatePermission(context.WithValue(t.Context(), mcpBindingKey{}, binding), call, nil)
		if !d.prompt || d.block {
			t.Fatalf("name-only approval survived: %+v", d)
		}
		reply := e.promptConfirm(call, func(req protocol.ConfirmRequest) protocol.ConfirmReply {
			if req.Approval.CanRemember() != (binding != "") {
				t.Fatal("incorrect remember scope")
			}
			return protocol.AllowOnce()
		}, nil, d)
		if !reply.Allowed {
			t.Fatal("one-time approval refused")
		}
	}
}
