package core

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"sort"

	"nekocode/bot/config"
	"nekocode/bot/extension"
	"nekocode/bot/extension/mcp"
	"nekocode/bot/project"
	"nekocode/logger"
)

func (b *Bot) initExtensions() {
	b.ext = extension.New(extension.Config{
		ProjectRoot: b.cwd, PackageRole: b.role != nil,
		SetMCPEnabled: b.setMCPEnabled, SessionID: b.CurrentSessionID, TaskRole: b.TaskRoleScope,
		Ask:     b.ask,
		Context: b.ctxMgr, Tools: b.toolbox.Registry,
		ContextWindow: b.activeRunModel().EffectiveContextWindow(),
	})
	b.ext.SetMCPAuthNotifier(b.mcpAuthNotifier)

	if b.role != nil {
		b.ext.Load()
		b.bindMainRole()
		return
	}
	b.initConfigMCPServers()
	b.ext.SetConfiguredMCPDefinitions(configuredMCPDefinitions(b.cfg, b.project))
	b.ext.Load()
}

// SetMCPAuthNotifier registers the sink for background MCP authorization
// outcomes (success or failure) so UIs can push them to the user. Re-applied
// automatically when the extension manager is rebuilt on config changes.
func (b *Bot) SetMCPAuthNotifier(fn func(server, message string)) {
	b.mu.Lock()
	b.mcpAuthNotifier = fn
	ext := b.ext
	b.mu.Unlock()
	if ext != nil {
		ext.SetMCPAuthNotifier(fn)
	}
}

func (b *Bot) initConfigMCPServers() {
	servers := b.effectiveMCPServers()
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		err := b.ext.AddMCPServerBackground(name, servers[name])
		if err != nil {
			logger.Log("config mcp %s: %v", name, err)
		}
	}
}

// effectiveMCPServers never mutates the configuration used by settings/save.
func (b *Bot) effectiveMCPServers() map[string]mcp.ServerConfig {
	return resolveMCPServers(b.cfg, b.project, b.cwd)
}

func resolveMCPServers(cfg *config.Config, project *project.Project, cwd string) map[string]mcp.ServerConfig {
	servers := make(map[string]mcp.ServerConfig)
	for name, cfg := range cfg.MCPServers {
		if cfg.Enabled {
			servers[name] = mcp.FromSettings(cfg, cwd).WithConfiguredCredential("user/"+name, config.MCPPath())
		}
	}
	if project != nil {
		for name, cfg := range project.Servers {
			delete(servers, name)
			if cfg.Enabled {
				servers[name] = projectMCPConfig(name, project.MCPPath(), cfg)
			}
		}
	}
	return servers
}

func projectMCPConfig(name, manifest string, cfg project.Server) mcp.ServerConfig {
	return mcp.ServerConfig{
		Command: cfg.Command, Args: append([]string(nil), cfg.Args...), Env: maps.Clone(cfg.Env), CWD: cfg.CWD,
		URL: cfg.URL, AllowInsecureHTTP: cfg.AllowInsecureHTTP, Headers: maps.Clone(cfg.Headers),
		OAuthClientID: cfg.OAuthClientID, OAuthClientSecret: cfg.OAuthClientSecret,
		OAuthClientMetadataURL: cfg.OAuthClientMetadataURL, OAuthCallbackPort: cfg.OAuthCallbackPort,
	}.WithConfiguredCredential("project/"+name, manifest)
}

// Persist the effective definition at its owning scope before changing connections.
func (b *Bot) setMCPEnabled(ctx context.Context, name string, enabled bool, revision string) error {
	b.projectReloadMu.Lock()
	defer b.projectReloadMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed.Load() || b.role != nil || b.backgroundLeases.Load() > 0 {
		return fmt.Errorf("当前角色或任务状态不允许修改 MCP 配置")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var expectedTarget string
	if revision != "" {
		definition := configuredMCPDefinition(name, b.cfg, b.project, make(map[string]string))
		if definition.Revision != revision {
			return fmt.Errorf("MCP %q 的菜单已过期，请重新打开 /mcp 并核对目标", name)
		}
		expectedTarget = definition.Target
	}
	projectOwned := false
	if b.project != nil {
		_, projectOwned = b.project.Servers[name]
		if err := b.project.UpdateMCPEnabled(ctx, name, enabled, expectedTarget); err != nil {
			return err
		}
	}
	if !projectOwned {
		server, ok := b.cfg.MCPServers[name]
		if !ok {
			return fmt.Errorf("未找到可修改的 MCP 配置 %q", name)
		}
		if err := config.UpdateMCPEnabled(ctx, name, server, enabled, expectedTarget); err != nil {
			return err
		}
		next := b.cfg.Clone()
		server.Enabled = enabled
		next.MCPServers[name] = server
		b.cfg = &next
	}
	b.ext.SyncConfiguredMCP(b.effectiveMCPServers(), configuredMCPDefinitions(b.cfg, b.project))
	return nil
}

func (b *Bot) SelectSkill(name string) error {
	if err := b.operations.acquire(context.Background(), foregroundOperation); err != nil {
		return err
	}
	defer b.operations.release()
	if err := b.prepareRoleHistory(context.Background(), ""); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	sk, ok := b.ext.Skill(name)
	if !ok {
		return fmt.Errorf("skill %q not found", name)
	}
	b.cmd.SelectSkill(b.ctxMgr, sk.Context, sk.Name)
	b.ext.MarkSkillLoaded(name)
	return nil
}

func (b *Bot) ClearSelectedSkill() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cmd.ClearSkill(b.ctxMgr)
}

func (b *Bot) Extensions() extension.Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reloadView != nil {
		return *b.reloadView
	}
	return b.extensionsLocked()
}

// extensionsLocked captures a read-only view before or after a reload, never
// during its blocking work. Caller holds b.mu.
func (b *Bot) extensionsLocked() extension.Snapshot {
	snapshot := b.ext.Snapshot()
	if b.role != nil {
		snapshot.ConfiguredMCP, snapshot.MCPHealth = b.roleBinding.Load().MCPView()
	}
	return snapshot
}

func configuredMCPDefinition(name string, cfg *config.Config, proj *project.Project, targets map[string]string) extension.ConfiguredMCP {
	var definition extension.ConfiguredMCP
	var settings any
	path := config.MCPPath()
	if cfg != nil {
		if server, ok := cfg.MCPServers[name]; ok {
			definition = extension.ConfiguredMCP{Name: name, Source: "配置", URL: server.URL,
				Command: server.Command, Args: append([]string(nil), server.Args...), Enabled: server.Enabled}
			settings = server
		}
	}
	if proj != nil {
		if server, ok := proj.Servers[name]; ok {
			path = proj.MCPPath()
			definition = extension.ConfiguredMCP{Name: name, Source: path, URL: server.URL,
				Command: server.Command, Args: append([]string(nil), server.Args...), Enabled: server.Enabled}
			settings = server
		}
	}
	if settings != nil {
		target, ok := targets[path]
		if !ok {
			target, _ = filepath.EvalSymlinks(path)
			targets[path] = target
		}
		definition.Target = target
		definition.Revision = config.MCPRevision(path, target, definition.Source, name, settings)
	}
	return definition
}

func configuredMCPDefinitions(cfg *config.Config, proj *project.Project) []extension.ConfiguredMCP {
	names := make(map[string]bool)
	if cfg != nil {
		for name := range cfg.MCPServers {
			names[name] = true
		}
	}
	if proj != nil {
		for name := range proj.Servers {
			names[name] = true
		}
	}
	definitions := make([]extension.ConfiguredMCP, 0, len(names))
	targets := make(map[string]string)
	for name := range names {
		definitions = append(definitions, configuredMCPDefinition(name, cfg, proj, targets))
	}
	sort.Slice(definitions, func(i, j int) bool {
		return definitions[i].Name < definitions[j].Name
	})
	return definitions
}

// ReplaceSessionMCPServers atomically replaces transport-supplied MCP servers.
func (b *Bot) ReplaceSessionMCPServers(ctx context.Context, source string, configs map[string]mcp.ServerConfig) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ext.ReplaceSessionMCPServers(ctx, source, configs)
}

func (b *Bot) RefreshExtensions() {
	b.reloadProject()
}

func (b *Bot) MCPAuthorizationAction(name, action, revision string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if revision == "" || b.role != nil {
		return fmt.Errorf("MCP 配置已变化，请重新打开配置窗口")
	}
	return b.ext.MCPAuthorizationAction(name, action, revision)
}
