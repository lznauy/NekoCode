package core

import (
	"strings"
)

func escapeMCPTargetPart(part string) string {
	part = strings.ReplaceAll(part, "%", "%25")
	return strings.ReplaceAll(part, "__", "%5F%5F")
}

// MCPTargetName encodes a configured server's literal key. A role adds its
// own source prefix, so a literal key starting in user/ or project/ must
// quote that slash. Existing percent signs have already been escaped.
func MCPTargetName(server, method string) string {
	return escapeMCPSourcePrefix(MCPRoleTargetName(server, method))
}

// MCPRoleTargetName accepts a source-qualified server from a role manifest.
// Its spelling remains stable for role declarations and execution bindings.
func MCPRoleTargetName(server, method string) string {
	server, method = escapeMCPTargetPart(server), escapeMCPTargetPart(method)
	if strings.HasSuffix(server, "_") {
		server = strings.TrimSuffix(server, "_") + "%5F"
	}
	if strings.HasPrefix(method, "_") {
		method = "%5F" + strings.TrimPrefix(method, "_")
	}
	return "mcp__" + server + "__" + method
}

func IsRoleMCPTarget(target string) bool {
	return strings.HasPrefix(target, "mcp__project/") || strings.HasPrefix(target, "mcp__user/") || strings.HasPrefix(target, "mcp__self/")
}

func escapeMCPSourcePrefix(target string) string {
	if IsRoleMCPTarget(target) {
		return strings.Replace(target, "/", "%2F", 1)
	}
	return target
}

// MCPRestrictionAliases maps a role binding to its declared and shared service names.
// An inherited restriction can ask or deny. Approvals require the exact binding.
func MCPRestrictionAliases(target string) []string {
	if !IsRoleMCPTarget(target) {
		return nil
	}
	_, server, _ := strings.Cut(target, "/")
	var aliases []string
	if strings.HasPrefix(target, "mcp__self/") {
		if _, local, ok := strings.Cut(server, "/"); ok {
			aliases = append(aliases, "mcp__self/"+local)
			server = local
		}
	}
	return append(aliases, escapeMCPSourcePrefix("mcp__"+server))
}
