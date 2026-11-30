package extension

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nekocode/bot/extension/mcp"
	"nekocode/bot/extension/roles"
	"nekocode/bot/extension/skill"
	"nekocode/bot/extension/tool"
	"nekocode/bot/extension/tool/builtin/capability"
	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/protocol"
	"nekocode/util/fs"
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
	fail := func(err error) (*RoleBinding, error) { b.Close(); return nil, fmt.Errorf("role %s: %w", p.Name, err) }
	for i, ref := range p.Package.Skills {
		sk, err := loadRoleSkill(ctx, p.Package, project, ref.Use)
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
			return fail(diagnostic)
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
	selected := map[mcp.ToolIdentity]bool{}
	for i, ref := range p.Package.MCP {
		base := fs.NekocodeHome()
		switch {
		case strings.HasPrefix(ref.Use, "project/"):
			base = filepath.Join(project, ".nekocode")
		case strings.HasPrefix(ref.Use, "self/"):
			base = p.Package.Dir
		}
		server, ok := servers[ref.Use]
		serverName := p.Package.MCPServerName(ref.Use)
		var err error
		if !ok {
			err = fmt.Errorf("definition missing")
		} else if server.Err != nil {
			err = server.Err
		} else if !server.Enabled {
			err = fmt.Errorf("server disabled")
		} else if entry != "" {
			if b.manager == nil {
				b.manager = mcp.NewRoleManager()
			}
			connection := server.Config.WithConfiguredCredential(ref.Use, filepath.Join(base, ".mcp.json"))
			if strings.HasPrefix(ref.Use, "self/") {
				connection = server.Config.WithPrivateCredentialName(serverName)
			}
			if connection.Command != "" && !strings.HasPrefix(ref.Use, "user/") {
				scope := RoleLaunch(p, project, ref.Use, entry)
				connection, err = scope.Authorize(ctx, connection, confirm)
			}
			if err == nil {
				startup, cancel := context.WithTimeout(ctx, 30*time.Second)
				err = b.manager.Add(startup, serverName, serverName, connection)
				cancel()
				if err == nil {
					err = b.manager.CheckMethods(serverName, ref.Tools)
				} else if connection.URL != "" && mcp.RequiresAuthorization(err) {
					err = fmt.Errorf("use role mcp-login %q %q: %w", RoleLaunch(p, project, ref.Use, entry).Role, ref.Use, err)
				}
			}
		}
		if err != nil {
			diagnostic := fmt.Errorf("%s mcp[%d] %s: %w (methods: %s; configuration: %s)", p.Package.Manifest.Path, i, ref.Use, err, strings.Join(ref.Tools, ", "), filepath.Join(base, ".mcp.json"))
			if ctx.Err() != nil {
				return fail(ctx.Err())
			}
			if ref.Required == nil || *ref.Required {
				return fail(diagnostic)
			}
			if b.manager != nil {
				b.manager.Remove(serverName)
			}
			b.Warnings = append(b.Warnings, diagnostic.Error())
			continue
		}
		b.servers = append(b.servers, ConfiguredMCP{Name: serverName, Source: filepath.Join(base, ".mcp.json"), Command: server.Config.Command, URL: server.Config.URL, Args: slices.Clone(server.Config.Args), Enabled: true})
		for _, method := range ref.Tools {
			id := mcp.ToolIdentity{Server: serverName, Tool: method}
			if !selected[id] {
				b.Profile.Tools = append(b.Profile.Tools, core.MCPRoleTargetName(serverName, method))
				selected[id] = true
			}
		}
	}
	if len(selected) > 0 {
		b.Profile.Tools = append(b.Profile.Tools, capability.ToolName)
		if entry != "" {
			b.MCP = b.manager.CaptureTools().Filter(func(id mcp.ToolIdentity) bool { return selected[id] })
		}
	}
	return b, nil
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
	defer root.Close()
	return skill.LoadSelected(ctx, root, ref)
}

// MCPView publishes only this actor's bound servers and selected methods.
func (b *RoleBinding) MCPView() ([]ConfiguredMCP, map[string]mcp.Health) {
	if b == nil || b.manager == nil || b.MCP == nil {
		return nil, nil
	}
	health := b.manager.Health()
	counts := map[string]int{}
	for _, id := range b.MCP.Identities() {
		counts[id.Server]++
	}
	for name, h := range health {
		h.Owner = ""
		h.ToolCount = counts[name]
		health[name] = h
	}
	return cloneConfiguredMCP(b.servers), health
}

func (b *RoleBinding) Install(reg *tools.Registry, skills *skill.Manager) {
	skills.UseSelected(b.OnDemand)
	reg.Unregister(capability.ToolName)
	if b.MCP != nil {
		reg.RegisterWithOptions(capability.New(b.MCP), tools.RegistrationOptions{ResolveTarget: capability.ResolveRoleTarget})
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
	m.mu.Lock()
	defer m.mu.Unlock()
	if b == nil {
		m.skills.UseSelected(nil)
		m.tools.Unregister(capability.ToolName)
	} else {
		b.Install(m.tools, m.skills)
	}
	m.syncSkillCommandsLocked()
}
