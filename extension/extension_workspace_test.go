package extension

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/extension/mcp"
	"nekocode/internal/i18n"
)

// A real subprocess whose missing dependency can be repaired without changing
// its launch configuration, to exercise failed-start recovery on refresh.
func TestWorkspaceMCPProcess(t *testing.T) {
	dependency := os.Getenv("NEKOCODE_TEST_MCP_DEPENDENCY")
	if dependency == "" {
		return
	}
	if _, err := os.Stat(dependency); err != nil {
		os.Exit(1)
	}
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var request struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil || request.ID == nil {
			continue
		}
		var result any
		switch request.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "serverInfo": map[string]string{"name": "test", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{}}
		default:
			continue
		}
		if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result}); err != nil {
			os.Exit(2)
		}
	}
	os.Exit(0)
}

func waitWorkspaceMCPStatus(t *testing.T, m *Manager, name, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m.mcp.Health()[name].Status == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("MCP %s never reached %s: %+v", name, want, m.mcp.Health())
}

func TestWorkspaceRefreshRetriesFailedMCPWithoutConfigChange(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := New(Config{ProjectRoot: t.TempDir()})
	defer m.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dependency := filepath.Join(t.TempDir(), "dependency")
	cfg := mcp.ServerConfig{Command: executable, Args: []string{"-test.run=^TestWorkspaceMCPProcess$"}, Env: map[string]string{"NEKOCODE_TEST_MCP_DEPENDENCY": dependency}}
	host := map[string]MCPDefinition{"recover": {Config: cfg, Enabled: true}}
	m.SyncConfiguredMCP(host)
	waitWorkspaceMCPStatus(t, m, "recover", mcp.StatusError)
	if err := os.WriteFile(dependency, []byte("available"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.Reload(host)
	waitWorkspaceMCPStatus(t, m, "recover", mcp.StatusReady)
}

func TestWorkspaceRefreshReconcilesHostMCP(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := New(Config{ProjectRoot: t.TempDir()})
	defer m.Close()
	missing := filepath.Join(t.TempDir(), "missing-executable")
	initial := mcp.ServerConfig{Command: missing, Args: []string{"initial"}}
	host := map[string]MCPDefinition{"same": {Config: initial, Enabled: true}}
	m.SyncConfiguredMCP(host)
	if err := m.mcp.AddBackground("session:acp:other", "other", mcp.ServerConfig{Command: missing}); err != nil {
		t.Fatal(err)
	}
	waitWorkspaceMCPStatus(t, m, "other", mcp.StatusError)
	m.Reload(host)
	if m.mcp.Owner("other") != "session:acp:other" {
		t.Fatal("refresh removed unrelated session server")
	}
	next := mcp.ServerConfig{Command: missing, Args: []string{"updated"}}
	m.Reload(map[string]MCPDefinition{"same": {Config: next, Enabled: true}, "new": {Config: initial, Enabled: true}})
	next.Args[0] = "caller mutation"
	view := m.Snapshot().ConfiguredMCP
	if len(view) != 2 || view[0].Name != "new" || view[1].Name != "same" || view[1].Args[0] != "updated" || m.mcp.Owner("new") != "config:new" {
		t.Fatal("refresh failed to update servers")
	}
	view[1].Args[0] = "snapshot mutation"
	if m.Snapshot().ConfiguredMCP[1].Args[0] != "updated" {
		t.Fatal("snapshot modified host configuration")
	}
	m.Reload(nil)
	if m.mcp.Owner("same") != "" || m.mcp.Owner("new") != "" || m.mcp.Owner("other") == "" {
		t.Fatal("refresh removed wrong ownership set")
	}
}

func TestWorkspaceRemovalRestoresShadowedSessionMCP(t *testing.T) {
	for _, resubmit := range []bool{false, true} {
		t.Run(fmt.Sprint(resubmit), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			m := New(Config{ProjectRoot: t.TempDir()})
			defer m.Close()
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			dependency := filepath.Join(t.TempDir(), "available")
			if err := os.WriteFile(dependency, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := mcp.ServerConfig{Command: executable, Args: []string{"-test.run=^TestWorkspaceMCPProcess$"}, Env: map[string]string{"NEKOCODE_TEST_MCP_DEPENDENCY": dependency}}
			configs := map[string]mcp.ServerConfig{"same": cfg}
			if err := m.ReplaceSessionMCPServers(context.Background(), "acp", configs); err != nil {
				t.Fatal(err)
			}
			m.Reload(map[string]MCPDefinition{"same": {Config: cfg, Enabled: true}})
			if m.mcp.Owner("same") != "config:same" {
				t.Fatal("project override not active")
			}
			if resubmit {
				if err := m.ReplaceSessionMCPServers(context.Background(), "acp", configs); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Remove(dependency); err != nil {
				t.Fatal(err)
			}
			m.Reload(nil)
			if got := m.mcp.Owner("same"); got != "session:acp:same" {
				t.Fatalf("session server not restored: owner=%q", got)
			}
			waitWorkspaceMCPStatus(t, m, "same", mcp.StatusError)
			if err := os.WriteFile(dependency, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			m.Reload(nil)
			waitWorkspaceMCPStatus(t, m, "same", mcp.StatusReady)
			m.Reload(map[string]MCPDefinition{"same": {Config: cfg, Enabled: true}})
			if err := m.ReplaceSessionMCPServers(context.Background(), "acp", nil); err != nil {
				t.Fatal(err)
			}
			m.Reload(nil)
			if m.mcp.Owner("same") != "" {
				t.Fatal("explicitly removed session definition was resurrected")
			}
		})
	}
}

func TestExtensionsStayInConfiguredProject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	dir := filepath.Join(root, ".nekocode", "roles", "local")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "role.yaml"), []byte("schema_version: 2\nid: local\ninstructions: Review."), 0600); err != nil {
		t.Fatal(err)
	}
	m := New(Config{ProjectRoot: root})
	defer m.Close()
	t.Chdir(t.TempDir())
	for range 2 {
		m.Reload(nil)
		if _, err := m.AgentProfile("project/local"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMCPMenuLocalizesReadyCountAndPreservesMetadata(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	m := New(Config{ProjectRoot: root, SetMCPEnabled: func(context.Context, string, bool, string) error { return nil }})
	defer m.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const name = "服务 demo"
	cfg := mcp.ServerConfig{Command: executable, Args: []string{"-test.run=^TestWorkspaceMCPProcess$"}, Env: map[string]string{"NEKOCODE_TEST_MCP_DEPENDENCY": root}}
	m.SyncConfiguredMCP(map[string]MCPDefinition{name: {Config: cfg, Source: "工作区/扩展", Enabled: true, Revision: "rev"}})
	waitWorkspaceMCPStatus(t, m, name, mcp.StatusReady)
	for _, tc := range []struct {
		language    i18n.Language
		description string
	}{{i18n.English, "Ready · 0 tools · 工作区/扩展"}, {i18n.Chinese, "已就绪 · 0 个工具 · 工作区/扩展"}} {
		menu, ok := m.mcpMenu(i18n.WithLanguage(t.Context(), tc.language), "")
		if !ok || len(menu.Items) != 1 || menu.Items[0].Label != name || menu.Items[0].Description != tc.description || menu.Items[0].Value != "/mcp --if-match=rev disable "+name {
			t.Fatalf("%s menu = %+v", tc.language, menu)
		}
	}

	// A transport may still supply the name of a disabled host. The menu
	// must not attach that connection's state to the host toggle.
	if err := m.ReplaceSessionMCPServers(t.Context(), "editor", map[string]mcp.ServerConfig{name: cfg}); err != nil {
		t.Fatal(err)
	}
	m.SyncConfiguredMCP(map[string]MCPDefinition{name: {Config: mcp.ServerConfig{Command: "host-only"}, Source: "配置", Revision: "rev2"}})
	waitWorkspaceMCPStatus(t, m, name, mcp.StatusReady)
	menu, _ := m.mcpMenu(i18n.WithLanguage(t.Context(), i18n.English), "")
	if len(menu.Items) != 2 || menu.Items[0].Value != "/mcp --if-match=rev2 enable "+name || menu.Items[0].Tag != "Disabled" ||
		!strings.Contains(menu.Items[1].Label, "Session editor") || !strings.Contains(menu.Items[1].Label, "Ready") || menu.Items[1].Submit {
		t.Errorf("host and transport were mixed: %+v", menu)
	}
	if status := m.mcpStatus(); !strings.Contains(status, "已禁用") || !strings.Contains(status, "会话 editor") || !strings.Contains(status, "1/2") {
		t.Errorf("host and transport status: %q", status)
	}
}

func TestSessionMCPSourceAndNameAreSeparate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	m := New(Config{ProjectRoot: root})
	defer m.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := mcp.ServerConfig{Command: executable, Args: []string{"-test.run=^TestWorkspaceMCPProcess$"}, Env: map[string]string{"NEKOCODE_TEST_MCP_DEPENDENCY": root}}
	for _, item := range []struct{ source, name string }{{"client:one", "docs"}, {"client", "one:docs"}} {
		if err := m.ReplaceSessionMCPServers(t.Context(), item.source, map[string]mcp.ServerConfig{item.name: cfg}); err != nil {
			t.Fatal(err)
		}
	}
	before := m.Snapshot().MCPHealth
	if len(before) != 2 || mcpOwnerLabel(before["docs"].Owner, i18n.English) != "Session client:one" {
		t.Fatalf("session sources were conflated: %+v", before)
	}
	if err := m.ReplaceSessionMCPServers(t.Context(), "client", map[string]mcp.ServerConfig{"replacement": {Command: filepath.Join(root, "missing")}}); err == nil {
		t.Fatal("bad replacement succeeded")
	}
	if after := m.Snapshot().MCPHealth; len(after) != 2 || after["docs"] != before["docs"] || after["one:docs"] != before["one:docs"] {
		t.Fatal("failed replacement retired an existing connection")
	}
	if err := m.ReplaceSessionMCPServers(t.Context(), "client", nil); err != nil {
		t.Fatal(err)
	}
	if after := m.Snapshot().MCPHealth; len(after) != 1 || after["docs"] != before["docs"] {
		t.Fatal("removal crossed transport sources")
	}
}
