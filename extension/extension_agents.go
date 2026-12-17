package extension

import (
	"context"
	"encoding/json"

	"slices"
	"sort"

	"nekocode/agent/mode"
	"nekocode/extension/mcp"
	"nekocode/extension/roles"
	"nekocode/tools/capability"
	"nekocode/tools/core"
	"nekocode/tools/toolutil"
)

// AgentInfo describes the declared capability ceiling without publishing system prompts.
type AgentInfo struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Description     string    `json:"description"`
	RequiredRole    mode.Role `json:"required_role,omitempty"`
	Tools           []string  `json:"tools"`
	Skills          []string  `json:"skills,omitempty"`
	AllowTaskSkills bool      `json:"allow_task_skills,omitempty"`
	MaxSteps        int       `json:"max_steps"`
	Model           string    `json:"model,omitempty"`
	Isolation       string    `json:"isolation,omitempty"`
}

// AgentProfile resolves an exact catalog ID or an unambiguous short name.
func (m *Manager) AgentProfile(name string) (roles.Profile, error) {
	profile, _, err := m.AgentProfileWithMCP(name)
	return profile, err
}

// AgentProfileWithMCP pins the same service inventory used to build the
// embedded executor's tool list. Other roles bind their declared services separately.
func (m *Manager) AgentProfileWithMCP(name string) (roles.Profile, *mcp.ToolSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	file, err := m.roles.LookupFile(name)
	if err != nil {
		return roles.Profile{}, nil, err
	}
	profile, err := file.Load(func(tool string) bool { return m.tools != nil && m.tools.Has(tool) })
	var services *mcp.ToolSnapshot
	if err == nil && profile.Name == roles.ExecutorID {
		profile.Tools, services = m.executorToolsLocked()
	}
	return profile, services, err
}

func (m *Manager) agentInfosLocked(ctx context.Context) []AgentInfo {
	snapshot, _ := mode.FromContext(ctx)
	out := make([]AgentInfo, 0, len(m.roles.Profiles))
	for _, p := range m.roles.Profiles {
		if (snapshot.ID == mode.SuperAgent) != (p.Name == roles.ExecutorID) || p.CheckSource(ctx) != nil {
			continue
		}
		if p.Name == roles.ExecutorID {
			p.Tools, _ = m.executorToolsLocked()
		}
		info := AgentInfo{RequiredRole: p.RequiredRole, ID: p.Name, Name: p.DisplayName, Description: p.Description, Tools: slices.Clone(p.Tools), Skills: slices.Clone(p.Skills), AllowTaskSkills: p.Package.AllowTaskSkills, MaxSteps: p.MaxSteps, Model: p.Model, Isolation: p.Isolation}
		onDemand := false
		for _, ref := range p.Package.Skills {
			info.Skills = append(info.Skills, ref.Use)
			onDemand = onDemand || ref.Load != "always"
		}
		if onDemand {
			info.Tools = append(info.Tools, "skill")
		}
		targets := make(map[string]bool)
		for _, ref := range p.Package.MCP {
			for _, method := range ref.Tools {
				target := core.MCPRoleTargetName(p.Package.MCPServerName(ref.Use), method)
				if !targets[target] {
					info.Tools = append(info.Tools, target)
					targets[target] = true
				}
			}
		}
		if len(targets) > 0 {
			info.Tools = append(info.Tools, capability.ToolName)
		}
		if info.MaxSteps == 0 {
			info.MaxSteps = roles.DefaultMaxSteps
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

type agentCatalogTool struct {
	toolutil.SafeReadOnlyTool
	manager *Manager
}

func (*agentCatalogTool) Name() string { return "agent_profiles" }
func (*agentCatalogTool) Description() string {
	return "List available sub-agent profile IDs, descriptions, exact tool ceilings, default skills, model overrides, step limits and role load errors. executor is visible only to Super Agent coordinators. Standard task may choose a profile; Super Agent always uses the dedicated executor and this catalog shows only its capabilities."
}
func (*agentCatalogTool) Parameters() []core.Parameter { return nil }
func (t *agentCatalogTool) Execute(ctx context.Context, _ map[string]any) (core.ToolOutput, error) {
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}
	t.manager.mu.Lock()
	defer t.manager.mu.Unlock()
	data, err := json.Marshal(struct {
		Profiles []AgentInfo       `json:"profiles"`
		Errors   map[string]string `json:"errors,omitempty"`
	}{t.manager.agentInfosLocked(ctx), t.manager.roles.Errors})
	return core.ToolOutput{Text: string(data)}, err
}

func (m *Manager) executorToolsLocked() ([]string, *mcp.ToolSnapshot) {
	names := []string{}
	if m.tools != nil {
		names = m.tools.DelegatableNames()
	}
	services := m.mcp.CaptureTools()
	identities := services.Identities()
	for _, identity := range identities {
		names = append(names, capability.TargetName(identity.Server, identity.Tool))
	}
	if len(identities) > 0 {
		names = append(names, capability.ToolName)
	}
	sort.Strings(names)
	return names, services
}

func (m *Manager) AwaitMCPStartup(ctx context.Context) { m.mcp.AwaitStartup(ctx) }
