package headless

import (
	"context"

	rt "nekocode/runtime"
)

// The handshake includes stream features as well as callable methods.
// Only methods participate in management dispatch.
func (s *server) capabilities(c rt.CapabilityManifest) []string {
	features := []string{"text", "fifo_turns", "interrupt", "cancel_queued", "can_use_tool", "nekocode_question", "synthetic_content_stream", "subagent_output", "run_summary", "permission_denials"}
	features = append(features, "server.info", "shutdown")
	for _, op := range s.operations(c) {
		features = append(features, op.name)
	}
	return features
}

func (s *server) manifest() rt.CapabilityManifest {
	if m, ok := s.backend.(interface{ Capabilities() rt.CapabilityManifest }); ok {
		return m.Capabilities()
	}
	// Older backends advertised task support as a single capability.
	if b, ok := s.backend.(interface{ SubagentObservationAvailable() bool }); ok && b.SubagentObservationAvailable() {
		return rt.CapabilityManifest{SubagentList: true, ShellProcessList: true, ShellProcessStop: true}
	}
	return rt.CapabilityManifest{}
}

func (s *server) metadata(ctx context.Context) map[string]any {
	c := s.manifest()
	info := map[string]any{"protocol_version": ProtocolVersion, "capabilities": s.capabilities(c), "cwd": s.cwd, "session_id": s.sessionID, "model": s.backend.CurrentModel(), "permission_mode": s.backend.PermissionMode()}
	if m, ok := s.backend.(interactionModes); ok && c.InteractionModes {
		info["interaction_mode"] = m.InteractionMode()
	}
	if s.runTokenLimit > 0 {
		info["run_token_limit"] = s.runTokenLimit
	}
	if s.callBudget != nil {
		info["execution_budget"] = s.callBudget.Snapshot()
	}
	if m, ok := s.backend.(interface{ ToolNames() []string }); ok && c.ToolCatalog {
		info["tools"] = m.ToolNames()
	}
	if m, ok := s.backend.(interface {
		CommandMenu(context.Context, string) (rt.CommandMenu, bool)
	}); ok && c.CommandMenu {
		if menu, ok := m.CommandMenu(ctx, "/"); ok {
			info["commands"] = menu.Items
		}
	}
	return info
}

func extensionSummary(view rt.SkillManagementView) map[string]any {
	// Deliberately omit process arguments, environment, paths and config keys.
	skills := []map[string]any{}
	servers := []map[string]any{}
	for _, v := range view.Skills {
		skills = append(skills, map[string]any{"name": v.Name, "description": v.Description, "loaded": v.Loaded})
	}
	for _, v := range view.MCP {
		servers = append(servers, map[string]any{"name": v.Name, "status": v.Status, "tool_count": v.ToolCount})
	}
	return map[string]any{"skills": skills, "mcp_servers": servers}
}
