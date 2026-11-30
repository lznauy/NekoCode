// Package extension composes roles, skills, hooks, agents, and MCP servers
// into one runtime owned by the bot.
package extension

import (
	"context"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"

	"nekocode/bot/command"
	"nekocode/bot/config"
	ctxmgr "nekocode/bot/contextmgr"
	"nekocode/bot/extension/a2a"
	"nekocode/bot/extension/mcp"
	"nekocode/bot/extension/roles"
	"nekocode/bot/extension/skill"
	"nekocode/bot/extension/tool"
	"nekocode/bot/extension/tool/builtin/capability"
	"nekocode/logger"
	"nekocode/protocol"
	"nekocode/util/fs"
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
	a2a            *a2a.Manager
	mcp            *mcp.Manager
	commands       *command.Handler
	sessionMCP     map[string][]string
	sessionConfigs map[string]map[string]mcp.ServerConfig
	tools          *tools.Registry
	configMCP      map[string]mcp.ServerConfig
	configuredMCP  []ConfiguredMCP
}

// Snapshot is the read-only state used by management views.
type Snapshot struct {
	Skills        []*skill.Skill
	LoadedSkills  map[string]bool
	MCPHealth     map[string]mcp.Health
	ConfiguredMCP []ConfiguredMCP
}

// ConfiguredMCP describes a host definition without exposing environment secrets.
type ConfiguredMCP struct {
	Target   string `json:"-"`
	Revision string `json:"-"`
	URL      string
	Name     string
	Source   string
	Command  string
	Args     []string
	Enabled  bool
}

func cloneConfiguredMCP(definitions []ConfiguredMCP) []ConfiguredMCP {
	out := make([]ConfiguredMCP, len(definitions))
	copy(out, definitions)
	for i := range out {
		out[i].Args = append([]string(nil), out[i].Args...)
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
		sessionMCP:     make(map[string][]string),
		sessionConfigs: make(map[string]map[string]mcp.ServerConfig),
		tools:          config.Tools,
		configMCP:      make(map[string]mcp.ServerConfig),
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

// Load discovers standalone roles and skills.
func (m *Manager) Load() {
	if m.packageRole {
		return
	}
	m.ops.Lock()
	defer m.ops.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()

	m.roles = roles.Discover(m.projectRoot)
	m.skills.Load()
	m.syncSkillCommandsLocked()
}

// Reload rescans roles and skills.
func (m *Manager) Reload() {
	m.reload(nil, nil)
}

// ReloadWithMCP applies the effective host configuration, then reloads roles
// and skills. Unchanged host servers and unrelated transport servers survive.
func (m *Manager) ReloadWithMCP(configs map[string]mcp.ServerConfig) {
	m.ReloadWithMCPDefinitions(configs, nil)
}

// ReloadWithMCPDefinitions applies runtime configs and their user-visible
// definitions in one publication. Definitions include disabled workspace
// entries that intentionally have no runtime health record.
func (m *Manager) ReloadWithMCPDefinitions(configs map[string]mcp.ServerConfig, definitions []ConfiguredMCP) {
	if configs == nil {
		configs = make(map[string]mcp.ServerConfig)
	}
	m.reload(configs, definitions)
}

func (m *Manager) reload(configs map[string]mcp.ServerConfig, definitions []ConfiguredMCP) {
	if m.packageRole {
		return
	}
	m.ops.Lock()
	defer m.ops.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()

	m.roles = roles.Discover(m.projectRoot)
	if configs != nil {
		m.configureMCPLocked(configs, true)
		m.configuredMCP = cloneConfiguredMCP(definitions)
	}
	m.skills.Reload()
	m.syncSkillCommandsLocked()
	m.restoreSessionMCPLocked()
}

// Close stops managed MCP processes.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.ops.Lock()
	defer m.ops.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mcp.Close()
}

// SetMCPAuthNotifier forwards the callback invoked when a browser
// authorization flow for a managed MCP server finishes.
func (m *Manager) SetMCPAuthNotifier(fn func(server, message string)) {
	m.mcp.SetAuthNotifier(fn)
}

// SetConfiguredMCPDefinitions publishes host definitions used by management
// commands. Runtime configs alone omit disabled entries and their source.
func (m *Manager) SetConfiguredMCPDefinitions(definitions []ConfiguredMCP) {
	m.mu.Lock()
	m.configuredMCP = cloneConfiguredMCP(definitions)
	m.mu.Unlock()
}

// Snapshot returns all management state under one lock.
func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Snapshot{
		Skills:        m.skills.List(),
		LoadedSkills:  m.skills.LoadedSet(),
		MCPHealth:     m.mcp.Health(),
		ConfiguredMCP: cloneConfiguredMCP(m.configuredMCP),
	}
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

// CommandSkills returns all skills available to command registration.
func (m *Manager) CommandSkills() []command.SkillRegistration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.commandSkillsLocked()
}

func (m *Manager) commandSkillsLocked() []command.SkillRegistration {
	list := m.skills.List()
	out := make([]command.SkillRegistration, 0, len(list))
	for _, sk := range list {
		name := sk.Name
		out = append(out, command.SkillRegistration{
			Name: name,
			Load: func() (string, bool) {
				command, ok := m.Skill(name)
				return command.Context, ok
			},
			MarkLoaded: func() {
				m.MarkSkillLoaded(name)
			},
		})
	}
	return out
}

func (m *Manager) syncSkillCommandsLocked() {
	if m.commands != nil {
		m.commands.RegisterSkills(m.commandSkillsLocked())
	}
}

func (m *Manager) MarkSkillLoaded(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.skills.MarkLoaded(name)
}

func (m *Manager) ClearLoadedSkills() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.skills.ClearLoaded()
}

// RestoreLoadedSkills carries session state across a settings rebuild only
// when the same workflow is still available.
func (m *Manager) RestoreLoadedSkills(previous Snapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(previous.LoadedSkills) == 0 {
		return
	}
	before := make(map[string]*skill.Skill, len(previous.Skills))
	for _, sk := range previous.Skills {
		before[sk.Name] = sk
	}
	for name, loaded := range previous.LoadedSkills {
		old := before[name]
		current, _ := m.skills.Get(name)
		// The default agent also retains historical session markers for
		// uncatalogued workflows, as long as no new skill claims the name.
		if loaded && (current.SameWorkflow(old) || !m.packageRole && old == nil && current == nil) {
			m.skills.MarkLoaded(name)
		}
	}
}

// RefreshSkillList re-renders the prompt's skill list from the registry.
// The list is a pure function of the registry and the context window, so this
// is safe to call at any time: it only changes the cached prefix when a skill
// was actually added or removed.
func (m *Manager) RefreshSkillList() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.skills.RefreshList()
}

// AddMCPServer starts a host-configured MCP server synchronously.
func (m *Manager) AddMCPServer(name string, cfg mcp.ServerConfig) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.mcp.Add(context.Background(), "config:"+name, name, cfg); err != nil {
		return err
	}
	m.configMCP[name] = cfg
	return nil
}

// AddMCPServerBackground registers a host-configured MCP server and starts it
// asynchronously so application startup is not gated on external processes.
func (m *Manager) AddMCPServerBackground(name string, cfg mcp.ServerConfig) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.mcp.AddBackground("config:"+name, name, cfg); err != nil {
		return err
	}
	m.configMCP[name] = cfg
	return nil
}

// SyncConfiguredMCP applies host changes without reloading roles or skills.
func (m *Manager) SyncConfiguredMCP(configs map[string]mcp.ServerConfig, definitions []ConfiguredMCP) {
	m.ops.Lock()
	defer m.ops.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.configureMCPLocked(configs, false)
	m.configuredMCP = cloneConfiguredMCP(definitions)
	m.restoreSessionMCPLocked()
}

func (m *Manager) configureMCPLocked(configs map[string]mcp.ServerConfig, retryFailed bool) {
	health := m.mcp.Health()
	for name, previous := range m.configMCP {
		if next, ok := configs[name]; !ok || !reflect.DeepEqual(previous, next) || (retryFailed && health[name].Status == mcp.StatusError) {
			m.mcp.Remove("config:" + name)
			delete(m.configMCP, name)
		}
	}
	names := make([]string, 0, len(configs))
	for name := range configs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		cfg := configs[name]
		if _, exists := m.configMCP[name]; exists {
			continue
		}
		// Host configuration has the same precedence on refresh as startup.
		if owner := m.mcp.Owner(name); strings.HasPrefix(owner, "session:") {
			m.mcp.Remove(owner)
		}
		if err := m.mcp.AddBackground("config:"+name, name, cfg); err != nil {
			logger.Log("config mcp %s: %v", name, err)
			continue
		}
		m.configMCP[name] = cfg
	}
}

// Keep transport definitions while a host owns the same name.
// Once that override disappears, restore only unoccupied names asynchronously.
func (m *Manager) restoreSessionMCPLocked() {
	health := m.mcp.Health()
	sources := make([]string, 0, len(m.sessionConfigs))
	for source := range m.sessionConfigs {
		sources = append(sources, source)
	}
	sort.Strings(sources)
	for _, source := range sources {
		for name, cfg := range m.sessionConfigs[source] {
			id := "session:" + source + ":" + name
			owner := m.mcp.Owner(name)
			if owner != "" && (owner != id || health[name].Status != mcp.StatusError) {
				continue
			}
			if owner == id {
				m.mcp.Remove(id)
			}
			if err := m.mcp.AddBackground(id, name, cfg); err != nil {
				logger.Log("session mcp %s: %v", name, err)
				continue
			}
			// IDs may still contain the entry displaced by a host override.
			if !slices.Contains(m.sessionMCP[source], id) {
				m.sessionMCP[source] = append(m.sessionMCP[source], id)
			}
		}
	}
}

// ReplaceSessionMCPServers atomically replaces all transport-supplied MCP
// servers owned by source. Host-configured servers win name collisions.
func (m *Manager) ReplaceSessionMCPServers(ctx context.Context, source string, configs map[string]mcp.ServerConfig) error {
	if m.packageRole && len(configs) > 0 {
		return fmt.Errorf("active role does not declare transport-provided MCP connections")
	}
	m.ops.Lock()
	defer m.ops.Unlock()
	m.mu.Lock()

	stored := make(map[string]mcp.ServerConfig, len(configs))
	for name, cfg := range configs {
		cfg.Args = slices.Clone(cfg.Args)
		cfg.Env = maps.Clone(cfg.Env)
		cfg.Headers = maps.Clone(cfg.Headers)
		stored[name] = cfg.WithCredentialName(fmt.Sprintf("session/%d:%s/%s", len(source), source, name))
	}
	names := slices.Sorted(maps.Keys(stored))
	registrations := make([]mcp.Registration, 0, len(names))
	ids := make([]string, 0, len(names))
	for _, name := range names {
		if owner := m.mcp.Owner(name); owner != "" && !strings.HasPrefix(owner, "session:") {
			logger.Log("extension: session MCP server %q skipped, host server already registered by %s", name, owner)
			continue
		}
		id := "session:" + source + ":" + name
		registrations = append(registrations, mcp.Registration{ID: id, Name: name, Config: stored[name]})
		ids = append(ids, id)
	}
	oldIDs := append([]string(nil), m.sessionMCP[source]...)
	m.mu.Unlock()

	// Remote session transports can spend minutes connecting. ops serializes
	// lifecycle writers; leave the read-state mutex free so Snapshot and other
	// management views remain responsive during that network operation.
	if err := m.mcp.Replace(ctx, oldIDs, registrations); err != nil {
		return err
	}
	for name, server := range stored {
		config.RegisterMCPCredentials(name, server.OAuthClientSecret, server.Env, server.Headers)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(configs) == 0 {
		delete(m.sessionConfigs, source)
	} else {
		m.sessionConfigs[source] = stored
	}
	if len(ids) == 0 {
		delete(m.sessionMCP, source)
	} else {
		m.sessionMCP[source] = ids
	}
	return nil
}

func (m *Manager) MCPAuthorizationAction(name, action, revision string) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	if revision != "" {
		m.mu.Lock()
		match := false
		for _, def := range m.configuredMCP {
			if def.Name == name && def.Revision == revision {
				match = true
				break
			}
		}
		m.mu.Unlock()
		if !match || m.mcp.Owner(name) != "config:"+name {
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
	names := make([]string, 0, len(health))
	for name := range health {
		names = append(names, name)
	}
	sort.Strings(names)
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
