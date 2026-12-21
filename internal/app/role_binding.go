package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"

	"nekocode/extension"
	"nekocode/extension/mcp"
	"nekocode/extension/roles"
	"nekocode/internal/cleanup"
	"nekocode/internal/config"
	logger "nekocode/internal/logging"
	"nekocode/internal/project"
	"nekocode/protocol"
	tools "nekocode/tools"
	"nekocode/tools/deliver"
)

// Standard installs its connector-backed delivery tool after constructing
// the Bot. Its declaration is valid before the host supplies the tool.
func knownRoleTool(reg *tools.Registry, name string) bool {
	return name == deliver.ToolName || reg.Has(name)
}

func roleRequiresSharedWorkspace(p roles.Profile) bool {
	return p.Package != nil && len(p.Package.MCP) > 0
}

// Validate the declared tools before binding adds the package's skill loader.
func checkWorktreeRole(p roles.Profile, isolated *tools.Registry) error {
	if roleRequiresSharedWorkspace(p) {
		return fmt.Errorf("role MCP requires a shared workspace")
	}
	for _, name := range p.Tools {
		if !isolated.Has(name) {
			return fmt.Errorf("tool %q does not support isolated worktrees", name)
		}
	}
	return nil
}

func roleMCPDefinitions(ctx context.Context, p roles.Profile, user map[string]config.MCPServerConfig, proj *project.Project, cwd string) (map[string]extension.RoleServer, error) {
	// A package selects exact references. Do not clone credentials or
	// startup arguments for unrelated servers, even from a selected source.
	servers := make(map[string]extension.RoleServer, len(p.Package.MCP))
	for _, ref := range p.Package.MCP {
		source, name, _ := strings.Cut(ref.Use, "/")
		switch source {
		case "user":
			if def, ok := user[name]; ok {
				servers[ref.Use] = extension.RoleServer{Config: userMCPConfig(name, config.MCPPath(), cwd, def), Enabled: def.Enabled}
			}
		case "project":
			if proj.MCPError != nil {
				return nil, fmt.Errorf("role %s: %s: %w", p.Name, proj.MCPPath(), proj.MCPError)
			}
			if def, ok := proj.Servers[name]; ok {
				servers[ref.Use] = extension.RoleServer{Config: projectMCPConfig(name, proj.MCPPath(), def), Enabled: def.Enabled}
			}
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
	defer cleanup.Close(root)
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

func readRoleSources(ctx context.Context, p roles.Profile, cwd string) (*config.Config, *project.Project, error) {
	proj, err := project.New(cwd)
	if err != nil {
		return nil, nil, err
	}
	projectPath, includeUser := selectedMCPFiles(proj, &p)
	cfg, files, err := config.LoadWithProjectMCP(ctx, projectPath, includeUser)
	if err != nil {
		return nil, nil, err
	}
	proj.ApplyMCP(files)
	return cfg, proj, nil
}

func loadRoleMCP(ctx context.Context, p roles.Profile, cwd string) (map[string]extension.RoleServer, error) {
	if len(p.Package.MCP) == 0 {
		return nil, nil
	}
	var proj *project.Project
	if p.Package.UsesMCPSource("project") {
		var err error
		proj, err = project.New(cwd)
		if err != nil {
			return nil, fmt.Errorf("role %s: %w", p.Name, err)
		}
	}
	path, includeUser := selectedMCPFiles(proj, &p)
	files := config.ReadMCPFiles(ctx, path, includeUser)
	if files.UserErr != nil {
		return nil, fmt.Errorf("role %s: %w", p.Name, files.UserErr)
	}
	if proj != nil {
		proj.ApplyMCP(files)
	}
	return roleMCPDefinitions(ctx, p, files.User, proj, cwd)
}

func bindRoleFromDisk(ctx context.Context, p roles.Profile, cwd, entry string, confirm protocol.ConfirmFunc) (*extension.RoleBinding, error) {
	servers, err := loadRoleMCP(ctx, p, cwd)
	if err != nil {
		return nil, err
	}
	return extension.BindRole(ctx, p, cwd, servers, entry, confirm)
}

// mainRole keeps the immutable declaration separate from the tools and skills
// resolved for the active workspace. A nil declaration selects the default actor.
type mainRole struct {
	declared *roles.Profile
	binding  atomic.Pointer[extension.RoleBinding] // also read by prompt and snapshot callbacks
	err      error                                 // protected by Bot.mu after startup
}

func (r *mainRole) pinnedModel() string {
	if r.declared != nil {
		return r.declared.Model
	}
	return ""
}

func (r *mainRole) tools() []string {
	if bound := r.binding.Load(); bound != nil {
		return bound.Profile.Tools
	}
	return nil
}

// Startup and project reload read the selected files together with their
// settings. Rebuilding after a settings edit needs a fresh read from disk.
func (r *mainRole) bind(ctx context.Context, reg *tools.Registry, cwd string, files *projectFiles) (*extension.RoleBinding, error) {
	p := r.declared
	if err := p.Package.CheckManifest(); err != nil {
		return nil, err
	}
	for _, name := range p.Tools {
		if !knownRoleTool(reg, name) {
			return nil, fmt.Errorf("role %s: unavailable builtin tool %s", p.Name, name)
		}
	}
	if files == nil {
		return bindRoleFromDisk(ctx, *p, cwd, "main", nil)
	}
	servers, err := roleMCPDefinitions(ctx, *p, files.userMCP, files.project, cwd)
	if err != nil {
		return nil, err
	}
	return extension.BindRole(ctx, *p, cwd, servers, "main", nil)
}

func (r *mainRole) replace(binding *extension.RoleBinding, err error) {
	r.binding.Swap(binding).Close()
	r.err = err
}

func (b *Bot) installRole(binding *extension.RoleBinding, err error) {
	b.role.replace(binding, err)
	b.ext.InstallRoleBinding(binding)
	var workflow string
	if binding != nil {
		workflow = strings.Join(binding.Always, "\n\n")
		for _, warning := range binding.Warnings {
			logger.Log("role %s: %s", binding.Profile.Name, warning)
		}
	}
	b.sessions.ctxMgr.SetRoleWorkflow(workflow)
	if b.ag != nil {
		b.ag.Executor().RestrictToRole(b.role.tools())
	}
}

// The host can register some declared tools after construction. Check the
// live registry before the model sees this role's first request.
func (b *Bot) prepareMainRole() error {
	if b.role.declared == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.role.err != nil {
		return b.role.err
	}
	for _, name := range b.role.declared.Tools {
		if !strings.HasPrefix(name, "mcp__") && !b.toolbox.Registry.Has(name) {
			return fmt.Errorf("role %s: host has not registered tool %s", b.role.declared.Name, name)
		}
	}
	return nil
}
