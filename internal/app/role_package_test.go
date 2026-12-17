package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/extension"
	"nekocode/extension/roles"
	"nekocode/internal/config"
	"nekocode/internal/fs"
	"nekocode/internal/project"
	"nekocode/internal/testutil"
	"nekocode/tools/deliver"
	"nekocode/tools/taskbridge"
)

func writeRoleFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestMCPDefaultAndRoleResolveSameCredentialSource(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	const url = "https://handbook.example/mcp"
	host := &config.Config{MCPServers: map[string]config.MCPServerConfig{"docs": {URL: url, Enabled: true}}}
	proj := &project.Project{Root: root, Servers: map[string]project.Server{"docs": {MCPServerConfig: host.MCPServers["docs"], CWD: root}}}
	host.MCPServers["other"] = config.MCPServerConfig{Enabled: true, Command: "unused", Env: map[string]string{"PRIVATE": "not selected"}}
	proj.Servers["other"] = project.Server{MCPServerConfig: host.MCPServers["other"]}
	profile := roles.Profile{Package: &roles.Package{MCP: []roles.MCPRef{{Use: "project/docs"}, {Use: "user/docs"}}}}
	role, err := roleMCPDefinitions(t.Context(), profile, host.MCPServers, proj, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(role) != 2 {
		t.Fatalf("resolved %d definitions for two declared dependencies", len(role))
	}
	defaultProject := resolveMCPServers(host.MCPServers, proj, root)["docs"].Config
	defaultUser := resolveMCPServers(host.MCPServers, nil, root)["docs"].Config
	if !reflect.DeepEqual(role["project/docs"].Config, defaultProject) || !reflect.DeepEqual(role["user/docs"].Config, defaultUser) {
		t.Fatal("the default manager and a role resolved different credentials for the same source")
	}
	if reflect.DeepEqual(defaultProject, defaultUser) {
		t.Fatal("changing the winning source would retain a connection to the previous account")
	}
}

type roleTestMCP struct {
	url                          string
	requests, posts, methodCalls atomic.Int32
}

func serveRoleTestMCP(t *testing.T) *roleTestMCP {
	t.Helper()
	return serveRoleTestMCPWithOutput(t, "handbook")
}

func serveRoleTestMCPWithOutput(t *testing.T, output string) *roleTestMCP {
	t.Helper()
	fixture := &roleTestMCP{}
	srv := sdk.NewServer(&sdk.Implementation{Name: "manual", Version: "1"}, nil)
	for _, name := range []string{"lookup", "hidden"} {
		srv.AddTool(&sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			fixture.methodCalls.Add(1)
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: output}}}, nil
		})
	}
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.requests.Add(1)
		if r.Method == http.MethodPost {
			fixture.posts.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	fixture.url = server.URL
	return fixture
}

func TestPackagedMainRoleSelectsActualSources(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(root)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages json.RawMessage
			Tools    []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		var names []string
		for _, tool := range req.Tools {
			names = append(names, tool.Function.Name)
		}
		slices.Sort(names)
		if !slices.Equal(names, []string{"capability", "read", "skill"}) || !strings.Contains(string(req.Messages), "Workflow from "+home) || !strings.Contains(string(req.Messages), "user/manual") || strings.Contains(string(req.Messages), "private skill") || strings.Contains(string(req.Messages), "project/manual") {
			t.Errorf("unexpected role request, tools=%v messages=%s", names, req.Messages)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Reviewed.\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer model.Close()
	if err := config.Save(config.Config{Active: "openai/demo", Providers: []config.ProviderConfig{{Name: "openai", APIKey: "test", BaseURL: model.URL + "/v1", Protocol: "openai", Models: []config.ModelDefinition{{Name: "demo", Model: "demo"}}}}}); err != nil {
		t.Fatal(err)
	}
	server := serveRoleTestMCP(t)
	var otherCalls atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { otherCalls.Add(1); w.WriteHeader(503) }))
	defer other.Close()
	mcpConfig := func(url string) string { return fmt.Sprintf(`{"mcpServers":{"manual":{"url":%q}}}`, url) }
	writeRoleFixture(t, config.MCPPath(), mcpConfig(server.url))
	writeRoleFixture(t, filepath.Join(root, ".nekocode", ".mcp.json"), mcpConfig(other.URL))
	for _, base := range []string{root, home} {
		writeRoleFixture(t, filepath.Join(base, ".nekocode", "skills", "review", "SKILL.md"), "---\nname: review\ndescription: Read changes\n---\nWorkflow from "+base)
	}
	roleDir := filepath.Join(root, ".nekocode", "roles", "reader")
	writeRoleFixture(t, filepath.Join(roleDir, "skills", "extra", "SKILL.md"), "---\nname: extra\ndescription: Extra steps\n---\nprivate skill")
	writeRoleFixture(t, filepath.Join(roleDir, "role.yaml"), "schema_version: 2\nid: reader\ninstructions: Selected actor\ntools: [builtin/read]\nskills:\n- {use: user/review, load: always}\n- {use: self/extra}\nmcp:\n- {use: user/manual, tools: [lookup]}\n")
	preview, err := InspectRole(t.Context(), root, "project/reader", "main")
	if err != nil || !strings.Contains(preview, "user/manual") || server.requests.Load() != 0 || otherCalls.Load() != 0 {
		t.Fatalf("preview: %s, %v", preview, err)
	}
	b, err := NewWithRole("project/reader")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	if out, err := b.Run(t.Context(), "Review the changes.", nil, &subagentDemoHost{}); err != nil || out != "Reviewed." {
		t.Fatalf("main role model output %q: %v", out, err)
	}
	if got := b.ToolNames(); !slices.Equal(got, []string{"capability", "read", "skill"}) {
		t.Fatalf("tools %v", got)
	}
	msgs := b.sessions.ctxMgr.BuildRequest(ctxmgr.ModelRequest{})
	raw, _ := json.Marshal(msgs)
	if !strings.Contains(string(raw), "Workflow from "+home) || strings.Contains(string(raw), "Workflow from "+root) || strings.Contains(string(raw), "private skill") || strings.Contains(string(raw), "hidden") {
		t.Fatalf("wrong context: %s", raw)
	}
	for _, m := range msgs {
		if strings.Contains(m.Content, "Workflow from") && m.Role != "user" {
			t.Fatalf("skill promoted to %s", m.Role)
		}
	}
	proxy, _ := b.toolbox.Registry.Get("capability")
	for _, action := range []string{"inspect", "call"} {
		if _, err := proxy.Execute(t.Context(), map[string]any{"action": action, "server": "user/manual", "tool": "hidden"}); err == nil {
			t.Fatalf("hidden %s", action)
		}
	}
	if _, err := proxy.Execute(t.Context(), map[string]any{"action": "call", "server": "user/manual", "tool": "lookup"}); err != nil {
		t.Fatal(err)
	}
	if server.methodCalls.Load() != 1 || otherCalls.Load() != 0 {
		t.Fatalf("methods=%d other=%d", server.methodCalls.Load(), otherCalls.Load())
	}
	loader, _ := b.toolbox.Registry.Get("skill")
	if _, err := loader.Execute(t.Context(), map[string]any{"name": "project/review"}); err == nil {
		t.Fatal("unselected skill accepted")
	}
	out, err := loader.Execute(t.Context(), map[string]any{"name": "self/extra"})
	if err != nil || !strings.Contains(out.Text, "private skill") {
		t.Fatalf("selected skill: %+v %v", out, err)
	}
	writeRoleFixture(t, config.MCPPath(), `{"mcpServers":{}}`)
	b.RefreshExtensions()
	if _, err := b.runAgent(t.Context(), "continue", nil, nil); err == nil || !strings.Contains(err.Error(), "user/manual") {
		t.Fatalf("missing dependency: %v", err)
	}
	if _, err := proxy.Execute(t.Context(), map[string]any{"action": "call", "server": "user/manual", "tool": "lookup"}); err == nil {
		t.Fatal("old binding survived reload")
	}
	b.rebuildRuntime()
	if b.role.err == nil || b.role.binding.Load() != nil {
		t.Fatal("runtime rebuild reactivated a deleted definition")
	}
}

func TestRoleRequiresHostDeliveryToolBeforeRun(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	writeRoleFixture(t, filepath.Join(".nekocode", "roles", "sender", "role.yaml"), "schema_version: 2\nid: sender\ninstructions: Send reports.\ntools: [builtin/deliver_file]\n")
	b, err := NewWithRole("sender")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	if _, err := b.runAgent(t.Context(), "send", nil, nil); err == nil || !strings.Contains(err.Error(), "host has not registered tool deliver_file") {
		t.Fatalf("run before assembly: %v", err)
	}
}

func TestWorktreeRoleChecksToolsBeforeOpeningTask(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	writeRoleFixture(t, filepath.Join(root, ".nekocode", "roles", "sender", "role.yaml"),
		"schema_version: 2\nid: sender\ninstructions: Send reports.\ntools: [builtin/deliver_file]\nrun_as: {delegated: {isolation: worktree}}\n")
	if _, err := InspectRole(t.Context(), root, "sender", "main"); err != nil {
		t.Fatal(err)
	}
	const diagnostic = "tool \"deliver_file\" does not support isolated worktrees"
	if _, err := InspectRole(t.Context(), root, "sender", "delegated"); err == nil || !strings.Contains(err.Error(), diagnostic) {
		t.Errorf("delegated role inspection: %v", err)
	}
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	b.RegisterExtraTools(deliver.NewTool(nil))
	task, err := b.toolbox.Registry.Get("task")
	if err != nil {
		t.Fatal(err)
	}
	const id = "isolated-sender"
	_, err = task.Execute(taskbridge.WithTaskID(t.Context(), id), map[string]any{"profile": "project/sender", "prompt": "Send report"})
	if err == nil || !strings.Contains(err.Error(), diagnostic) {
		t.Errorf("delegated execution: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fs.NekocodeDataDir("sessions"), b.sessions.store.CurrentID(), "subagents", id)); !os.IsNotExist(err) {
		t.Errorf("invalid role created a worker directory: %v", err)
	}
}

func TestReloadKeepsOnlyCurrentLoadedWorkflows(t *testing.T) {
	for _, tc := range []struct {
		name, role, skill string
		applySettings     bool
	}{
		{"default workspace", "", "review", false},
		{"default settings", "", "review", true},
		{"role workspace", "reader", "project/review", false},
		{"role settings", "reader", "project/review", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("HOME", t.TempDir())
			seedPersistConfig(t)
			path := filepath.Join(".nekocode", "skills", "review", "SKILL.md")
			const header = "---\nname: review\ndescription: Review a draft\n---\n"
			writeRoleFixture(t, path, header+"Read the first draft.")
			writeRoleFixture(t, filepath.Join(".nekocode", "roles", "reader", "role.yaml"),
				"schema_version: 2\nid: reader\ninstructions: Review.\nskills: [{use: project/review}]\n")
			b, err := NewWithRole(tc.role)
			if err != nil {
				t.Fatal(err)
			}
			defer testutil.Cleanup(t, b.Close)
			revision := b.historyRole()
			if err := b.SelectSkill(tc.skill); err != nil {
				t.Fatal(err)
			}
			reload := func() {
				t.Helper()
				if tc.applySettings {
					if err := b.ApplyConfiguration(b.Configuration()); err != nil {
						t.Fatal(err)
					}
				} else {
					b.RefreshExtensions()
				}
			}
			reload()
			if b.historyRole() != revision {
				t.Fatal("reloading the same workflow changed its history identity")
			}
			if !b.Extensions().LoadedSkills[tc.skill] {
				t.Fatal("unchanged workflow lost its loaded status")
			}
			writeRoleFixture(t, path, header+"Read the revised draft.")
			reload()
			if b.historyRole() == revision {
				t.Fatal("modified workflow retained the old history identity")
			}
			if b.Extensions().LoadedSkills[tc.skill] {
				t.Fatal("new workflow reported as loaded before selection")
			}
		})
	}
}

func TestRoleReloadPublishesSelectedGlobalMCPSettings(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	first, second := serveRoleTestMCP(t), serveRoleTestMCP(t)
	writeServer := func(url string) {
		writeRoleFixture(t, config.MCPPath(), fmt.Sprintf(`{"mcpServers":{"docs.v2":{"url":%q}}}`, url))
	}
	writeServer(first.url)
	writeRoleFixture(t, filepath.Join(root, ".nekocode", "roles", "reader", "role.yaml"),
		"schema_version: 2\nid: reader\ninstructions: Read docs\nmcp: [{use: user/docs.v2, tools: [lookup]}]\n")
	b, err := NewWithRole("reader")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	writeServer(second.url)
	b.RefreshExtensions()
	if b.role.err != nil || second.requests.Load() == 0 || b.Configuration().MCPServers["docs.v2"].URL != second.url {
		t.Fatalf("rebound MCP and settings disagree: binding=%v, requests=%d, settings=%v",
			b.role.err, second.requests.Load(), b.Configuration().MCPServers)
	}
	writeRoleFixture(t, config.MCPPath(), `{"mcpServers":{}}`)
	b.RefreshExtensions()
	if b.role.err == nil || len(b.Configuration().MCPServers) != 0 {
		t.Fatal("removing a required service must update settings and invalidate its role")
	}
}

func TestAgentCatalogReportsDeclaredPackageCapabilities(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	dir := filepath.Join(root, ".nekocode", "roles", "reader")
	writeRoleFixture(t, filepath.Join(dir, "role.yaml"), "schema_version: 2\nid: reader\nname: Reviewer\ninstructions: Read docs\nmodel: deepseek/alt\nmax_steps: 7\nrun_as: {delegated: {isolation: shared}}\ntools: [builtin/read]\nskills: [{use: self/extra}]\nmcp: [{use: project/docs.v2, tools: [lookup]}]\n")
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	tool, err := b.toolbox.Registry.Get("agent_profiles")
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Execute(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var result struct{ Profiles []extension.AgentInfo }
	if err := json.Unmarshal([]byte(out.Text), &result); err != nil {
		t.Fatal(err)
	}
	for _, p := range result.Profiles {
		if p.ID != "project/reader" {
			continue
		}
		if p.Name != "Reviewer" || p.Model != "deepseek/alt" || p.MaxSteps != 7 || p.Isolation != "shared" ||
			!slices.Equal(p.Tools, []string{"read", "skill", "mcp__project/docs.v2__lookup", "capability"}) ||
			!slices.Equal(p.Skills, []string{"self/extra"}) {
			t.Fatalf("incomplete role listing: %+v", p)
		}
		return
	}
	t.Fatal("declared package missing from role catalog")
}

func TestRoleActivationChecksOnlySelectedDependencies(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	manifest := "schema_version: 2\nid: reader\ninstructions: Read only.\ntools: [builtin/read]\n"
	path := filepath.Join(root, ".nekocode", "roles", "reader", "role.yaml")
	writeRoleFixture(t, path, manifest)
	writeRoleFixture(t, config.MCPPath(), "invalid")
	projectMCP := filepath.Join(root, ".nekocode", ".mcp.json")
	writeRoleFixture(t, projectMCP, "invalid project file")
	instructions := filepath.Join(root, "NEKOCODE.md")
	writeRoleFixture(t, instructions, "Before")
	reader, err := NewWithRole("reader")
	if err != nil {
		t.Fatalf("unreferenced MCP config blocked role: %v", err)
	}
	if reader.project.MCPError != nil || len(reader.project.Diagnostics) != 0 || reader.project.Instructions != "Before" {
		t.Errorf("unselected project MCP affected startup: %+v", reader.project)
	}
	writeRoleFixture(t, instructions, "After")
	writeRoleFixture(t, projectMCP, `{"mcpServers":{"unused":{"command":"unused"}}}`)
	reader.RefreshExtensions()
	if len(reader.project.Servers) != 0 || reader.project.Instructions != "After" {
		t.Errorf("unexpected project sources on reload: %+v", reader.project)
	}
	testutil.Cleanup(t, reader.Close)

	writeRoleFixture(t, config.MCPPath(), `{"mcpServers":{"manual":{"enabled":false,"command":"unused"}}}`)
	required := manifest + "mcp: [{use: user/manual, tools: [lookup]}]\n"
	writeRoleFixture(t, path, required)
	if b, err := NewWithRole("reader"); err == nil {
		testutil.Cleanup(t, b.Close)
		t.Fatal("required disabled MCP accepted")
	} else if !strings.Contains(err.Error(), "user/manual: server disabled") {
		t.Fatalf("activation diagnostic: %v", err)
	}
	writeRoleFixture(t, path, strings.Replace(required, "tools: [lookup]", "tools: [lookup], required: false", 1))
	b, err := NewWithRole("reader")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	if !slices.Equal(b.ToolNames(), []string{"read"}) || len(b.role.binding.Load().Warnings) != 1 {
		t.Fatalf("optional dependency: %+v, tools %v", b.role.binding.Load(), b.ToolNames())
	}
	writeRoleFixture(t, path, manifest)
	b.RefreshExtensions()
	if b.role.err == nil {
		t.Fatal("continued with changed role manifest before reopening")
	}
}

func TestRoleMCPUsesOnlyDeclaredFiles(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	writeRoleFixture(t, config.Path(), "invalid model settings")
	writeRoleFixture(t, config.MCPPath(), "invalid user manifest")
	projectPath := filepath.Join(root, ".nekocode", ".mcp.json")
	writeRoleFixture(t, projectPath, `{"mcpServers":{"manual":{"command":"docs"}}}`)
	writeRoleFixture(t, filepath.Join(root, ".nekocode", "roles", "reader", "role.yaml"), "schema_version: 2\nid: reader\ninstructions: Read only.\ntools: [builtin/read]\nmcp: [{use: project/manual, tools: [lookup]}]\n")
	profile, err := roles.LoadMain(root, "project/reader", nil)
	testutil.Check(t, err)
	if _, err := InspectRole(t.Context(), root, "project/reader", "main"); err == nil || !strings.Contains(err.Error(), config.Path()) {
		t.Fatalf("full role inspection skipped model settings: %v", err)
	}
	defs, err := loadRoleMCP(t.Context(), profile, root)
	if err != nil || len(defs) != 1 || defs["project/manual"].Config.Command != "docs" {
		t.Fatalf("project-only role consulted unrelated settings: %v, definitions=%d", err, len(defs))
	}
	writeRoleFixture(t, projectPath, "invalid project manifest")
	if _, err := loadRoleMCP(t.Context(), profile, root); err == nil || !strings.Contains(err.Error(), projectPath) {
		t.Fatalf("selected manifest error was not preserved: %v", err)
	}
}

func TestPrivateMCPStaysWithRole(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(root)
	seedPersistConfig(t)
	server := serveRoleTestMCP(t)
	writeRoleFixture(t, config.MCPPath(), "invalid global MCP must not be read")
	for _, name := range []string{"reader", "writer"} {
		dir := filepath.Join(root, ".nekocode", "roles", name)
		writeRoleFixture(t, filepath.Join(dir, "role.yaml"), "schema_version: 2\nid: "+name+"\ninstructions: Read.\nmcp: [{use: self/docs, tools: [lookup]}]\n")
		if name == "reader" {
			writeRoleFixture(t, filepath.Join(dir, ".mcp.json"), fmt.Sprintf(`{"mcpServers":{"docs":{"url":%q}}}`, server.url))
		}
	}
	if _, err := InspectRole(t.Context(), root, "project/writer", "delegated"); err == nil || !strings.Contains(err.Error(), "self/docs") {
		t.Fatalf("missing private definition: %v", err)
	}
	if _, err := InspectRole(t.Context(), root, "project/reader", "main"); err != nil || server.requests.Load() != 0 {
		t.Fatalf("offline inspection: %v", err)
	}
	b, err := NewWithRole("project/reader")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	proxy, err := b.toolbox.Registry.Get("capability")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		server, method string
		allowed        bool
	}{
		{"self/project:reader/docs", "lookup", true}, {"self/project:reader/docs", "hidden", false}, {"self/project:writer/docs", "lookup", false}, {"user/docs", "lookup", false},
	} {
		_, err := proxy.Execute(t.Context(), map[string]any{"action": "call", "server": tc.server, "tool": tc.method})
		if (err == nil) != tc.allowed {
			t.Fatalf("%s %s: %v", tc.server, tc.method, err)
		}
	}
}

func TestPrivateMCPChecksPackageRelativeCommand(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(root, ".nekocode", "roles", "reader")
	manifest := "schema_version: 2\nid: reader\ninstructions: Read.\nmcp: [{use: self/docs, tools: [lookup], required: false}]\n"
	writeRoleFixture(t, filepath.Join(dir, "role.yaml"), manifest)
	define := func(command string) {
		data, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"docs": map[string]string{"command": command}}})
		writeRoleFixture(t, filepath.Join(dir, ".mcp.json"), string(data))
	}
	define("./bin/indexer")
	if out, err := InspectRole(t.Context(), root, "project/reader", "main"); err != nil || !strings.Contains(out, "Warning:") {
		t.Fatalf("optional missing binary: %s %v", out, err)
	}
	// A directory is an invalid executable on every platform.
	if err := os.MkdirAll(filepath.Join(dir, "bin", "indexer"), 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := InspectRole(t.Context(), root, "project/reader", "main"); err != nil || !strings.Contains(out, "Warning:") || !strings.Contains(out, "must be an executable file") {
		t.Fatalf("optional unusable command: %s %v", out, err)
	}
	writeRoleFixture(t, filepath.Join(dir, "role.yaml"), strings.ReplaceAll(manifest, "required: false", "required: true"))
	if _, err := InspectRole(t.Context(), root, "project/reader", "main"); err == nil || !strings.Contains(err.Error(), "must be an executable file") {
		t.Fatalf("required unusable command: %v", err)
	}
	writeRoleFixture(t, filepath.Join(dir, "role.yaml"), manifest)
	define("../sibling/tool")
	if _, err := InspectRole(t.Context(), root, "project/reader", "main"); err == nil {
		t.Fatal("accepted relative command outside package")
	}
}

func TestOptionalPrivateMCPAllowsRoleStartupWithoutExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix executable permissions")
	}
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	dir := filepath.Join(".nekocode", "roles", "reader")
	writeRoleFixture(t, filepath.Join(dir, "role.yaml"), "schema_version: 2\nid: reader\ninstructions: Read.\nmcp: [{use: self/docs, tools: [lookup], required: false}]\n")
	writeRoleFixture(t, filepath.Join(dir, ".mcp.json"), `{"mcpServers":{"docs":{"command":"./service"}}}`)
	writeRoleFixture(t, filepath.Join(dir, "service"), "fixture")
	b, err := NewWithRole("reader")
	if err != nil {
		t.Fatalf("optional unusable MCP blocked role startup: %v", err)
	}
	defer testutil.Cleanup(t, b.Close)
}

func TestRoleStartupRequiresGrantForProjectAndPrivateStdio(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Chdir(root)
	seedPersistConfig(t)
	dir := filepath.Join(root, ".nekocode", "roles", "reader")
	for _, tc := range []struct{ ref, base string }{
		{"project/reader", filepath.Join(root, ".nekocode")},
		{"self/reader", dir},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			fake := filepath.Join(root, "unstarted.exe")
			writeRoleFixture(t, fake, "offline startup fixture")
			if err := os.Chmod(fake, 0700); err != nil {
				t.Fatal(err)
			}
			writeRoleFixture(t, filepath.Join(dir, "role.yaml"),
				"schema_version: 2\nid: reader\ninstructions: Review\nmcp: [{use: "+tc.ref+", tools: [lookup]}]\n")
			writeRoleFixture(t, filepath.Join(tc.base, ".mcp.json"), fmt.Sprintf(`{"mcpServers":{"reader":{"command":%q}}}`, fake))
			if b, err := NewWithRole("project/reader"); err == nil {
				testutil.Cleanup(t, b.Close)
				t.Fatal("role started without a host process grant")
			} else if !strings.Contains(err.Error(), "mcp-approve") || !strings.Contains(err.Error(), tc.ref) {
				t.Fatalf("role must stop before attempting executable startup, got %v", err)
			}
		})
	}
}

// Split startup at the settings read to simulate a concurrent editor without
// relying on filesystem timing or replacing the project's MCP loader.
func TestMainRoleBindsCapturedSettingsUntilReload(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", home)
	seedPersistConfig(t)
	server := serveRoleTestMCP(t)
	manifest := fmt.Sprintf(`{"mcpServers":{"docs":{"url":%q}}}`, server.url)
	writeRoleFixture(t, config.MCPPath(), manifest)
	writeRoleFixture(t, filepath.Join(root, ".nekocode", "roles", "reader", "role.yaml"), "schema_version: 2\nid: reader\ninstructions: Read docs\nmcp: [{use: user/docs, tools: [lookup]}]\n")
	role, err := roles.LoadMain(root, "reader", nil)
	testutil.Check(t, err)
	b := &Bot{cwd: root, home: home, role: mainRole{declared: &role}}
	testutil.Check(t, b.initConfig())
	writeRoleFixture(t, config.MCPPath(), `{"mcpServers":`)
	testutil.Check(t, b.initSession())
	b.rebuildRuntime()
	defer testutil.Cleanup(t, b.Close)
	if b.role.err != nil || b.role.binding.Load() == nil || server.requests.Load() == 0 {
		t.Fatalf("startup ignored captured settings: %v", b.role.err)
	}
	b.RefreshExtensions()
	if b.role.err == nil || b.role.binding.Load() != nil || b.Configuration().MCPServers["docs"].URL != server.url {
		t.Fatal("invalid user manifest must revoke the role while preserving the last valid settings")
	}
	b.rebuildRuntime()
	if b.role.err == nil || b.role.binding.Load() != nil {
		t.Fatal("settings rebuild restored an invalid role binding")
	}
	writeRoleFixture(t, config.MCPPath(), manifest)
	b.RefreshExtensions()
	if b.role.err != nil || b.role.binding.Load() == nil {
		t.Fatalf("binding did not recover: %v", b.role.err)
	}
}

func TestRoleReloadRequiresDeclaredToolsBeforeConnecting(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	server := serveRoleTestMCP(t)
	writeRoleFixture(t, config.MCPPath(), fmt.Sprintf(`{"mcpServers":{"docs":{"url":%q}}}`, server.url))
	writeRoleFixture(t, filepath.Join(".nekocode", "roles", "reader", "role.yaml"),
		"schema_version: 2\nid: reader\ninstructions: Read docs\ntools: [builtin/read]\nmcp: [{use: user/docs, tools: [lookup]}]\n")
	b, err := NewWithRole("reader")
	testutil.Check(t, err)
	defer testutil.Cleanup(t, b.Close)
	read, err := b.toolbox.Registry.Lookup("read")
	testutil.Check(t, err)
	before := server.posts.Load()
	b.toolbox.Registry.Unregister("read")
	b.RefreshExtensions()
	if b.role.err == nil || !strings.Contains(b.role.err.Error(), "read") || b.role.binding.Load() != nil || len(b.ToolNames()) != 0 {
		t.Errorf("role available without required tool: err=%v, tools=%v", b.role.err, b.ToolNames())
	}
	if server.posts.Load() != before {
		t.Errorf("connected despite missing builtin: POST requests %d -> %d", before, server.posts.Load())
	}
	b.toolbox.Registry.RegisterEntry(read)
	b.RefreshExtensions()
	if b.role.err != nil || !slices.Equal(b.ToolNames(), []string{"capability", "read"}) || server.posts.Load() <= before {
		t.Fatalf("role did not recover: err=%v, tools=%v", b.role.err, b.ToolNames())
	}
}
