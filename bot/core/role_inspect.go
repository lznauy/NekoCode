package core

import (
	"context"
	"fmt"
	"strings"

	"nekocode/bot/core/internal/delegation"
	"nekocode/bot/extension"
	"nekocode/bot/extension/mcp"
	"nekocode/bot/extension/roles"
	"nekocode/bot/extension/tool/builtin/catalog"
)

// InspectRole performs the local half of startup without activating plugins,
// connecting MCP services, or creating a session.
func InspectRole(ctx context.Context, cwd, selector, entry string) (string, error) {
	if entry != "main" && entry != "delegated" {
		return "", fmt.Errorf("unknown role entry %q", entry)
	}
	file, err := roles.LookupFile(cwd, selector)
	if err != nil {
		return "", err
	}
	p, err := file.Load(nil)
	if err != nil {
		return "", err
	}
	if entry == "main" {
		if err := p.CheckMain(); err != nil {
			return "", err
		}
	}
	cfg, proj, err := readRoleSources(p, cwd)
	if err != nil {
		return "", err
	}
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{ImageGenModels: cfg.ImageGenModels, ImageUnderstandModels: cfg.ImageUnderstandModels})
	defer box.Close()
	for _, name := range p.Tools {
		if !knownRoleTool(box.Registry, name) {
			return "", fmt.Errorf("role %s: unknown builtin tool %s", p.Name, name)
		}
	}
	if _, err := delegation.ResolveModel(cfg, cfg.ActiveModelConfig(), p.Model); err != nil {
		return "", err
	}
	if entry == "delegated" && p.Isolation == "worktree" {
		if err := checkWorktreeRole(p, box.Registry); err != nil {
			return "", err
		}
	}
	servers, err := roleMCPDefinitions(ctx, p, cfg, proj, cwd)
	if err != nil {
		return "", err
	}
	bound, err := extension.InspectRole(ctx, p, cwd, servers)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s (%s)\n%s\n%s\n", p.Name, entry, file.Path, p.SystemPrompt)
	if p.Name == roles.ExecutorID {
		fmt.Fprintln(&out, "Tools: assigned by the Super Agent host from delegatable tools and active MCP methods at submission")
	} else {
		fmt.Fprintf(&out, "Tools: %s\n", strings.Join(bound.Profile.Tools, ", "))
	}
	for _, name := range bound.Profile.Skills {
		fmt.Fprintf(&out, "Skill (always): %s\n", name)
	}
	for _, sk := range bound.OnDemand {
		fmt.Fprintf(&out, "Skill (on demand): %s\n", sk.Name)
	}
	if len(p.Package.MCP) > 0 {
		out.WriteString("MCP methods are verified on activation.\n")
	}
	if entry == "delegated" {
		out.WriteString("Runtime tool: nekocode_submit_result\n")
	}
	for _, msg := range bound.Warnings {
		fmt.Fprintf(&out, "Warning: %s\n", msg)
	}
	return out.String(), nil
}

type RoleMCPOptions struct {
	Entry, Fingerprint, Scope, ResourceMetadata string
	ShowURL                                     func(string)
}

// RoleMCPAction prepares one declared service before a role is active. Other
// dependencies are left offline, including when they would prevent startup.
func RoleMCPAction(ctx context.Context, cwd, selector, ref, action string, opt RoleMCPOptions) (string, error) {
	entry := opt.Entry
	if entry != "main" && entry != "delegated" {
		return "", fmt.Errorf("unknown role entry %q", entry)
	}
	role, err := roles.LoadMain(cwd, selector, nil)
	if err != nil {
		return "", err
	}
	var selected *roles.MCPRef
	for i := range role.Package.MCP {
		if role.Package.MCP[i].Use == ref {
			selected = &role.Package.MCP[i]
			break
		}
	}
	if selected == nil {
		return "", fmt.Errorf("role %s does not declare %q", role.Name, ref)
	}
	role.Package.MCP = []roles.MCPRef{*selected}
	var servers map[string]extension.RoleServer
	if strings.HasPrefix(ref, "self/") {
		servers = make(map[string]extension.RoleServer)
		err = addPrivateRoleMCP(ctx, role.Package, cwd, servers)
	} else {
		cfg, proj, readErr := readRoleSources(role, cwd)
		if readErr != nil {
			return "", readErr
		}
		servers, err = roleMCPDefinitions(ctx, role, cfg, proj, cwd)
	}
	if err != nil {
		return "", err
	}
	s, ok := servers[ref]
	if s.Err != nil {
		return "", s.Err
	}
	if !ok || (!s.Enabled && action != "mcp-logout") {
		return "", fmt.Errorf("role MCP %q missing or disabled", ref)
	}
	if action == "mcp-login" || action == "mcp-logout" {
		if s.Config.URL == "" {
			return "", fmt.Errorf("role %s requires an HTTP service", action)
		}
		name := role.Package.MCPServerName(ref)
		cfg := s.Config
		if strings.HasPrefix(ref, "self/") {
			cfg = cfg.WithPrivateCredentialName(name)
		}
		if action == "mcp-logout" {
			if err := mcp.LogoutRoleService(name, cfg); err != nil {
				return "", err
			}
			return "Local MCP credentials removed.\n", nil
		}
		if err := mcp.LoginRoleService(ctx, name, cfg, opt.Scope, opt.ResourceMetadata, opt.ShowURL); err != nil {
			return "", err
		}
		return "MCP connection ready.\n", nil
	}
	if action != "mcp-approve" || s.Config.Command == "" || strings.HasPrefix(ref, "user/") {
		return "", fmt.Errorf("role mcp-approve requires a self/ or project/ stdio service")
	}
	scope := extension.RoleLaunch(role, cwd, ref, entry)
	return scope.Approve(ctx, s.Config, opt.Fingerprint)
}
