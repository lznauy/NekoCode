package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"nekocode/bot/config"
	"nekocode/bot/extension"
	"nekocode/bot/extension/mcp"
	"nekocode/bot/extension/roles"
	tools "nekocode/bot/extension/tool"
	"nekocode/bot/extension/tool/builtin/deliver"
	"nekocode/bot/project"
	"nekocode/logger"
	"nekocode/protocol"
)

// Standard installs its connector-backed delivery tool after constructing
// the Bot. Its declaration is valid before the host supplies the tool.
func knownRoleTool(reg *tools.Registry, name string) bool {
	return name == deliver.ToolName || reg.Has(name)
}

// Validate the declared tools before binding adds the package's skill loader.
func checkWorktreeRole(p roles.Profile, isolated *tools.Registry) error {
	if p.Package != nil && len(p.Package.MCP) > 0 {
		return fmt.Errorf("role MCP requires a shared workspace")
	}
	for _, name := range p.Tools {
		if !isolated.Has(name) {
			return fmt.Errorf("tool %q does not support isolated worktrees", name)
		}
	}
	return nil
}

func roleMCPDefinitions(ctx context.Context, p roles.Profile, cfg *config.Config, proj *project.Project, cwd string) (map[string]extension.RoleServer, error) {
	servers := make(map[string]extension.RoleServer)
	if p.Package.UsesMCPSource("user") {
		for name, def := range cfg.MCPServers {
			server := mcp.FromSettings(def, cwd).WithConfiguredCredential("user/"+name, config.MCPPath())
			servers["user/"+name] = extension.RoleServer{Config: server, Enabled: def.Enabled}
		}
	}
	if p.Package.UsesMCPSource("project") {
		if proj.MCPError != nil {
			return nil, fmt.Errorf("role %s: %s: %w", p.Name, proj.MCPPath(), proj.MCPError)
		}
		for name, def := range proj.Servers {
			servers["project/"+name] = extension.RoleServer{Config: projectMCPConfig(name, proj.MCPPath(), def), Enabled: def.Enabled}
		}
	}
	if p.Package.UsesMCPSource("self") {
		if err := addPrivateRoleMCP(ctx, p.Package, cwd, servers); err != nil {
			return nil, fmt.Errorf("role %s: %s: %w", p.Name, filepath.Join(p.Package.Dir, ".mcp.json"), err)
		}
	}
	return servers, nil
}

func addPrivateRoleMCP(ctx context.Context, pkg *roles.Package, cwd string, servers map[string]extension.RoleServer) error {
	root, err := pkg.Manifest.OpenDir()
	if err != nil {
		return err
	}
	defer root.Close()
	defs, err := config.LoadPackageMCP(ctx, root)
	if os.IsNotExist(err) {
		// The binder handles missing required and optional references separately.
		return nil
	}
	if err != nil {
		return err
	}
	for _, ref := range pkg.MCP {
		name, private := strings.CutPrefix(ref.Use, "self/")
		if !private {
			continue
		}
		def, ok := defs[name]
		if !ok {
			continue
		}
		server := mcp.FromSettings(def, cwd)
		command := filepath.FromSlash(server.Command)
		if def.Enabled && !filepath.IsAbs(command) && strings.ContainsRune(command, filepath.Separator) {
			if !filepath.IsLocal(command) {
				return fmt.Errorf("%s: executable must be inside the package", ref.Use)
			}
			info, err := root.Stat(command)
			if err != nil {
				if os.IsNotExist(err) {
					servers[ref.Use] = extension.RoleServer{Err: err}
					continue
				}
				return fmt.Errorf("%s: %w", ref.Use, err)
			}
			if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0) {
				servers[ref.Use] = extension.RoleServer{Err: fmt.Errorf("%s must be an executable file", command)}
				continue
			}
			server.Command = filepath.Join(pkg.Dir, command)
		}
		servers[ref.Use] = extension.RoleServer{Config: server, Enabled: def.Enabled}
	}
	return nil
}

func readRoleSources(p roles.Profile, cwd string) (*config.Config, *project.Project, error) {
	proj, err := project.New(cwd)
	if err != nil {
		return nil, nil, err
	}
	var projectPath string
	if p.Package.UsesMCPSource("project") {
		projectPath = proj.MCPPath()
	}
	cfg, files, err := config.LoadWithProjectMCP(projectPath, p.Package.UsesMCPSource("user"))
	if err != nil {
		return nil, nil, err
	}
	if projectPath != "" {
		proj.RefreshWithMCP(files)
	}
	return cfg, proj, nil
}

func bindRole(ctx context.Context, p roles.Profile, cfg *config.Config, proj *project.Project, cwd, entry string, confirm protocol.ConfirmFunc) (*extension.RoleBinding, error) {
	servers, err := roleMCPDefinitions(ctx, p, cfg, proj, cwd)
	if err != nil {
		return nil, err
	}
	return extension.BindRole(ctx, p, cwd, servers, entry, confirm)
}

func bindRoleFromDisk(ctx context.Context, p roles.Profile, cwd, entry string, confirm protocol.ConfirmFunc) (*extension.RoleBinding, error) {
	if len(p.Package.MCP) == 0 {
		return extension.BindRole(ctx, p, cwd, nil, entry, confirm)
	}
	cfg, proj, err := readRoleSources(p, cwd)
	if err != nil {
		return nil, fmt.Errorf("role %s: %w", p.Name, err)
	}
	return bindRole(ctx, p, cfg, proj, cwd, entry, confirm)
}

func (b *Bot) boundRoleTools() []string {
	if bound := b.roleBinding.Load(); bound != nil {
		return bound.Profile.Tools
	}
	return nil
}

func (b *Bot) installRole(binding *extension.RoleBinding, err error) {
	previous := b.roleBinding.Swap(binding)
	previous.Close()
	b.roleBindingErr = err
	b.ext.InstallRoleBinding(binding)
	b.ctxMgr.SetRoleWorkflow("")
	if binding != nil {
		b.ctxMgr.SetRoleWorkflow(strings.Join(binding.Always, "\n\n"))
		for _, warning := range binding.Warnings {
			logger.Log("role %s: %s", binding.Profile.Name, warning)
		}
	}
	if b.ag != nil {
		b.ag.Executor().RestrictToRole(b.boundRoleTools())
	}
}

func (b *Bot) bindMainRole() {
	if err := b.role.Package.CheckManifest(); err != nil {
		b.installRole(nil, err)
		return
	}
	for _, name := range b.role.Tools {
		if !knownRoleTool(b.toolbox.Registry, name) {
			b.installRole(nil, fmt.Errorf("role %s: unavailable builtin tool %s", b.role.Name, name))
			return
		}
	}
	binding, err := bindRoleFromDisk(context.Background(), *b.role, b.cwd, "main", nil)
	b.installRole(binding, err)
}
