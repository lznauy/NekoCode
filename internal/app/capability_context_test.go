package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/extension"
	"nekocode/extension/mcp"
	"nekocode/extension/roles"
	"nekocode/internal/config"
)

func TestMCPInventoryRefreshesWithoutChangingStaticPrompt(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	stable := b.promptBuilder.BuildStatic()
	before := b.promptBuilder.BuildEnvironment()
	b.ext.SyncConfiguredMCP(map[string]extension.MCPDefinition{"inventory-fixture": {Config: mcp.ServerConfig{Command: "/nonexistent/nekocode-inventory-fixture"}, Enabled: true}})
	after := b.promptBuilder.BuildEnvironment()
	if !strings.Contains(after, "inventory-fixture") || after == before {
		t.Fatalf("current MCP inventory missing from runtime context: %s", after)
	}
	request, err := json.Marshal(b.sessions.ctxMgr.BuildRequest(ctxmgr.ModelRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(request), "inventory-fixture") {
		t.Fatal("MCP inventory did not reach provider request")
	}
	if strings.Contains(after, "/nonexistent/") {
		t.Fatal("startup command leaked into model environment")
	}
	if b.promptBuilder.BuildStatic() != stable {
		t.Fatal("MCP inventory rewrote cached static prefix")
	}
	if strings.Contains(b.sessions.ctxMgr.Snapshot().SystemPrompt, "inventory-fixture") {
		t.Fatal("inventory persisted in session prompt")
	}
	b.ext.Close()
	if current := b.promptBuilder.BuildEnvironment(); strings.Contains(current, "inventory-fixture") {
		t.Fatalf("stale MCP retained: %s", current)
	}
}

// Reproduce a first demand binding before delayed discovery publishes tools.
func TestSuperAgentStartupRoleBeforeAndAfterDiscovery(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	upstream, err := url.Parse(serveRoleTestMCP(t).url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
			proxy.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer b.ext.Close()
	b.ext.SyncConfiguredMCP(map[string]extension.MCPDefinition{"delayed": {Config: mcp.ServerConfig{URL: server.URL, AllowInsecureHTTP: true}, Enabled: true}})
	expired, cancel := context.WithCancel(t.Context())
	cancel()
	b.ext.AwaitMCPStartup(expired)
	early := b.TaskRoleScope()
	close(release)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	b.ext.AwaitMCPStartup(ctx)
	ready := b.TaskRoleScope()
	if ctx.Err() != nil || ready.Role.ID != early.Role.ID || ready.AllowsReport(early.Role) || !b.TaskRoleScope().AllowsReport(ready.Role) {
		t.Fatalf("unexpected report admission: before=%+v after=%+v err=%v", early, ready, ctx.Err())
	}
}

func TestTransportStartupDoesNotBlockBotReadsOrClose(t *testing.T) {
	t.Run("direct", func(t *testing.T) { testTransportShutdown(t, false) })
	t.Run("during reload", func(t *testing.T) { testTransportShutdown(t, true) })
}

func testTransportShutdown(t *testing.T, reload bool) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	started, release := make(chan struct{}, 1), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			http.Error(w, "stopped", http.StatusServiceUnavailable)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	replace := make(chan error, 1)
	go func() {
		replace <- b.ReplaceSessionMCPServers(ctx, "test", map[string]mcp.ServerConfig{"pending": {URL: server.URL}})
	}()
	select {
	case <-started:
	case err := <-replace:
		t.Fatalf("unexpected replacement result: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("replacement did not start")
	}
	read := make(chan bool, 1)
	go func() {
		_, visible := b.Extensions().MCPHealth["pending"]
		read <- !visible && b.CurrentModel().Name != ""
	}()
	select {
	case ok := <-read:
		if !ok {
			t.Fatal("startup exposed an uncommitted server or hid the model")
		}
	case <-time.After(time.Second):
		t.Error("connection startup blocked management reads")
	}
	if reload {
		refreshed := startBlockedProjectUpdate(t, b, b.RefreshExtensions)
		t.Cleanup(func() { <-refreshed })
	}
	done := make(chan error, 1)
	go func() { done <- b.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		t.Fatal("bot shutdown waited for transport startup without cancelling it")
	}
	if err := <-replace; err == nil {
		t.Fatal("shutdown committed a staged replacement")
	}
}

func TestSettingsKeepUnchangedConnectionsAndRevokeReplacedOnes(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	host, editor := serveRoleTestMCP(t), serveRoleTestMCP(t)
	cfg := b.Configuration()
	cfg.MCPServers = map[string]config.MCPServerConfig{"host": {Enabled: true, URL: host.url}}
	if err := b.ApplyConfiguration(cfg); err != nil {
		t.Fatal(err)
	}
	b.ext.AwaitMCPStartup(t.Context())
	withoutEditor := b.historyRole()
	if err := b.ReplaceSessionMCPServers(t.Context(), "editor", map[string]mcp.ServerConfig{"editor": {URL: editor.url}}); err != nil {
		t.Fatal(err)
	}
	if b.historyRole() == withoutEditor {
		t.Fatal("session transport missing from history despite a warm skill catalog")
	}
	_, bound, err := b.ext.AgentProfileWithMCP(roles.ExecutorID)
	if err != nil || bound == nil {
		t.Fatalf("executor services: %v", err)
	}
	for _, name := range []string{"host", "editor"} {
		if _, err := bound.InspectTool(name, "lookup"); err != nil {
			t.Fatal(err)
		}
	}
	before := b.toolbox.Registry
	cfg = b.Configuration()
	cfg.AutoCompactPercent = 65
	if err := b.ApplyConfiguration(cfg); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"host", "editor"} {
		if _, err := bound.InspectTool(name, "lookup"); err != nil {
			t.Errorf("%s disconnected on unrelated settings change: %v", name, err)
		}
	}
	if _, ok := b.Extensions().MCPHealth["editor"]; !ok {
		t.Error("session transport lost")
	}
	if b.toolbox.Registry != before {
		t.Error("unrelated settings recreated the entire tool registry")
	}
	cfg = b.Configuration()
	delete(cfg.MCPServers, "host")
	if err := b.ApplyConfiguration(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := bound.InspectTool("host", "lookup"); err == nil {
		t.Error("removed service stayed bound")
	}
	if _, err := bound.InspectTool("editor", "lookup"); err != nil {
		t.Errorf("independent session transport disrupted: %v", err)
	}
	cfg = b.Configuration()
	cfg.Workspaces = append(cfg.Workspaces, config.WorkspaceConfig{Path: t.TempDir(), Access: "read-only"})
	if err := b.ApplyConfiguration(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := bound.InspectTool("editor", "lookup"); err == nil || len(b.Extensions().MCPHealth) != 0 {
		t.Fatal("transport survived an authority change")
	}
}

func TestSettingsDoNotRetryFailedMCPWithoutExplicitReload(t *testing.T) {
	t.Chdir(t.TempDir())
	var calls atomic.Int32
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "not available", http.StatusBadRequest)
	}))
	defer failed.Close()
	b := newPersistTestBot(t)
	cfg := b.Configuration()
	cfg.MCPServers = map[string]config.MCPServerConfig{"offline": {Enabled: true, URL: failed.URL}}
	if err := b.ApplyConfiguration(cfg); err != nil {
		t.Fatal(err)
	}
	b.ext.AwaitMCPStartup(t.Context())
	initial := calls.Load()
	if initial == 0 || b.Extensions().MCPHealth["offline"].Status != mcp.StatusError {
		t.Fatal("fixture did not enter the error state")
	}
	base := b.Configuration()
	draft := base.Clone()
	draft.AutoCompactPercent = 65
	if err := b.ApplyConfigurationChanges(base, draft); err != nil {
		t.Fatal(err)
	}
	b.ext.AwaitMCPStartup(t.Context())
	if n := calls.Load(); n != initial {
		t.Errorf("settings retried failed service: %d → %d", initial, n)
	}
	b.RefreshExtensions()
	b.ext.AwaitMCPStartup(t.Context())
	if calls.Load() <= initial {
		t.Fatal("explicit reload did not retry failed service")
	}
}
