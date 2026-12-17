// Package extension composes roles, skills, hooks, agents, and MCP servers
// into one runtime owned by the bot.
package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/extension/a2a"
	"nekocode/extension/mcp"
	"nekocode/extension/roles"
	skill "nekocode/extension/skills"
	"nekocode/internal/config"
	"nekocode/internal/fs"
	logger "nekocode/internal/logging"
	"nekocode/protocol"
	"nekocode/tools"
	"nekocode/tools/capability"
)

// Manager is the public extension entry point. Child managers remain private
// so extension activation always follows one lifecycle.
type Manager struct {
	projectRoot    string
	setMCPEnabled  func(context.Context, string, bool, string) error
	packageRole    bool
	taskRole       func() protocol.TaskRoleScope
	roles          roles.Catalog
	mu             sync.Mutex
	ops            sync.Mutex
	skills         *skill.Manager
	workflows      []byte // immutable history input for the installed skill catalog
	a2a            *a2a.Manager
	mcp            *mcp.Manager
	commands       CommandRegistrar
	sessionConfigs map[string]map[string]mcp.ServerConfig // desired transports, serialized by ops
	tools          *tools.Registry
	hostMCP        []hostServer // sorted once on replacement
}

// Snapshot is the read-only state used by management views.
type Snapshot struct {
	Skills        []*skill.Skill
	LoadedSkills  map[string]bool
	MCPHealth     map[string]mcp.Health
	ConfiguredMCP []ConfiguredMCP
}

// Clone detaches a reusable view from the next reader during a reload.
func (s Snapshot) Clone() Snapshot {
	s.Skills = cloneSkills(s.Skills)
	s.LoadedSkills = maps.Clone(s.LoadedSkills)
	s.MCPHealth = maps.Clone(s.MCPHealth)
	s.ConfiguredMCP = cloneConfiguredMCP(s.ConfiguredMCP)
	return s
}

func cloneSkills(items []*skill.Skill) []*skill.Skill {
	out := make([]*skill.Skill, len(items))
	for i, item := range items {
		sk := *item
		sk.Files = slices.Clone(sk.Files)
		out[i] = &sk
	}
	return out
}

// MCPDefinition is a complete host choice. Disabled entries remain visible
// and never register a connection. Only the projection below reaches clients.
type MCPDefinition struct {
	Config   mcp.ServerConfig `json:"-"`
	Source   string
	Revision string `json:"-"`
	Enabled  bool
}

type hostServer struct {
	name string
	MCPDefinition
}

func (d *MCPDefinition) view(name string) ConfiguredMCP {
	return ConfiguredMCP{
		Name: name, Source: d.Source, Revision: d.Revision, Enabled: d.Enabled,
		URL: d.Config.URL, Command: d.Config.Command, Args: slices.Clone(d.Config.Args),
	}
}

// ConfiguredMCP describes a host definition without exposing environment secrets.
type ConfiguredMCP struct {
	Revision string `json:"-"`
	URL      string
	Name     string
	Source   string
	Command  string
	Args     []string
	Enabled  bool
}

func cloneConfiguredMCP(definitions []ConfiguredMCP) []ConfiguredMCP {
	out := slices.Clone(definitions)
	for i := range out {
		out[i].Args = slices.Clone(out[i].Args)
	}
	return out
}

// Config contains the shared dependencies used by extension modules.
type Config struct {
	SetMCPEnabled func(context.Context, string, bool, string) error
	PackageRole   bool
	SessionID     func() string
	TaskRole      func() protocol.TaskRoleScope
	Ask           protocol.QuestionFunc
	ProjectRoot   string
	Context       *ctxmgr.Manager
	Tools         *tools.Registry
	ContextWindow int
}

// New creates the unified extension manager.
func New(config Config) *Manager {
	root := config.ProjectRoot
	if root == "" {
		root, _ = os.Getwd()
	}
	m := &Manager{
		setMCPEnabled: config.SetMCPEnabled, projectRoot: root, packageRole: config.PackageRole, taskRole: config.TaskRole,
		skills:         skill.NewWithDirs(config.Context, config.Tools, config.ContextWindow, fs.NekocodeDirsAt(root, "skills")),
		mcp:            mcp.New(),
		sessionConfigs: make(map[string]map[string]mcp.ServerConfig),
		tools:          config.Tools,
	}
	// MCP tools reach the model through one constant-schema proxy registered
	// once here — adding/removing servers never changes the tool list, which
	// keeps the provider's cached prompt prefix stable.
	if !config.PackageRole {
		m.a2a = a2a.New(fs.NekocodeHome(), config.SessionID, config.Ask)
	}
	if !config.PackageRole && config.Tools != nil {
		config.Tools.RegisterWithOptions(&a2a.CatalogTool{Manager: m.a2a}, tools.RegistrationOptions{PlanAllowed: true})
		config.Tools.RegisterWithOptions(&a2a.TaskTool{Manager: m.a2a}, tools.RegistrationOptions{StandardOnly: true})
		config.Tools.RegisterWithOptions(&agentCatalogTool{manager: m}, tools.RegistrationOptions{CoordinatorAllowed: true})
		config.Tools.RegisterWithOptions(capability.New(m.mcp), tools.RegistrationOptions{
			ResolveTarget: capability.ResolveTarget,
		})
	}
	return m
}

// Reload discovers roles and skills and reconciles the full host catalog.
// Startup uses the same path. A reload also retries failed connections.
func (m *Manager) Reload(servers map[string]MCPDefinition) {
	m.reload(servers, true, false)
}

// ReloadSettings applies persisted settings. An authority change revokes
// session transports as well as host clients before restarting enabled hosts.
func (m *Manager) ReloadSettings(ctx context.Context, servers map[string]MCPDefinition, authorityChanged bool) {
	if m.a2a != nil {
		_ = m.a2a.Reload(ctx)
	}
	m.reload(servers, false, authorityChanged)
}

func (m *Manager) reload(servers map[string]MCPDefinition, retryFailed, revoke bool) {
	if m.packageRole {
		return
	}
	m.ops.Lock()
	defer m.ops.Unlock()
	m.mu.Lock()
	if revoke {
		for _, h := range m.mcp.Health() {
			m.mcp.Remove(h.Owner)
		}
		clear(m.sessionConfigs)
		m.hostMCP = nil
	}
	m.configureMCPLocked(servers, retryFailed)
	m.roles = roles.Discover(m.projectRoot)
	m.skills.Reload()
	m.workflows = nil
	m.mu.Unlock()
	m.publishSkills()
}

// Close stops managed MCP processes.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	// Closing the connection manager cancels staging. Drain the lifecycle
	// writer afterwards so it can finish disposing of uncommitted transports.
	m.mcp.Close()
	m.ops.Lock()
	clear(m.sessionConfigs)
	m.ops.Unlock()
}

// SetMCPAuthNotifier forwards the callback invoked when a browser
// authorization flow for a managed MCP server finishes.
func (m *Manager) SetMCPAuthNotifier(fn func(server, message string)) {
	m.mcp.SetAuthNotifier(fn)
}

// Snapshot returns all management state under one lock.
func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	definitions := make([]ConfiguredMCP, len(m.hostMCP))
	for i := range m.hostMCP {
		s := &m.hostMCP[i]
		definitions[i] = s.view(s.name)
	}
	return Snapshot{
		Skills:        cloneSkills(m.skills.List()),
		LoadedSkills:  m.skills.LoadedSet(),
		MCPHealth:     m.mcp.Health(),
		ConfiguredMCP: definitions,
	}
}

// LoadedSkills captures session markers without reading the MCP catalog.
func (m *Manager) LoadedSkills() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.skills.LoadedSet()
}

// Keep at most one small catalog per manager. Larger catalogs still
// contribute every byte to the receipt, without retaining a second copy.
const maxCachedWorkflowBytes = 1 << 20

func (m *Manager) workflowHistoryLocked() []byte {
	if m.workflows != nil {
		return m.workflows
	}
	selected := m.skills.List()
	names := make(map[string]string, len(selected))
	for _, sk := range selected {
		names[sk.Name] = skill.FormatForContext(sk)
	}
	var encoded bytes.Buffer
	_ = json.NewEncoder(&encoded).Encode(names)
	data := encoded.Bytes()
	if cap(data) <= maxCachedWorkflowBytes {
		m.workflows = data
	}
	return data
}

// WriteRoleHistory contributes the installed actor's extension inputs in
// receipt order. Only the immutable workflow text survives between calls.
// Connections and their login revisions must be checked for every receipt.
func (m *Manager) WriteRoleHistory(w io.Writer, binding *RoleBinding) error {
	m.mu.Lock()
	workflows := m.workflowHistoryLocked()
	var services *mcp.ToolSnapshot
	if binding != nil {
		services = binding.MCP
	} else {
		services = m.mcp.CaptureTools()
	}
	m.mu.Unlock()

	enc := json.NewEncoder(w)
	if binding != nil {
		if err := enc.Encode(binding.Always); err != nil {
			return err
		}
	}
	if err := enc.Encode(services.BindingDigest()); err != nil {
		return err
	}
	_, err := w.Write(workflows)
	return err
}

// Skill returns the compact command representation of one skill.
func (m *Manager) Skill(name string) (skill.Command, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sk, ok := m.skills.Get(name)
	if !ok {
		return skill.Command{}, false
	}
	return skill.Command{Name: sk.Name, Context: skill.FormatForContext(sk)}, true
}

// LoadSkill resolves an explicit user selection and marks the exact
// definition loaded before a refresh can publish a replacement.
func (m *Manager) LoadSkill(name string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sk, ok := m.skills.Get(name)
	if !ok {
		return "", false
	}
	m.skills.MarkLoaded(sk.Name)
	return skill.FormatForContext(sk), true
}

// The lifecycle writer serializes catalog changes. Do not hold mu while
// calling a host registrar, which may immediately use the supplied loader.
func (m *Manager) publishSkills() {
	if m.commands != nil {
		m.commands.RegisterSkills(m.skills.Names(), m.LoadSkill)
	}
}

// SetSessionSkills replaces the loaded markers in one operation and
// rebuilds the prompt list from the current registry, never from a draft.
func (m *Manager) SetSessionSkills(names []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.skills.ClearLoaded()
	for _, name := range names {
		m.skills.MarkLoaded(name)
	}
	m.skills.RefreshList()
}

// SetContextWindow keeps the workflow list within the active model's budget.
func (m *Manager) SetContextWindow(window int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.skills.SetContextWindow(window)
}

// SyncConfiguredMCP updates host connections and menus without reloading
// workflows or retrying unrelated failed servers.
func (m *Manager) SyncConfiguredMCP(servers map[string]MCPDefinition) {
	if m.packageRole {
		return
	}
	m.ops.Lock()
	defer m.ops.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.configureMCPLocked(servers, false)
}

func (m *Manager) configureMCPLocked(servers map[string]MCPDefinition, retryFailed bool) {
	health := m.mcp.Health()
	for i := range m.hostMCP {
		previous := &m.hostMCP[i]
		name := previous.name
		next := servers[name]
		h := health[name]
		if h.Owner != "config:"+name {
			continue
		}
		if !next.Enabled || retryFailed && h.Status == mcp.StatusError || !reflect.DeepEqual(previous.Config, next.Config) {
			m.mcp.Remove(h.Owner)
			delete(health, name)
		}
	}
	m.hostMCP = make([]hostServer, 0, len(servers))
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		server := servers[name]
		server.Config = server.Config.Clone()
		m.hostMCP = append(m.hostMCP, hostServer{name, server})
		owner := health[name].Owner
		if !server.Enabled || owner == "config:"+name {
			continue
		}
		if strings.HasPrefix(owner, "session:") {
			m.mcp.Remove(owner)
		}
		if err := m.mcp.AddBackground("config:"+name, name, server.Config); err != nil {
			logger.Log("config mcp %s: %v", name, err)
		}
	}
	m.restoreSessionMCPLocked(health, retryFailed)
}

// Keep transport definitions while a host owns the same name.
// Once that override disappears, restore only unoccupied names asynchronously.
func (m *Manager) restoreSessionMCPLocked(health map[string]mcp.Health, retryFailed bool) {
	for _, source := range slices.Sorted(maps.Keys(m.sessionConfigs)) {
		for name, cfg := range m.sessionConfigs[source] {
			id := sessionServerID(source, name)
			// Only retry a failed transport for which we hold the definition.
			if h := health[name]; retryFailed && h.Owner == id && h.Status == mcp.StatusError {
				m.mcp.Remove(id)
			}
			if m.mcp.Owner(name) != "" {
				continue
			}
			if err := m.mcp.AddBackground(id, name, cfg); err != nil {
				logger.Log("session mcp %s: %v", name, err)
			}
		}
	}
}

// Only the source needs escaping. The remaining suffix is the complete name.
func sessionServerID(source, name string) string {
	return "session:" + url.QueryEscape(source) + ":" + name
}

// ReplaceSessionMCPServers atomically replaces all transport-supplied MCP
// servers owned by source. Host-configured servers win name collisions.
func (m *Manager) ReplaceSessionMCPServers(ctx context.Context, source string, configs map[string]mcp.ServerConfig) error {
	if m.packageRole && len(configs) > 0 {
		return fmt.Errorf("active role does not declare transport-provided MCP connections")
	}
	m.ops.Lock()
	defer m.ops.Unlock()

	// The connection manager owns the live routing table. Derive the prior
	// registrations from this source's definitions, including shadowed ones.
	oldIDs := make([]string, 0, len(m.sessionConfigs[source]))
	for name := range m.sessionConfigs[source] {
		oldIDs = append(oldIDs, sessionServerID(source, name))
	}
	stored := make(map[string]mcp.ServerConfig, len(configs))
	for name, cfg := range configs {
		stored[name] = cfg.Clone().WithCredentialName(fmt.Sprintf("session/%d:%s/%s", len(source), source, name))
	}
	names := slices.Sorted(maps.Keys(stored))
	registrations := make([]mcp.Registration, 0, len(names))
	for _, name := range names {
		if owner := m.mcp.Owner(name); owner != "" && !strings.HasPrefix(owner, "session:") {
			logger.Log("extension: session MCP server %q skipped, host server already registered by %s", name, owner)
			continue
		}
		id := sessionServerID(source, name)
		registrations = append(registrations, mcp.Registration{ID: id, Name: name, Config: stored[name]})
	}
	// Never hold the management read lock across network startup.
	if err := m.mcp.Replace(ctx, oldIDs, registrations); err != nil {
		return err
	}
	for name, server := range stored {
		config.RegisterMCPCredentials(name, server.OAuthClientSecret, server.Env, server.Headers)
	}
	if len(configs) == 0 {
		delete(m.sessionConfigs, source)
	} else {
		m.sessionConfigs[source] = stored
	}
	return nil
}

func (m *Manager) MCPAuthorizationAction(name, action, revision string) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	if revision != "" {
		// All catalog writers hold ops.
		i, ok := slices.BinarySearchFunc(m.hostMCP, name, func(h hostServer, key string) int { return strings.Compare(h.name, key) })
		if !ok || !m.hostMCP[i].Enabled || m.hostMCP[i].Revision != revision || m.mcp.Owner(name) != "config:"+name {
			return fmt.Errorf("MCP %q 的菜单已过期，请重新打开 /mcp 并核对目标", name)
		}
	}
	return m.mcp.AuthorizationAction(name, action)
}

// ModelSkill enforces automatic invocation restrictions, including delegation.
func (m *Manager) ModelSkill(name string) (skill.Command, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sk, err := m.skills.ForModel(name)
	if err != nil {
		return skill.Command{}, err
	}
	return skill.Command{Name: sk.Name, Context: skill.FormatForContext(sk)}, nil
}

// MCPCapabilitySummary is a cheap live inventory for the main agent's runtime
// context. Do not include credentials, startup errors, or full tool schemas.
func (m *Manager) MCPCapabilitySummary() string {
	health := m.mcp.Health()
	if len(health) == 0 {
		return "No MCP servers configured."
	}
	names := slices.Sorted(maps.Keys(health))
	var out strings.Builder
	out.WriteString("Discover tools with capability(action=list); inspect a tool before calling it.\n")
	for i, name := range names {
		h := health[name]
		line := fmt.Sprintf("%q: %s, %d tools\n", name, h.Status, h.ToolCount)
		if out.Len()+len(line) > 8192 {
			fmt.Fprintf(&out, "%d more servers; use capability(action=list) for the complete inventory.\n", len(names)-i)
			break
		}
		out.WriteString(line)
	}
	return strings.TrimSpace(out.String())
}
