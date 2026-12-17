package extension

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/extension/mcp"
	"nekocode/internal/command"
	"nekocode/internal/secrets"
	"nekocode/protocol"
	"nekocode/tools"
)

func TestSessionMCPReplacementDoesNotBlockSnapshot(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() { close(started) })
		<-release
		http.Error(w, "stopped", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	manager := New(Config{Context: ctxmgr.New(ctxmgr.Config{}), Tools: tools.New()})
	defer manager.Close()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- manager.ReplaceSessionMCPServers(ctx, "test", map[string]mcp.ServerConfig{"slow": {URL: server.URL}})
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		cancel()
		close(release)
		t.Fatal("remote startup did not begin")
	}
	snapshotDone := make(chan struct{})
	go func() { manager.Snapshot(); close(snapshotDone) }()
	select {
	case <-snapshotDone:
	case <-time.After(200 * time.Millisecond):
		cancel()
		close(release)
		t.Fatal("Snapshot blocked behind remote replacement startup")
	}
	cancel()
	close(release)
	if err := <-result; err != nil {
		t.Logf("cancelled replacement: %v", err)
	}
}

func TestMCPLoginCommandDoesNotWaitForDiscovery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	defer close(release)
	manager := New(Config{Context: ctxmgr.New(ctxmgr.Config{}), Tools: tools.New()})
	defer manager.Close()
	if err := manager.mcp.AddBackground("config:docs", "docs", mcp.ServerConfig{URL: server.URL}); err != nil {
		t.Fatal(err)
	}
	commands := command.New(command.Deps{})
	manager.RegisterCommands(commands)
	done := make(chan struct{})
	go func() { _, _ = commands.Parse("/mcp-login docs").Execute(t.Context()); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("login command blocked on discovery")
	}
}

func TestSessionMCPServerNameCollision(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", filepath.Join(root, "home"))

	manager := New(Config{
		Context: ctxmgr.New(ctxmgr.Config{}), Tools: tools.New(),
		ContextWindow: 32_000,
	})
	defer manager.Close()

	// Background host registrations claim their name synchronously even while
	// startup is still in progress.
	manager.SyncConfiguredMCP(map[string]MCPDefinition{"github": {Config: mcp.ServerConfig{Command: "/nonexistent"}, Source: "配置", Enabled: true}})

	// A session-supplied server with the same name must be skipped instead
	// of failing session setup.
	headers := map[string]string{"X-Tenant": "original", "X-API-Key": "session-only-mcp-credential"}
	if err := manager.ReplaceSessionMCPServers(context.Background(), "acp", map[string]mcp.ServerConfig{
		"github": {URL: "https://example.invalid/mcp", Headers: headers},
	}); err != nil {
		t.Fatalf("session setup failed on name collision: %v", err)
	}
	headers["X-Tenant"] = "changed"
	if secrets.Redact(headers["X-API-Key"]) != secrets.Replacement {
		t.Fatal("an accepted transport definition left its API key visible")
	}
	if manager.sessionConfigs["acp"]["github"].Headers["X-Tenant"] != "original" {
		t.Fatal("stored session override shares headers with caller")
	}
	if owner := manager.mcp.Owner("github"); owner != "config:github" {
		t.Fatalf("colliding server took ownership: %s", owner)
	}

	// A distinct name still registers (and fails to start, proving the
	// registration was attempted rather than skipped).
	if err := manager.ReplaceSessionMCPServers(context.Background(), "acp", map[string]mcp.ServerConfig{
		"unique": {Command: "/nonexistent"},
	}); err == nil {
		t.Fatal("expected startup error for distinct server")
	}
	if owner := manager.mcp.Owner("unique"); owner != "" {
		t.Fatalf("failed session server retained owner %q", owner)
	}
	if manager.mcp.Owner("github") != "config:github" || manager.sessionConfigs["acp"]["github"].Headers["X-Tenant"] != "original" {
		t.Fatal("failed replacement changed server ownership or forgot the previous definition")
	}
}

func TestMCPStatusCommand(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", filepath.Join(root, "home"))

	registry := tools.New()
	contextManager := ctxmgr.New(ctxmgr.Config{})
	manager := New(Config{
		Context: contextManager, Tools: registry,
		ContextWindow: 32_000,
	})
	defer manager.Close()
	commands := command.New(command.Deps{
		CtxMgr: contextManager, ToolRegistry: registry,
	})
	manager.RegisterCommands(commands)

	// An inline toggle must complete through ExecuteLocalCommand. A run would
	// dismiss the picker before the new configuration can be displayed.
	for input, local := range map[string]bool{
		"/a2a enable demo --if-match=abc": true, "/a2a disable demo --if-match=abc": true,
		"/a2a check demo": false, "/a2a reload": false,
	} {
		if cmd := commands.Parse(input); !cmd.Registered() || cmd.Local() != local {
			t.Fatalf("%s: registered=%v local=%v; want local=%v", input, cmd.Registered(), cmd.Local(), local)
		}
	}
	if cmd := commands.Parse("/mcp"); !cmd.Registered() || !cmd.Local() {
		t.Fatalf("/mcp availability = %v, %v; want command, during-task", cmd.Registered(), cmd.Local())
	}
	// OAuth actions must also stay usable while a task is running: they only
	// start or cancel a background browser flow.
	for _, action := range []string{"login", "logout", "cancel"} {
		if cmd := commands.Parse("/mcp-" + action); !cmd.Registered() || !cmd.Local() {
			t.Fatalf("/mcp-%s availability = %v, %v; want command, during-task", action, cmd.Registered(), cmd.Local())
		}
	}

	// With no servers the command reports the empty state.
	if out, err := commands.Parse("/mcp").Execute(t.Context()); err != nil || !strings.Contains(out.Output, "未连接任何 MCP 服务器") {
		t.Fatalf("empty /mcp output = %+v (%v)", out, err)
	}

	// AddBackground claims the name and health entry synchronously, so the
	// listing includes the server immediately even before startup finishes.
	manager.SyncConfiguredMCP(map[string]MCPDefinition{"github": {Config: mcp.ServerConfig{Command: "/nonexistent", Args: []string{"-m", "server"}}, Source: "配置", Enabled: true}})
	out, cmdErr := commands.Parse("/mcp").Execute(t.Context())
	if cmdErr != nil || !strings.Contains(out.Output, "github") || !strings.Contains(out.Output, "配置") || !strings.Contains(out.Output, "/nonexistent -m server") {
		t.Fatalf("/mcp output missing server details: %+v (%v)", out, cmdErr)
	}

	if got := mcpOwnerLabel("session:acp:docs", "zh"); got != "会话 acp" {
		t.Fatalf("session owner label = %q", got)
	}
}

func TestMCPAuthorizationCommandsJoinServerName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	manager := New(Config{Context: ctxmgr.New(ctxmgr.Config{}), Tools: tools.New()})
	defer manager.Close()
	manager.SyncConfiguredMCP(map[string]MCPDefinition{"docs server": {Config: mcp.ServerConfig{URL: server.URL}, Source: "配置", Enabled: true}})
	server.Close()

	commands := command.New(command.Deps{})
	manager.RegisterCommands(commands)
	for _, tc := range []struct {
		action string
		want   string
	}{
		{action: "login", want: "docs server 授权已启动"},
		{action: "logout", want: "MCP logout done."},
		{action: "cancel", want: "MCP cancel done."},
	} {
		t.Run(tc.action, func(t *testing.T) {
			out, err := commands.Parse("/mcp-" + tc.action + " docs server").Execute(t.Context())
			if err != nil || out.Action != protocol.CommandHandled || !strings.Contains(out.Output, tc.want) || strings.Contains(out.Output, "Usage:") {
				t.Fatalf("/mcp-%s output = %+v, err=%v; want %q", tc.action, out, err, tc.want)
			}
		})
	}
}

func TestMCPErrorActionsDependOnTransport(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	remoteURL := server.URL
	server.Close()

	manager := New(Config{Context: ctxmgr.New(ctxmgr.Config{}), Tools: tools.New()})
	defer manager.Close()
	manager.SyncConfiguredMCP(map[string]MCPDefinition{"local command": {Config: mcp.ServerConfig{Command: "/nonexistent"}, Source: "配置", Enabled: true}, "remote service": {Config: mcp.ServerConfig{URL: remoteURL}, Source: "配置", Enabled: true}})
	waitWorkspaceMCPStatus(t, manager, "local command", mcp.StatusError)
	waitWorkspaceMCPStatus(t, manager, "remote service", mcp.StatusError)

	menu, ok := manager.mcpMenu(context.Background(), "")
	if !ok || len(menu.Items) != 2 {
		t.Fatalf("error menu = %+v, ok=%v; want one row per server", menu, ok)
	}
	local := menu.Items[0]
	if !strings.HasPrefix(local.Label, "local command ·") || local.Value != "/mcp" || !local.Current || local.Submit {
		t.Fatalf("stdio error item = %+v; want read-only /mcp row", local)
	}
	remote := menu.Items[1]
	if !strings.HasPrefix(remote.Label, "remote service ·") || remote.Value != "/mcp-login remote service" || !remote.Submit || remote.Current {
		t.Fatalf("remote error item = %+v; want login action", remote)
	}

	status := manager.mcpStatus()
	if strings.Contains(status, "/mcp-login local command") || !strings.Contains(status, "/mcp-login remote service") {
		t.Fatalf("error status has incorrect OAuth hints: %q", status)
	}
}

func TestMCPStatusActionHints(t *testing.T) {
	const name = "docs server"
	for _, tc := range []struct {
		name       string
		status     string
		hError     string
		definition ConfiguredMCP
		credential bool
		want       []string
		notWant    []string
	}{
		{
			name: "ready with credential", status: mcp.StatusReady, credential: true,
			definition: ConfiguredMCP{URL: "https://example.com/mcp"},
			want:       []string{"2 tools", "/mcp-logout " + name},
			notWant:    []string{"/mcp-login", "/mcp-cancel"},
		},
		{
			name: "authorization required", status: mcp.StatusAuthRequired,
			definition: ConfiguredMCP{URL: "https://example.com/mcp"},
			want:       []string{"/mcp-login " + name},
			notWant:    []string{"/mcp-logout", "/mcp-cancel"},
		},
		{
			name: "authorizing with credential", status: mcp.StatusAuthorizing, credential: true,
			definition: ConfiguredMCP{URL: "https://example.com/mcp"},
			want:       []string{"/mcp-cancel " + name, "/mcp-logout " + name},
			notWant:    []string{"/mcp-login"},
		},
		{
			name: "remote error", status: mcp.StatusError, hError: "connection failed",
			definition: ConfiguredMCP{URL: "https://example.com/mcp"},
			want:       []string{"connection failed", "/mcp-login " + name},
			notWant:    []string{"/mcp-logout", "/mcp-cancel"},
		},
		{
			name: "stdio error", status: mcp.StatusError, hError: "process exited", credential: true,
			definition: ConfiguredMCP{Command: "server", Args: []string{"--stdio"}},
			want:       []string{"process exited", "server --stdio"},
			notWant:    []string{"/mcp-login", "/mcp-logout", "/mcp-cancel"},
		},
		{
			name: "stdio authorizing health does not invent OAuth", status: mcp.StatusAuthorizing, hError: "process exited", credential: true,
			definition: ConfiguredMCP{Command: "server"},
			want:       []string{"process exited"},
			notWant:    []string{"/mcp-login", "/mcp-logout", "/mcp-cancel"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			definition := tc.definition
			definition.Name = name
			definition.Source = "配置"
			definition.Enabled = true
			h := mcp.Health{Status: tc.status, Error: tc.hError, Owner: "config:" + name, ToolCount: 2}
			got := strings.Join((mcpEntry{ConfiguredMCP: definition, health: h}).statusParts(tc.credential), " · ")
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("status %q missing %q", got, want)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(got, notWant) {
					t.Errorf("status %q unexpectedly contains %q", got, notWant)
				}
			}
		})
	}
}
