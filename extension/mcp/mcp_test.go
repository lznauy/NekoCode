package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func replaceTestServer(ctx context.Context, m *Manager, id, name string, cfg ServerConfig, methods ...string) error {
	return m.Replace(ctx, []string{id}, []Registration{{ID: id, Name: name, Config: cfg, Methods: methods}})
}

func TestManagerStartupDoesNotHoldLock(t *testing.T) {
	for _, mode := range []string{"session", "role"} {
		t.Run(mode, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				once.Do(func() { close(started) })
				<-release
				http.Error(w, "stopped", http.StatusServiceUnavailable)
			}))
			defer server.Close()

			m := newManager(mode == "role")
			defer m.Close()
			ctx, cancel := context.WithCancel(context.Background())
			result := make(chan error, 1)
			go func() {
				if mode == "role" {
					result <- replaceTestServer(ctx, m, "user/slow", "user/slow", ServerConfig{URL: server.URL}, "read")
					return
				}
				result <- m.Replace(ctx, nil, []Registration{{ID: "session:test:slow", Name: "slow", Config: ServerConfig{URL: server.URL}}})
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				cancel()
				close(release)
				t.Fatal("remote startup did not begin")
			}
			healthDone := make(chan struct{})
			go func() { m.Health(); close(healthDone) }()
			select {
			case <-healthDone:
			case <-time.After(200 * time.Millisecond):
				cancel()
				close(release)
				t.Fatal("Health blocked behind remote replacement startup")
			}
			cancel()
			close(release)
			if err := <-result; err == nil || len(m.Health()) != 0 {
				t.Fatalf("cancelled startup left a registration: %v, %v", err, m.Health())
			}
		})
	}
}

func TestManagerCloseStopsStagedRemoteReplacement(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	releaseRequests := func() { releaseOnce.Do(func() { close(release) }) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		startOnce.Do(func() { close(started) })
		<-release
	}))
	defer func() {
		releaseRequests()
		server.Close()
	}()

	m := New()
	result := make(chan error, 1)
	go func() {
		result <- m.Replace(context.Background(), nil, []Registration{{ID: "session:test:slow", Name: "slow", Config: ServerConfig{URL: server.URL}}})
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		m.Close()
		t.Fatal("remote startup did not begin")
	}
	m.Close()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("replacement succeeded after manager close")
		}
	case <-time.After(2 * time.Second):
		releaseRequests()
		t.Fatal("replacement did not finish after manager close")
	}
}

func TestManagerAddServer(t *testing.T) {
	mockTools := []toolDef{
		{Name: "alpha", Description: "tool alpha", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "beta", Description: "tool beta", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
	cmd, cleanup := startMockMCP(t, mockTools)
	defer cleanup()

	m := New()
	if err := replaceTestServer(context.Background(), m, "plugin:p:srv", "srv", ServerConfig{Command: cmd.Path}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	list := m.ListCapabilities()
	for _, want := range []string{"srv:", "- alpha", "- beta"} {
		if !strings.Contains(list, want) {
			t.Fatalf("capabilities missing %q: %s", want, list)
		}
	}

	h := m.Health()["srv"]
	if h.Status != StatusReady || h.ToolCount != 2 {
		t.Errorf("health = %+v, want ready with 2 tools", h)
	}

	m.Close()
	if got := m.ListCapabilities(); got != "No MCP servers configured." {
		t.Fatalf("after close, list = %q", got)
	}
}

func TestManagerAddServerStartFailure(t *testing.T) {
	m := New()
	if err := replaceTestServer(context.Background(), m, "config:bad", "bad", ServerConfig{Command: "/nonexistent-mcp-server"}); err == nil {
		t.Fatal("Add should fail for a missing command")
	}

	if _, ok := m.Health()["bad"]; ok {
		t.Fatal("failed synchronous server leaked health state")
	}
	if owner := m.Owner("bad"); owner != "" {
		t.Fatalf("failed synchronous server retained owner %q", owner)
	}
}

func TestManagerRemoveServer(t *testing.T) {
	cmd, cleanup := startMockMCP(t, []toolDef{
		{Name: "alpha", InputSchema: json.RawMessage(`{"type":"object"}`)},
	})
	defer cleanup()

	m := New()
	if err := replaceTestServer(context.Background(), m, "plugin:p:srv", "srv", ServerConfig{Command: cmd.Path}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	m.Remove("plugin:p:srv")
	if _, ok := m.Health()["srv"]; ok {
		t.Error("health should be cleared after RemoveServer")
	}
	if _, err := m.CallServerTool(context.Background(), "srv", "alpha", nil); err == nil {
		t.Fatal("removed server must not route calls")
	}

	// Removing an unknown server is a no-op.
	m.Remove("plugin:p:srv")
}

func TestManagerReAddReplacesTools(t *testing.T) {
	// First generation exposes alpha+beta; second exposes only gamma.
	cmd1, cleanup1 := startMockMCP(t, []toolDef{
		{Name: "alpha", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "beta", InputSchema: json.RawMessage(`{"type":"object"}`)},
	})
	defer cleanup1()
	cmd2, cleanup2 := startMockMCP(t, []toolDef{
		{Name: "gamma", InputSchema: json.RawMessage(`{"type":"object"}`)},
	})
	defer cleanup2()

	m := New()
	if err := replaceTestServer(context.Background(), m, "plugin:p:srv", "srv", ServerConfig{Command: cmd1.Path}); err != nil {
		t.Fatalf("first Add: %v", err)
	}
	if err := replaceTestServer(context.Background(), m, "plugin:p:srv", "srv", ServerConfig{Command: cmd2.Path}); err != nil {
		t.Fatalf("second Add: %v", err)
	}

	list := m.ListCapabilities()
	if !strings.Contains(list, "- gamma") || strings.Contains(list, "- alpha") {
		t.Fatalf("re-added server tools = %s, want only gamma", list)
	}
}

func TestManagerReplaceIsAtomic(t *testing.T) {
	oldCmd, cleanupOld := startMockMCP(t, []toolDef{{Name: "old", InputSchema: json.RawMessage(`{"type":"object"}`)}})
	defer cleanupOld()
	newCmd, cleanupNew := startMockMCP(t, []toolDef{{Name: "new", InputSchema: json.RawMessage(`{"type":"object"}`)}})
	defer cleanupNew()

	m := New()
	defer m.Close()
	if err := replaceTestServer(context.Background(), m, "session:acp:old", "old", ServerConfig{Command: oldCmd.Path}); err != nil {
		t.Fatal(err)
	}
	err := m.Replace(context.Background(), []string{"session:acp:old"}, []Registration{
		{ID: "session:acp:new", Name: "new", Config: ServerConfig{Command: newCmd.Path}},
		{ID: "session:acp:bad", Name: "bad", Config: ServerConfig{Command: "/nonexistent-mcp-server"}},
	})
	if err == nil {
		t.Fatal("replacement with a broken server succeeded")
	}
	if _, err := m.CallServerTool(context.Background(), "old", "old", nil); err != nil {
		t.Fatalf("old server was lost after failed replacement: %v", err)
	}
	if _, exists := m.Health()["new"]; exists {
		t.Fatal("staged server leaked into live health state")
	}
}

func TestManagerReplaceCancellationLeavesOldSet(t *testing.T) {
	oldCmd, cleanupOld := startMockMCP(t, []toolDef{{Name: "old", InputSchema: json.RawMessage(`{"type":"object"}`)}})
	defer cleanupOld()
	slowCmd, cleanupSlow := startMockMCPWithDelay(t, nil, 5*time.Second)
	defer cleanupSlow()

	m := New()
	defer m.Close()
	if err := replaceTestServer(context.Background(), m, "session:acp:old", "old", ServerConfig{Command: oldCmd.Path}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := m.Replace(ctx, []string{"session:acp:old"}, []Registration{
		{ID: "session:acp:slow", Name: "slow", Config: ServerConfig{Command: slowCmd.Path}},
	})
	if err == nil || !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) {
		t.Fatalf("Replace error = %v, want deadline exceeded", err)
	}
	if _, err := m.CallServerTool(context.Background(), "old", "old", nil); err != nil {
		t.Fatalf("old server was lost after cancellation: %v", err)
	}
}

func TestManagerRejectsDuplicateNameFromDifferentOwner(t *testing.T) {
	cmd1, cleanup1 := startMockMCP(t, []toolDef{
		{Name: "alpha", InputSchema: json.RawMessage(`{"type":"object"}`)},
	})
	defer cleanup1()
	cmd2, cleanup2 := startMockMCP(t, []toolDef{
		{Name: "beta", InputSchema: json.RawMessage(`{"type":"object"}`)},
	})
	defer cleanup2()

	m := New()
	if err := replaceTestServer(context.Background(), m, "plugin:p:srv", "srv", ServerConfig{Command: cmd1.Path}); err != nil {
		t.Fatalf("add plugin server: %v", err)
	}
	if err := replaceTestServer(context.Background(), m, "config:srv", "srv", ServerConfig{Command: cmd2.Path}); err == nil {
		t.Fatal("duplicate display name should be rejected")
	}

	// Removing an owner that never started must not affect the active server.
	m.Remove("config:srv")
	if _, err := m.CallServerTool(context.Background(), "srv", "alpha", nil); err != nil {
		t.Fatalf("active server broken by removing a non-owner: %v", err)
	}
}

func TestManagerClose(t *testing.T) {
	cmd, cleanup := startMockMCP(t, []toolDef{
		{Name: "alpha", InputSchema: json.RawMessage(`{"type":"object"}`)},
	})
	defer cleanup()

	m := New()
	if err := replaceTestServer(context.Background(), m, "config:a", "a", ServerConfig{Command: cmd.Path}); err != nil {
		t.Fatalf("Add a: %v", err)
	}
	// Failed synchronous starts roll back immediately; Close remains safe.
	_ = replaceTestServer(context.Background(), m, "config:bad", "bad", ServerConfig{Command: "/nonexistent-mcp-server"})

	m.Close()
	if len(m.Health()) != 0 {
		t.Errorf("health should be empty, got %v", m.Health())
	}
}

func TestManagerAddBackgroundDoesNotWaitForServer(t *testing.T) {
	cmd, cleanup := startMockMCPWithDelay(t, []toolDef{
		{Name: "alpha", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}, 300*time.Millisecond)
	defer cleanup()

	m := New()
	defer m.Close()
	start := time.Now()
	if err := m.AddBackground("config:slow", "slow", ServerConfig{Command: cmd.Path}); err != nil {
		t.Fatalf("AddBackground: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("AddBackground blocked for %s", elapsed)
	}
	if h := m.Health()["slow"]; h.Status != StatusStarting {
		t.Fatalf("initial health = %+v, want starting", h)
	}
	if _, err := m.CallServerTool(context.Background(), "slow", "alpha", nil); err == nil || !strings.Contains(err.Error(), "still starting") {
		t.Fatalf("call while starting error = %v", err)
	}

	canceled, stop := context.WithCancel(t.Context())
	stop()
	m.AwaitStartup(canceled)
	if m.Health()["slow"].Status != StatusStarting {
		t.Fatal("cancellation waited for startup")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	m.AwaitStartup(ctx)
	if h := m.Health()["slow"]; h.Status != StatusReady || h.ToolCount != 1 {
		t.Fatalf("startup not published: %+v", h)
	}
}

func TestManagerAddBackgroundRecordsFailure(t *testing.T) {
	m := New()
	defer m.Close()
	if err := m.AddBackground("config:bad", "bad", ServerConfig{Command: "/nonexistent-mcp-server"}); err != nil {
		t.Fatalf("AddBackground: %v", err)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		h := m.Health()["bad"]
		if h.Status == StatusError {
			if h.Error == "" {
				t.Fatal("error health should include a message")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server failure was not recorded: %+v", m.Health()["bad"])
}

func TestManagerCloseCancelsBackgroundStartup(t *testing.T) {
	cmd, cleanup := startMockMCPWithDelay(t, nil, 5*time.Second)
	defer cleanup()

	m := New()
	if err := m.AddBackground("config:slow", "slow", ServerConfig{Command: cmd.Path}); err != nil {
		t.Fatalf("AddBackground: %v", err)
	}
	start := time.Now()
	m.Close()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Close waited too long for background startup: %s", elapsed)
	}
	if len(m.Health()) != 0 {
		t.Fatalf("health after Close = %v, want empty", m.Health())
	}
}

func TestLoginStaysWithOneActiveConnection(t *testing.T) {
	for _, change := range []string{"same definition", "project shadows user", "failed startup"} {
		t.Run(change, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				once.Do(func() { close(started) })
				<-release
				http.Error(w, "offline", http.StatusServiceUnavailable)
			}))
			defer endpoint.Close()
			m := New()
			defer m.Close()
			var unblock sync.Once
			finish := func() { unblock.Do(func() { close(release) }) }
			defer finish()
			const id = "config:docs"
			cfg := ServerConfig{URL: endpoint.URL, authorizationScopes: []string{"docs.read"}}.WithCredentialName("user/docs")
			c := newClient("docs", cfg)
			m.mu.Lock()
			m.servers[id] = &server{name: "docs", client: c, status: StatusReady}
			m.owners["docs"] = id
			m.mu.Unlock()
			if err := m.AuthorizationAction("docs", "login"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("login never started")
			}
			m.mu.Lock()
			login := m.servers[id]
			m.mu.Unlock()
			if scopes := login.client.remote.auth.authorizationScopes(); len(scopes) != 1 || scopes[0] != "docs.read" || login.client.config.interactive || len(login.client.config.authorizationScopes) > 0 {
				t.Fatalf("unexpected login scopes or retained launch options: %v", scopes)
			}
			next := c.config
			switch change {
			case "project shadows user":
				next = next.WithCredentialName("project/docs")
			case "failed startup":
				finish()
				m.AwaitStartup(t.Context())
			}
			if err := m.AddBackground(id, "docs", next); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			live := m.servers[id]
			if change == "same definition" {
				if live != login || !live.authorizing {
					t.Fatal("refresh interrupted the active login")
				}
			} else if live == login || live.authorizing || live.client.config.credentialName != next.credentialName {
				t.Fatal("new connection inherited the previous login")
			}
		})
	}
}

func TestManagerRemoveClosesOutsideLock(t *testing.T) {
	m := New()
	defer m.Close()
	closing := make(chan struct{})
	old := &server{name: "test", client: &client{}, cancel: func() { close(closing) }}
	m.servers["id"] = old
	m.owners["test"] = "id"
	m.servers["id"].status = StatusReady
	old.client.mu.Lock()
	removed := make(chan struct{})
	go func() { m.Remove("id"); close(removed) }()
	var release sync.Once
	defer func() { release.Do(old.client.mu.Unlock); <-removed }()
	select {
	case <-closing:
	case <-time.After(time.Second):
		t.Fatal("removal did not begin")
	}
	replacement := &server{name: "test", client: &client{}}
	responsive := make(chan struct{})
	go func() {
		m.Health()
		m.mu.Lock()
		m.servers["id"] = replacement
		m.owners["test"] = "id"
		m.servers["id"].status = StatusReady
		m.mu.Unlock()
		close(responsive)
	}()
	select {
	case <-responsive:
	case <-time.After(time.Second):
		t.Fatal("manager lock held while waiting for client close")
	}
	release.Do(old.client.mu.Unlock)
	<-removed
	m.mu.Lock()
	current := m.servers["id"]
	m.mu.Unlock()
	if current != replacement || m.Owner("test") != "id" {
		t.Fatal("old removal changed the replacement registration")
	}
}

func TestManagerCloseWaitsForDetachedClient(t *testing.T) {
	m := New()
	closing := make(chan struct{})
	old := &server{name: "test", client: &client{}, cancel: func() { close(closing) }}
	m.servers["id"] = old
	m.owners["test"] = "id"
	old.client.mu.Lock()
	var release sync.Once
	removed := make(chan struct{})
	go func() { m.Remove("id"); close(removed) }()
	defer func() { release.Do(old.client.mu.Unlock); <-removed; m.Close() }()
	select {
	case <-closing:
	case <-time.After(time.Second):
		t.Fatal("removal did not begin")
	}
	closed := make(chan struct{})
	go func() { m.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("manager closed before detached client finished")
	case <-time.After(100 * time.Millisecond):
	}
	release.Do(old.client.mu.Unlock)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("manager did not finish closing")
	}
}

func TestRoleReplacementKeepsOldMethodsUntilValidated(t *testing.T) {
	m := NewRoleManager()
	defer m.Close()
	const name = "user/docs"
	original, cleanup := startMockMCP(t, []toolDef{{Name: "read"}, {Name: "write"}})
	defer cleanup()
	cfg := ServerConfig{Command: original.Path}
	if err := replaceTestServer(t.Context(), m, name, name, cfg, "read"); err != nil {
		t.Fatal(err)
	}
	captured := m.CaptureTools()
	ambiguous, cleanup := startMockMCP(t, []toolDef{{Name: "read"}, {Name: "read"}})
	defer cleanup()
	for _, tc := range []struct {
		cfg     ServerConfig
		methods []string
	}{
		{cfg, nil},
		{cfg, []string{"write", "missing"}},
		{ServerConfig{Command: ambiguous.Path}, []string{"read"}},
	} {
		if err := replaceTestServer(t.Context(), m, name, name, tc.cfg, tc.methods...); err == nil {
			t.Fatalf("invalid methods accepted: %v", tc.methods)
		}
		if _, err := captured.InspectTool(name, "read"); err != nil || m.Health()[name].ToolCount != 1 {
			t.Fatalf("failed discovery displaced original methods: %v", err)
		}
	}
	if err := m.AddBackground(name, name, cfg); err == nil {
		t.Fatal("role reconnected without method selection")
	}
}

func TestRegistrationPreservesConnectionIdentity(t *testing.T) {
	m := New()
	defer m.Close()
	cfg := ServerConfig{Command: "/missing-test-mcp-command", Args: []string{"one"}, Env: map[string]string{"MODE": "read"}, Headers: map[string]string{"X-Team": "alpha"}}
	for _, name := range []string{" padded", "padded ", "invalid\x00key"} {
		if err := m.AddBackground("bad", name, cfg); err == nil {
			t.Errorf("accepted ambiguous registration %q", name)
		}
		err := m.Replace(t.Context(), nil, []Registration{{ID: "other", Name: name, Config: cfg}})
		if err == nil || !strings.Contains(err.Error(), "name") {
			t.Errorf("replacement tried invalid name %q: %v", name, err)
		}
	}
	if len(m.Health()) != 0 {
		t.Error("malformed registrations changed live inventory")
	}
	if err := m.AddBackground("ok", "two words", cfg); err != nil {
		t.Fatal(err)
	}
	m.AwaitStartup(t.Context())
	cfg.Args[0], cfg.Env["MODE"], cfg.Headers["X-Team"] = "two", "write", "beta"
	m.mu.Lock()
	stored := m.servers["ok"].client.config
	m.mu.Unlock()
	if stored.Args[0] != "one" || stored.Env["MODE"] != "read" || stored.Headers["X-Team"] != "alpha" {
		t.Error("caller modified the live connection definition after registration")
	}
}
