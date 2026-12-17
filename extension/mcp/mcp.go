// Package mcp implements MCP clients over stdio and Streamable HTTP with OAuth.
//
// Manager is the package entry point: it owns MCP server processes, health,
// and tool discovery. Tools reach the model exclusively through the
// constant-schema capability proxy (capability.go) so the provider-visible
// tool list never changes with MCP inventory.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"nekocode/protocol"
	"nekocode/tools/core"
)

// Server health statuses reported by Manager.Health.
const (
	StatusStarting     = "starting"
	StatusReady        = "ready"
	StatusError        = "error"
	StatusAuthRequired = "auth_required"
	StatusAuthorizing  = "authorizing"
)

// Health reports the runtime state of one managed server.
type Health struct {
	Remote    bool `json:"-"`
	AuthURL   string
	Owner     string
	Status    string
	Error     string
	ToolCount int
}

// server is a managed connection and the tools discovered on it.
type server struct {
	started     chan struct{} // closed after asynchronous startup publishes its result
	name        string
	client      *client
	tools       []toolDef // immutable after discovery
	cancel      context.CancelFunc
	status      string
	failure     string
	authorizing bool // a login awaiting its final notification
	lastAuthURL string
}

// Manager owns the lifecycle of every MCP server connection: spawning
// processes, performing the initialize handshake, and holding the tools for
// the capability proxy to route to. Servers have a stable owner ID separate
// from their user-facing name.
type Manager struct {
	mu           sync.Mutex
	servers      map[string]*server
	owners       map[string]string
	roleSources  bool
	authNotifier func(server, message string)
	ctx          context.Context
	cancel       context.CancelFunc
	closed       bool
	wg           sync.WaitGroup
}

// New creates an empty Manager that owns MCP server lifecycles.
func New() *Manager {
	return newManager(false)
}

// NewRoleManager uses the manifest's qualified service names for inspection.
func NewRoleManager() *Manager {
	return newManager(true)
}

func newManager(roleSources bool) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		roleSources: roleSources,
		servers:     make(map[string]*server),
		owners:      make(map[string]string),
		ctx:         ctx,
		cancel:      cancel,
	}
	if !roleSources {
		go m.watchAuthTransitions()
	}
	return m
}

// SetAuthNotifier registers a callback fired when an in-progress browser
// authorization finishes (successfully or not), so UIs can inform the user
// without them re-checking status. The callback must not call back into the
// Manager synchronously.
func (m *Manager) SetAuthNotifier(fn func(server, message string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.authNotifier = fn
}

// watchAuthTransitions publishes authorization links and final outcomes,
// including failures during discovery before a browser link exists.
func (m *Manager) watchAuthTransitions() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return
		}
		fn := m.authNotifier
		messages := make(map[string]string)
		if fn != nil {
			for _, s := range m.servers {
				if s.client.remote != nil {
					if text := s.authNotification(); text != "" {
						messages[s.name] = text
					}
				}
			}
		}
		m.mu.Unlock()
		for server, message := range messages {
			fn(server, message)
		}
	}
}

// Notifications belong to one connection. A new owner of the same short
// name cannot inherit either a browser link or a pending success message.
func (s *server) authNotification() string {
	state := s.health()
	switch state.Status {
	case StatusAuthorizing:
		s.authorizing = true
		if state.AuthURL != "" && s.lastAuthURL != state.AuthURL {
			s.lastAuthURL = state.AuthURL
			return s.name + " 授权链接（浏览器未打开时在本机打开）：\n" + state.AuthURL
		}
		return ""
	case StatusStarting:
		return ""
	}
	if !s.authorizing {
		return ""
	}
	s.authorizing = false
	s.lastAuthURL = ""
	switch state.Status {
	case StatusReady:
		return fmt.Sprintf("%s 授权成功 · %d 个工具", s.name, state.ToolCount)
	case StatusError:
		return fmt.Sprintf("%s 授权失败：%s", s.name, state.Error)
	case StatusAuthRequired:
		return fmt.Sprintf("%s 授权未完成，可在 /mcp 菜单重试", s.name)
	}
	return ""
}

// Replace atomically replaces oldIDs with registrations. Discovery and
// method selection must both succeed before any new servers become visible.
func (m *Manager) Replace(ctx context.Context, oldIDs []string, registrations []Registration) error {
	if err := m.validateRegistrations(registrations); err != nil {
		return err
	}
	m.mu.Lock()
	old := make(map[string]*server, len(oldIDs))
	for _, id := range oldIDs {
		old[id] = m.servers[id]
	}
	if err := m.validateReplacementLocked(old, registrations); err != nil {
		m.mu.Unlock()
		return err
	}
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()

	// Close staged clients on failure, or the displaced clients after commit.
	staged := make(map[string]*server, len(registrations))
	cleanup := staged
	defer func() {
		for _, s := range cleanup {
			if s != nil {
				_ = s.client.Close()
			}
		}
	}()
	for _, reg := range registrations {
		if err := ctx.Err(); err != nil {
			return err
		}
		s, err := reg.connect(ctx)
		if err != nil {
			return fmt.Errorf("start %s: %w", reg.Name, err)
		}
		staged[reg.ID] = s
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	// A replacement can race with another owner or an explicit reconnect.
	if err := m.validateReplacementLocked(old, registrations); err != nil {
		return err
	}
	for id := range old {
		m.detachLocked(id)
	}
	for id, s := range staged {
		m.servers[id] = s
		m.owners[s.name] = id
	}
	cleanup = old
	return nil
}

// Role and transport discovery never open a browser. Interactive login is
// a separate, explicit action on a host-managed connection.
func (r Registration) connect(ctx context.Context) (*server, error) {
	cfg := r.Config
	cfg.interactive = false
	cfg.authorizationScopes = nil
	c := newClient(r.Name, cfg)
	// Some transports retain request contexts. Cancel the client lifetime as
	// well as discovery if the caller or manager shuts down during Connect.
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defs, err := c.ListTools(ctx)
	stop()
	if err == nil && len(r.Methods) > 0 {
		defs, err = selectMethods(defs, r.Methods)
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return &server{name: r.Name, client: c, tools: defs, status: StatusReady}, nil
}

// Retain only declared methods, without keeping the full catalog alive.
func selectMethods(defs []toolDef, methods []string) ([]toolDef, error) {
	wanted := make(map[string]bool, len(methods))
	for _, name := range methods {
		wanted[name] = false
	}
	selected := make([]toolDef, 0, len(wanted))
	for _, def := range defs {
		found, ok := wanted[def.Name]
		if !ok {
			continue
		}
		if found {
			return nil, fmt.Errorf("duplicate method %q", def.Name)
		}
		selected = append(selected, def)
		wanted[def.Name] = true
	}
	for _, name := range methods {
		if !wanted[name] {
			return nil, fmt.Errorf("method %q unavailable", name)
		}
	}
	return selected, nil
}

// The batch is immutable during discovery. Check its shape only once,
// before doing I/O or holding the registry lock.
func (m *Manager) validateRegistrations(registrations []Registration) error {
	seenIDs := make(map[string]bool, len(registrations))
	seenNames := make(map[string]bool, len(registrations))
	for _, registration := range registrations {
		if m.roleSources && len(registration.Methods) == 0 {
			return fmt.Errorf("role server %q requires declared methods", registration.Name)
		}
		if !m.roleSources && registration.Methods != nil {
			return fmt.Errorf("method selection requires a role manager")
		}
		if registration.ID == "" || !protocol.ValidMCPServerName(registration.Name) {
			return fmt.Errorf("server registration requires an id and a valid name")
		}
		if seenIDs[registration.ID] {
			return fmt.Errorf("duplicate server id %q", registration.ID)
		}
		if seenNames[registration.Name] {
			return fmt.Errorf("duplicate server name %q", registration.Name)
		}
		seenIDs[registration.ID] = true
		seenNames[registration.Name] = true

	}
	return nil
}

// Only ownership and shutdown can change while servers are being staged.
func (m *Manager) validateReplacementLocked(old map[string]*server, registrations []Registration) error {
	if m.closed {
		return fmt.Errorf("manager is closed")
	}
	for id, expected := range old {
		if m.servers[id] != expected {
			return fmt.Errorf("server %q changed during replacement", id)
		}
	}
	for _, registration := range registrations {
		if _, exists := m.servers[registration.ID]; exists {
			if _, replacing := old[registration.ID]; !replacing {
				return fmt.Errorf("server id %q is already registered", registration.ID)
			}
		}
		if owner := m.owners[registration.Name]; owner != "" && owner != registration.ID {
			if _, replacing := old[owner]; !replacing {
				return fmt.Errorf("server name %q is already owned by %s", registration.Name, owner)
			}
		}
	}
	return nil
}

// AddBackground registers a server immediately and performs its process
// startup and tool discovery in the background. This keeps application startup
// independent from package runners and external MCP server latency.
func (m *Manager) AddBackground(id, name string, cfg ServerConfig) error {
	if m.roleSources {
		return fmt.Errorf("role servers require explicit method selection")
	}
	if id == "" || !protocol.ValidMCPServerName(name) {
		return fmt.Errorf("server registration requires an id and a valid name")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return fmt.Errorf("manager is closed")
	}
	if owner := m.owners[name]; owner != "" && owner != id {
		return fmt.Errorf("server name %q is already owned by %s", name, owner)
	}
	// A refresh of the same definition can keep the live login, including
	// its requested scopes. Other definitions always start passively.
	if s := m.servers[id]; s != nil && s.name == name && s.authorizing && s.status == StatusStarting && reflect.DeepEqual(s.client.config, cfg) {
		return nil
	}
	if previous := m.detachLocked(id); previous != nil {
		m.wg.Go(func() { _ = previous.client.Close() })
	}
	m.startLocked(id, name, cfg)
	return nil
}

func (m *Manager) startLocked(id, name string, cfg ServerConfig) {
	ctx, cancel := context.WithCancel(m.ctx)
	s := &server{name: name, client: newClient(name, cfg), cancel: cancel, status: StatusStarting, started: make(chan struct{}), authorizing: cfg.interactive}
	m.servers[id] = s
	m.owners[name] = id
	m.wg.Go(func() { m.startBackground(ctx, id, s) })
}

// AwaitStartup snapshots only the connections already starting. Never hold
// the registry lock while a client performs I/O or waits for authorization.
func (m *Manager) AwaitStartup(ctx context.Context) {
	// Initialization and tool discovery each get one RPC window. A shorter
	// caller deadline still wins. All servers start concurrently.
	ctx, cancel := context.WithTimeout(ctx, 2*defaultRequestTimeout)
	defer cancel()
	m.mu.Lock()
	var pending []chan struct{}
	for _, s := range m.servers {
		if s.started != nil && s.status == StatusStarting {
			pending = append(pending, s.started)
		}
	}
	m.mu.Unlock()
	for _, ready := range pending {
		select {
		case <-ready:
		case <-ctx.Done():
			return
		}
	}
}

func (m *Manager) startBackground(ctx context.Context, id string, s *server) {
	defer close(s.started)

	defs, err := s.client.ListTools(ctx)
	if err != nil {
		_ = s.client.Close()
	}

	m.mu.Lock()
	if m.servers[id] != s {
		m.mu.Unlock()
		_ = s.client.Close()
		return
	}
	if err != nil {
		s.status, s.failure = StatusError, err.Error()
	} else {
		s.tools, s.status = defs, StatusReady
	}
	m.mu.Unlock()
}

// Remove stops the server owned by id. Its tools disappear from the
// capability proxy's routing (the provider-visible schema is unaffected).
func (m *Manager) Remove(id string) {
	m.mu.Lock()
	s := m.detachLocked(id)
	if s == nil {
		m.mu.Unlock()
		return
	}
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()
	_ = s.client.Close()
}

// Close stops every managed server.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.cancel()
	servers := make([]*server, 0, len(m.servers))
	for _, s := range m.servers {
		servers = append(servers, s)
		if s.cancel != nil {
			s.cancel()
		}
	}
	clear(m.servers)
	clear(m.owners)
	m.mu.Unlock()

	for _, s := range servers {
		_ = s.client.Close()
	}
	m.wg.Wait()
}

// Health returns a snapshot of per-server health keyed by server name.
func (m *Manager) Health() map[string]Health {
	m.mu.Lock()
	defer m.mu.Unlock()
	health := make(map[string]Health, len(m.servers))
	for id, s := range m.servers {
		h := s.health()
		h.Owner = id
		health[s.name] = h
	}
	return health
}

// Caller holds the manager lock. An OAuth challenge can change availability
// after discovery, so menus and capability checks must consult the same state.
func (s *server) health() Health {
	h := Health{Status: s.status, Error: s.failure, Remote: s.client.remote != nil}
	if s.status == StatusReady {
		h.ToolCount = len(s.tools)
	}
	if h.Remote {
		if status, uri := s.client.remote.auth.state(); status != "" {
			h.Status, h.AuthURL = status, uri
		}
	}
	return h
}

func (s *server) ready() bool { return s != nil && s.health().Status == StatusReady }

// AuthorizationAction starts a fresh connection without blocking the caller
// on browser interaction. Logout cancels any pending flow before erasing tokens.
func (m *Manager) AuthorizationAction(name, action string) error {
	if m.roleSources {
		return fmt.Errorf("use role mcp-login for role connections")
	}
	m.mu.Lock()
	id := m.owners[name]
	s := m.servers[id]
	if s == nil || s.client.remote == nil {
		m.mu.Unlock()
		return fmt.Errorf("remote MCP server %q not found", name)
	}
	cfg := s.client.config
	switch action {
	case "login":
		if s.client.remote.auth.oauthClient == nil {
			m.mu.Unlock()
			return errOAuthRequiresSecureEndpoint
		}
		cfg.interactive = true
		cfg.authorizationScopes = s.client.remote.auth.authorizationScopes()
	case "logout", "cancel":
	default:
		m.mu.Unlock()
		return fmt.Errorf("unknown MCP authorization action %q", action)
	}
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()

	// Finish any pending token callback before deleting credentials. Closing
	// the previous client must not block readers or resurrect a replaced owner.
	_ = s.client.Close()
	if action == "logout" {
		if err := forgetCredential(name, cfg); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.servers[id] != s {
		return fmt.Errorf("MCP server %q changed during authorization", name)
	}
	m.detachLocked(id)
	m.startLocked(id, name, cfg)
	return nil
}

// HasStoredCredential reports whether name is a remote server with a locally
// saved OAuth credential — i.e. whether logout has anything to remove. stdio
// servers and never-authorized remotes have none, so UIs can omit logout.
func (m *Manager) HasStoredCredential(name string) bool {
	m.mu.Lock()
	s := m.servers[m.owners[name]]
	if s == nil {
		m.mu.Unlock()
		return false
	}
	cfg := s.client.config
	m.mu.Unlock()
	if cfg.URL == "" {
		// stdio servers never hold OAuth credentials.
		return false
	}
	path, err := credentialPath(name, cfg)
	if err != nil {
		return false
	}
	if _, err := os.Stat(path); err != nil {
		return false
	}
	return true
}

// Owner reports the owner id that registered the server with this name, or
// an empty string when the name is unused.
func (m *Manager) Owner(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.owners[name]
}

func (m *Manager) detachLocked(id string) *server {
	s, ok := m.servers[id]
	if !ok {
		return nil
	}

	if s.cancel != nil {
		s.cancel()
	}
	delete(m.servers, id)
	if m.owners[s.name] == id {
		delete(m.owners, s.name)
	}
	return s
}

// ListCapabilities renders the available servers and their tools in a
// compact, stable form for the model.
func (m *Manager) ListCapabilities() string {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.servers) == 0 {
		return "No MCP servers configured."
	}
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(m.owners)) {
		s := m.servers[m.owners[name]]
		h := s.health()
		if h.Status != StatusReady {
			fmt.Fprintf(&b, "%s (%s%s)\n", name, h.Status, healthErrorSuffix(h))
			continue
		}
		fmt.Fprintf(&b, "%s:\n", name)
		tools := make([]string, 0, len(s.tools))
		for _, tool := range s.tools {
			tools = append(tools, toolLine(tool))
		}
		slices.Sort(tools)
		for _, line := range tools {
			b.WriteString("  ")
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func healthErrorSuffix(h Health) string {
	if h.Error == "" {
		return ""
	}
	return ": " + h.Error
}

func toolLine(def toolDef) string {
	desc := strings.Join(strings.Fields(def.Description), " ")
	const maxDesc = 80
	if len([]rune(desc)) > maxDesc {
		desc = string([]rune(desc)[:maxDesc]) + "…"
	}
	if desc == "" {
		return "- " + def.Name
	}
	return fmt.Sprintf("- %s — %s", def.Name, desc)
}

// InspectTool returns one tool's full description and input schema.
func (m *Manager) InspectTool(serverName, toolName string) (string, error) {
	_, def, err := m.findTool(serverName, toolName)
	if err != nil {
		return "", err
	}
	return m.describeTool(serverName, def)
}

func (m *Manager) targetName(serverName, method string) string {
	if m.roleSources {
		return core.MCPRoleTargetName(serverName, method)
	}
	return core.MCPTargetName(serverName, method)
}

func (m *Manager) describeTool(serverName string, def toolDef) (string, error) {
	var b strings.Builder
	fmt.Fprintln(&b, m.targetName(serverName, def.Name))
	if def.Description != "" {
		b.WriteString(def.Description)
		b.WriteString("\n")
	}
	schema, err := json.MarshalIndent(def.InputSchema, "", "  ")
	if err != nil {
		return "", err
	}
	b.Write(schema)
	return b.String(), nil
}

// CallServerTool invokes a tool on a ready server.
func (m *Manager) CallServerTool(ctx context.Context, serverName, toolName string, args map[string]any) (string, error) {
	client, def, err := m.findTool(serverName, toolName)
	if err != nil {
		return "", err
	}
	return m.callTool(ctx, client, def.Name, args)
}

func (m *Manager) callTool(ctx context.Context, client *client, method string, args map[string]any) (string, error) {
	result, err := client.CallTool(ctx, method, args)
	if errors.Is(err, errStdioRebind) {
		m.mu.Lock()
		if s := m.servers[m.owners[client.name]]; s != nil && s.client == client {
			s.status, s.failure = StatusError, err.Error()
		}
		m.mu.Unlock()
	}
	return result, err
}

func (s *server) method(name string) *toolDef {
	for i := range s.tools {
		if s.tools[i].Name == name {
			return &s.tools[i]
		}
	}
	return nil
}

// findTool resolves a server.tool pair to its client and definition.
func (m *Manager) findTool(serverName, toolName string) (*client, toolDef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.servers[m.owners[serverName]]
	if s == nil {
		return nil, toolDef{}, fmt.Errorf("unknown MCP server %q", serverName)
	}
	h := s.health()
	switch h.Status {
	case StatusStarting:
		return nil, toolDef{}, fmt.Errorf("server %q is still starting", serverName)
	case StatusReady:
		if def := s.method(toolName); def != nil {
			return s.client, *def, nil
		}
		return nil, toolDef{}, fmt.Errorf("server %q has no tool %q", serverName, toolName)
	default:
		return nil, toolDef{}, fmt.Errorf("server %q is in %s state%s", serverName, h.Status, healthErrorSuffix(h))
	}
}
