package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"nekocode/extension"
	"nekocode/extension/mcp"
	"nekocode/extension/roles"
	"nekocode/internal/testutil"
	"nekocode/tools/capability"
	"nekocode/tools/catalog"
	"nekocode/tools/taskbridge"
)

func TestBackgroundToolsUseCapturedExecutorServices(t *testing.T) {
	t.Chdir(t.TempDir())
	service := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
	for _, name := range []string{"lookup", "extra"} {
		service.AddTool(&sdk.Tool{Name: name, InputSchema: json.RawMessage(`{"type":"object"}`)}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{}, nil
		})
	}
	server := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return service }, nil))
	t.Cleanup(server.Close)
	b := newPersistTestBot(t)
	b.ext.SyncConfiguredMCP(map[string]extension.MCPDefinition{"docs": {Config: mcp.ServerConfig{URL: server.URL}, Enabled: true}})
	b.ext.AwaitMCPStartup(t.Context())
	profile, services, err := b.ext.AgentProfileWithMCP(roles.ExecutorID)
	if err != nil {
		t.Fatal(err)
	}
	target := capability.TargetName("docs", "lookup")
	extra := capability.TargetName("docs", "extra")
	if len(services.Identities()) != 2 || !slices.Contains(profile.Tools, extra) {
		t.Fatal("missing discovered services")
	}

	// Old ceilings need not be sorted. The role grants extra but the saved
	// worker does not, and a role name alone cannot invent an MCP method.
	saved := []string{target, "read", capability.ToolName, "mcp__docs__absent"}
	original := slices.Clone(saved)
	for _, tc := range []struct {
		name    string
		spec    taskbridge.TaskSpec
		wantMCP bool
	}{
		{"resume", taskbridge.TaskSpec{ResumeID: "task"}, true},
		{"fork", taskbridge.TaskSpec{ForkID: "task", Isolation: "shared"}, true},
		{"inspect", taskbridge.TaskSpec{ResumeID: "task", Inspect: true}, false},
		{"read only", taskbridge.TaskSpec{ResumeID: "task", ReadOnly: true}, false},
		{"worktree", taskbridge.TaskSpec{ResumeID: "task", Isolation: "worktree"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{})
			defer testutil.Cleanup(t, box.Close)
			p := profile
			p.Tools = append(slices.Clone(profile.Tools), "read", "mcp__docs__absent")
			selected, ro, err := resolveBackgroundTools(&p, tc.spec, saved, box.Registry, services)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"read"}
			var ids []mcp.ToolIdentity
			if tc.wantMCP {
				want = []string{capability.ToolName, target, "read"}
				ids = []mcp.ToolIdentity{{Server: "docs", Tool: "lookup"}}
			}
			if !slices.Equal(p.Tools, want) || !slices.Equal(selected.Identities(), ids) || box.Registry.Has(capability.ToolName) != tc.wantMCP || ro == tc.wantMCP {
				t.Fatalf("tools=%v services=%v readOnly=%v", p.Tools, selected.Identities(), ro)
			}
		})
	}
	if !slices.Equal(saved, original) || len(services.Identities()) != 2 {
		t.Fatal("selection mutated saved authority")
	}
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{})
	defer testutil.Cleanup(t, box.Close)
	_, _, err = resolveBackgroundTools(&profile, taskbridge.TaskSpec{ResumeID: "task", RequiredTools: []string{extra}}, saved, box.Registry, services)
	if err == nil || !strings.Contains(err.Error(), extra) {
		t.Fatalf("missing required tool was not rejected: %v", err)
	}
}
