package extension

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nekocode/extension/mcp"
	"nekocode/extension/roles"
	skill "nekocode/extension/skills"
	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	"nekocode/protocol"
	"nekocode/tools"
	"nekocode/tools/capability"
	"nekocode/tools/compose"
	"nekocode/tools/core"
)

// RoleBinding owns the MCP clients for one actor. Only the filtered snapshot
// and selected on-demand skills are exposed to that actor's registry.
type RoleBinding struct {
	Profile  roles.Profile
	Always   []string
	OnDemand []*skill.Skill
	Warnings []string
	servers  []ConfiguredMCP
	manager  *mcp.Manager
	MCP      *mcp.ToolSnapshot
}

func (b *RoleBinding) Close() {
	if b != nil && b.manager != nil {
		b.manager.Close()
	}
}

type RoleServer struct {
	Err     error
	Config  mcp.ServerConfig
	Enabled bool
}

func RoleLaunch(p roles.Profile, project, ref, entry string) mcp.RoleLaunch {
	selector := p.Package.Manifest.ID
	if selector == "" {
		selector = p.Package.Manifest.Path
	}
	return mcp.RoleLaunch{Project: project, Manifest: p.Package.Manifest.Path, ManifestDigest: p.Package.Digest, Role: selector, Service: ref, Entry: entry}
}

func BindRole(ctx context.Context, p roles.Profile, project string, servers map[string]RoleServer, entry string, confirm protocol.ConfirmFunc) (*RoleBinding, error) {
	if entry != "main" && entry != "delegated" {
		return nil, fmt.Errorf("invalid role execution entry %q", entry)
	}
	return resolveRole(ctx, p, project, servers, entry, confirm)
}

// InspectRole validates local definitions without starting any MCP clients.
func InspectRole(ctx context.Context, p roles.Profile, project string, servers map[string]RoleServer) (*RoleBinding, error) {
	return resolveRole(ctx, p, project, servers, "", nil)
}

func resolveRole(ctx context.Context, p roles.Profile, project string, servers map[string]RoleServer, entry string, confirm protocol.ConfirmFunc) (*RoleBinding, error) {
	b := &RoleBinding{Profile: roles.Clone(p)}
	if err := b.bindSkills(ctx, project); err != nil {
		return nil, fmt.Errorf("role %s: %w", p.Name, err)
	}
	if err := b.bindServers(ctx, project, servers, entry, confirm); err != nil {
		b.Close()
		return nil, fmt.Errorf("role %s: %w", p.Name, err)
	}
	return b, nil
}

func (b *RoleBinding) bindSkills(ctx context.Context, project string) error {
	pkg := b.Profile.Package
	for i, ref := range pkg.Skills {
		sk, err := loadRoleSkill(ctx, pkg, project, ref.Use)
		unavailable := errors.Is(err, os.ErrNotExist)
		if err == nil && ref.Load != "always" {
			if _, sizeErr := skill.FormatForTool(sk); sizeErr != nil {
				unavailable = true
				err = fmt.Errorf("%w, or set load: always to preload the workflow", sizeErr)
			}
		}
		if err != nil {
			diagnostic := fmt.Errorf("skills[%d] %s: %w", i, ref.Use, err)
			if ref.Required != nil && !*ref.Required && unavailable {
				b.Warnings = append(b.Warnings, diagnostic.Error())
				continue
			}
			return diagnostic
		}
		if ref.Load == "always" {
			b.Profile.Skills = append(b.Profile.Skills, sk.Name)
			b.Always = append(b.Always, skill.FormatForContext(sk))
		} else {
			b.OnDemand = append(b.OnDemand, sk)
		}
	}
	if len(b.OnDemand) > 0 {
		b.Profile.Tools = append(b.Profile.Tools, "skill")
	}
	return nil
}

func (b *RoleBinding) bindServers(ctx context.Context, project string, servers map[string]RoleServer, entry string, confirm protocol.ConfirmFunc) error {
	pkg := b.Profile.Package
	for i, ref := range pkg.MCP {
		if err := ctx.Err(); err != nil {
			return err
		}
		base := fs.NekocodeHome()
		switch {
		case strings.HasPrefix(ref.Use, "project/"):
			base = filepath.Join(project, ".nekocode")
		case strings.HasPrefix(ref.Use, "self/"):
			base = pkg.Dir
		}
		manifest := filepath.Join(base, ".mcp.json")
		name := pkg.MCPServerName(ref.Use)
		server, ok := servers[ref.Use]
		var err error
		switch {
		case len(ref.Tools) == 0:
			err = fmt.Errorf("no methods declared")
		case !ok:
			err = fmt.Errorf("definition missing")
		case server.Err != nil:
			err = server.Err
		case !server.Enabled:
			err = fmt.Errorf("server disabled")
		case entry != "":
			err = b.connectServer(ctx, RoleLaunch(b.Profile, project, ref.Use, entry), name, manifest, server.Config, ref.Tools, confirm)
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			diagnostic := fmt.Errorf("%s mcp[%d] %s: %w (methods: %s; configuration: %s)", pkg.Manifest.Path, i, ref.Use, err, strings.Join(ref.Tools, ", "), manifest)
			if ref.Required == nil || *ref.Required {
				return diagnostic
			}
			b.Warnings = append(b.Warnings, diagnostic.Error())
			continue
		}
		definition := MCPDefinition{Source: manifest, Config: server.Config, Enabled: true}
		b.servers = append(b.servers, definition.view(name))
		seen := make(map[string]bool, len(ref.Tools))
		for _, method := range ref.Tools {
			if !seen[method] {
				b.Profile.Tools = append(b.Profile.Tools, core.MCPRoleTargetName(name, method))
				seen[method] = true
			}
		}
	}
	if len(b.servers) > 0 {
		b.Profile.Tools = append(b.Profile.Tools, capability.ToolName)
		if b.manager != nil {
			b.MCP = b.manager.CaptureTools()
		}
	}
	return nil
}

func (b *RoleBinding) connectServer(ctx context.Context, scope mcp.RoleLaunch, name, manifest string, cfg mcp.ServerConfig, methods []string, confirm protocol.ConfirmFunc) error {
	if strings.HasPrefix(scope.Service, "self/") {
		cfg = cfg.WithPrivateCredentialName(name)
	} else {
		cfg = cfg.WithConfiguredCredential(scope.Service, manifest)
	}
	if cfg.Command != "" && !strings.HasPrefix(scope.Service, "user/") {
		approved, err := scope.Authorize(ctx, cfg, confirm)
		if err != nil {
			return err
		}
		cfg = approved
	}
	if b.manager == nil {
		b.manager = mcp.NewRoleManager()
	}
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := b.manager.Replace(startup, nil, []mcp.Registration{{ID: name, Name: name, Config: cfg, Methods: methods}})
	if err != nil && cfg.URL != "" && mcp.RequiresAuthorization(err) {
		return fmt.Errorf("use role mcp-login %q %q: %w", scope.Role, scope.Service, err)
	}
	return err
}

func loadRoleSkill(ctx context.Context, pkg *roles.Package, project, ref string) (*skill.Skill, error) {
	source, _, _ := strings.Cut(ref, "/")
	var root *os.Root
	var err error
	switch source {
	case "builtin":
		return skill.LoadSelected(ctx, nil, ref)
	case "self":
		root, err = pkg.Manifest.OpenDir()
	case "project":
		root, err = os.OpenRoot(filepath.Join(project, ".nekocode"))
	case "user":
		root, err = os.OpenRoot(fs.NekocodeHome())
	default:
		return nil, fmt.Errorf("invalid skill source %q", source)
	}
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(root)
	return skill.LoadSelected(ctx, root, ref)
}

// MCPView publishes only this actor's bound servers and selected methods.
func (b *RoleBinding) MCPView() ([]ConfiguredMCP, map[string]mcp.Health) {
	if b == nil || b.manager == nil || b.MCP == nil {
		return nil, nil
	}
	health := b.manager.Health()
	for name, h := range health {
		h.Owner = ""
		health[name] = h
	}
	return cloneConfiguredMCP(b.servers), health
}

func (b *RoleBinding) Install(reg *tools.Registry, skills *skill.Manager) {
	configureCompose(reg, b.Profile)
	skills.UseSelected(b.OnDemand)
	if b.MCP == nil {
		reg.Unregister(capability.ToolName)
	} else {
		reg.RegisterWithOptions(capability.NewRole(b.MCP), tools.RegistrationOptions{ResolveTarget: capability.ResolveRoleTarget})
	}
}

// Only replace the built-in in this actor's registry; a role setting cannot add a tool.
func configureCompose(reg *tools.Registry, profile roles.Profile) {
	entry, err := reg.Lookup("compose")
	if err != nil {
		return
	}
	if _, builtin := entry.Tool.(*compose.Tool); builtin {
		entry.Tool = &compose.Tool{
			MaxCalls:          profile.ComposeMaxCalls,
			AllowRecordReturn: profile.ComposeRecords,
			Scripts:           maps.Clone(profile.ComposeScripts),
		}
		reg.RegisterEntry(entry)
	}
}

func (b *RoleBinding) SkillContent(name string) (string, bool) {
	for i, id := range b.Profile.Skills {
		if id == name {
			return b.Always[i], true
		}
	}
	for _, sk := range b.OnDemand {
		if sk.Name == name {
			return skill.FormatForContext(sk), true
		}
	}
	return "", false
}

func (m *Manager) InstallRoleBinding(b *RoleBinding) {
	m.ops.Lock()
	defer m.ops.Unlock()
	m.mu.Lock()
	if b == nil {
		configureCompose(m.tools, roles.Profile{})
		m.skills.UseSelected(nil)
		m.tools.Unregister(capability.ToolName)
	} else {
		b.Install(m.tools, m.skills)
	}
	m.workflows = nil
	m.mu.Unlock()
	m.publishSkills()
}
