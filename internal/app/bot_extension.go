package app

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"

	"nekocode/extension"
	"nekocode/extension/mcp"
	"nekocode/internal/config"
	"nekocode/internal/project"
)

func (b *Bot) initExtensions() {
	b.ext = extension.New(extension.Config{
		ProjectRoot: b.cwd, PackageRole: b.role.declared != nil,
		SetMCPEnabled: b.setMCPEnabled, SessionID: b.CurrentSessionID, TaskRole: b.TaskRoleScope,
		Ask:     b.operations.ask,
		Context: b.sessions.ctxMgr, Tools: b.toolbox.Registry,
		ContextWindow: b.activeRunModel().EffectiveContextWindow(),
	})
	if b.role.declared == nil {
		b.ext.Reload(resolveMCPServers(b.cfg.MCPServers, b.project, b.cwd))
	}
}

// SetMCPAuthNotifier registers the sink for background authorization outcomes.
func (b *Bot) SetMCPAuthNotifier(fn func(server, message string)) {
	b.ext.SetMCPAuthNotifier(fn)
}

// A workspace entry replaces the entire user definition, even when disabled.
// Resolve the launch settings and the management view from that same choice.
func resolveMCPServers(user map[string]config.MCPServerConfig, proj *project.Project, cwd string) map[string]extension.MCPDefinition {
	servers := make(map[string]extension.MCPDefinition, len(user))
	for name := range user {
		servers[name] = extension.MCPDefinition{}
	}
	if proj != nil {
		for name := range proj.Servers {
			servers[name] = extension.MCPDefinition{}
		}
	}
	targets := make(map[string]string, 2)
	for name := range servers {
		servers[name], _ = resolveMCPServer(name, user, proj, cwd, targets)
	}
	return servers
}

func resolveMCPServer(name string, user map[string]config.MCPServerConfig, proj *project.Project, cwd string, targets map[string]string) (extension.MCPDefinition, string) {
	var def extension.MCPDefinition
	var settings any
	var path string
	if proj != nil {
		if server, ok := proj.Servers[name]; ok {
			path = proj.MCPPath()
			def = extension.MCPDefinition{Config: projectMCPConfig(name, path, server), Source: path, Enabled: server.Enabled}
			settings = server
		}
	}
	if settings == nil {
		server, ok := user[name]
		if !ok {
			return def, ""
		}
		path = config.MCPPath()
		def = extension.MCPDefinition{Config: userMCPConfig(name, path, cwd, server), Source: "配置", Enabled: server.Enabled}
		settings = server
	}
	target, ok := targets[path]
	if !ok {
		target, _ = filepath.EvalSymlinks(path)
		targets[path] = target
	}
	def.Revision = config.MCPRevision(path, target, def.Source, name, settings)
	return def, target
}

func userMCPConfig(name, manifest, cwd string, cfg config.MCPServerConfig) mcp.ServerConfig {
	return mcp.FromSettings(cfg, cwd).WithConfiguredCredential("user/"+name, manifest)
}

func projectMCPConfig(name, manifest string, cfg project.Server) mcp.ServerConfig {
	return mcp.FromSettings(cfg.MCPServerConfig, cfg.CWD).WithConfiguredCredential("project/"+name, manifest)
}

// Persist the effective definition at its owning scope before changing connections.
func (b *Bot) setMCPEnabled(ctx context.Context, name string, enabled bool, revision string) error {
	b.reload.mu.Lock()
	defer b.reload.mu.Unlock()
	if b.reload.lifetime().Err() != nil || b.role.declared != nil || b.reload.leases.Load() > 0 {
		return fmt.Errorf("当前角色或任务状态不允许修改 MCP 配置")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	update := b.prepareReload()
	ctx, cancel := b.reload.withShutdown(ctx)
	defer cancel()
	err := update.setMCPEnabled(ctx, name, enabled, revision)
	if err == nil {
		update.ext.SyncConfiguredMCP(resolveMCPServers(update.userMCP, update.project, update.cwd))
	}
	b.lockAfterReload()
	defer b.mu.Unlock()
	if err == nil {
		b.publishProjectLocked(update)
	}
	return err
}

func (u *projectUpdate) setMCPEnabled(ctx context.Context, name string, enabled bool, revision string) error {
	var expectedTarget string
	if revision != "" {
		definition, target := resolveMCPServer(name, u.userMCP, u.project, u.cwd, make(map[string]string))
		if definition.Revision != revision {
			return fmt.Errorf("MCP %q 的菜单已过期，请重新打开 /mcp 并核对目标", name)
		}
		expectedTarget = target
	}
	if u.project != nil {
		// Check the file even for inherited entries. A new project override
		// must not route a stale menu action to user settings.
		if err := u.project.UpdateMCPEnabled(ctx, name, enabled, expectedTarget); err != nil {
			return err
		}
		if _, owned := u.project.Servers[name]; owned {
			return nil
		}
	}
	server, ok := u.userMCP[name]
	if !ok {
		return fmt.Errorf("未找到可修改的 MCP 配置 %q", name)
	}
	if err := config.UpdateMCPEnabled(ctx, name, server, enabled, expectedTarget); err != nil {
		return err
	}
	server.Enabled = enabled
	u.userMCP = maps.Clone(u.userMCP)
	u.userMCP[name] = server
	u.userMCPUpdated = true
	return nil
}

func (b *Bot) SelectSkill(name string) error {
	if err := b.operations.acquire(context.Background(), foregroundOperation); err != nil {
		return err
	}
	defer b.operations.release()
	if _, err := b.prepareRoleHistory(context.Background(), ""); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	content, ok := b.ext.LoadSkill(name)
	if !ok {
		return fmt.Errorf("skill %q not found", name)
	}
	b.cmd.SelectSkill(name, content)
	return nil
}

func (b *Bot) ClearSelectedSkill() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cmd.ClearSkill()
}

func (b *Bot) Extensions() extension.Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reload.previous != nil {
		return b.reload.previous.Clone()
	}
	return b.extensionsLocked()
}

// extensionsLocked captures a read-only view before or after a reload, never
// during its blocking work. Caller holds b.mu.
func (b *Bot) extensionsLocked() extension.Snapshot {
	snapshot := b.ext.Snapshot()
	if b.role.declared != nil {
		snapshot.ConfiguredMCP, snapshot.MCPHealth = b.role.binding.Load().MCPView()
	}
	return snapshot
}

// ReplaceSessionMCPServers atomically replaces transport-supplied MCP servers.
func (b *Bot) ReplaceSessionMCPServers(ctx context.Context, source string, configs map[string]mcp.ServerConfig) error {
	ctx, cancel := b.reload.withShutdown(ctx)
	defer cancel()
	return b.ext.ReplaceSessionMCPServers(ctx, source, configs)
}

func (b *Bot) RefreshExtensions() {
	b.reloadProject()
}

func (b *Bot) MCPAuthorizationAction(name, action, revision string) error {
	if revision == "" || b.role.declared != nil {
		return fmt.Errorf("MCP 配置已变化，请重新打开配置窗口")
	}
	return b.ext.MCPAuthorizationAction(name, action, revision)
}
