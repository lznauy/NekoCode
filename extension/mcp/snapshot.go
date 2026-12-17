package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// ToolIdentity is a concrete server/tool pair, never a wildcard or display line.
type ToolIdentity struct{ Server, Tool string }

// Each connection publishes its definitions exactly once. Replacing a
// service creates a different server, so a capture only needs these pointers.
type capturedTool struct {
	server     *server
	definition *toolDef
}

func (t capturedTool) identity() ToolIdentity {
	return ToolIdentity{Server: t.server.name, Tool: t.definition.Name}
}

// ToolSnapshot binds exact ready tool definitions to their original connection.
// It shares a lifecycle-managed service, not main Agent state. Reconfiguration
// invalidates the binding rather than redirecting old authority to new code.
type ToolSnapshot struct {
	manager *Manager
	tools   []capturedTool
}

// BindingDigest identifies the selected endpoints and schemas without returning
// their connection settings (which may contain credentials).
func (s *ToolSnapshot) BindingDigest() string {
	return s.digest(false)
}

// ApprovalDigest additionally pins an unresolved module or launcher to its
// running instance. Reconnecting it requires a new method approval.
func (s *ToolSnapshot) ApprovalDigest() string {
	return s.digest(true)
}

func (s *ToolSnapshot) digest(forApproval bool) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	if s != nil {
		var previous *server
		for _, tool := range s.tools {
			_ = enc.Encode(tool.identity())
			_ = enc.Encode(tool.definition)
			_ = enc.Encode(tool.server.client.config)
			if tool.server == previous {
				continue
			}
			previous = tool.server
			client := tool.server.client
			if client.config.credentialName != "" {
				_ = enc.Encode(client.config.credentialName)
				_ = enc.Encode(client.config.credentialManifest)
			}
			if client.implementation != "" {
				_ = enc.Encode(client.implementation)
				if forApproval && client.launchInstance != "" {
					_ = enc.Encode(client.launchInstance)
				}
			}
			if s.manager != nil {
				s.manager.mu.Lock()
				owner := s.manager.owners[tool.server.name]
				_ = enc.Encode(owner)
				current := !s.manager.closed && s.manager.servers[owner] == tool.server && tool.server.ready()
				s.manager.mu.Unlock()
				if !current {
					_ = enc.Encode("service binding no longer active")
				}
			}
			if remote := tool.server.client.remote; remote != nil {
				if login := remote.auth.bindingRevision(); login != "" {
					_ = enc.Encode(login)
				}
			}
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (m *Manager) CaptureTools() *ToolSnapshot {
	m.mu.Lock()
	count := 0
	for _, s := range m.servers {
		count += len(s.tools)
	}
	out := &ToolSnapshot{manager: m, tools: make([]capturedTool, 0, count)}
	for _, s := range m.servers {
		if s.ready() {
			for i := range s.tools {
				out.tools = append(out.tools, capturedTool{s, &s.tools[i]})
			}
		}
	}
	m.mu.Unlock()
	slices.SortFunc(out.tools, func(a, b capturedTool) int {
		if a.server == b.server {
			return strings.Compare(a.definition.Name, b.definition.Name)
		}
		return strings.Compare(a.server.name, b.server.name)
	})
	return out
}

// CaptureMethod freezes the connection and definition that one approval covers.
func (m *Manager) CaptureMethod(serverName, method string) *ToolSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := &ToolSnapshot{manager: m}
	s := m.servers[m.owners[serverName]]
	if s.ready() {
		if def := s.method(method); def != nil {
			out.tools = []capturedTool{{s, def}}
		}
	}
	return out
}

func (s *ToolSnapshot) CaptureMethod(serverName, method string) *ToolSnapshot {
	return s.Filter(func(id ToolIdentity) bool { return id.Server == serverName && id.Tool == method })
}

func (s *ToolSnapshot) Identities() []ToolIdentity {
	out := make([]ToolIdentity, 0, len(s.tools))
	for _, tool := range s.tools {
		out = append(out, tool.identity())
	}
	return out
}

// Filter returns another immutable view and cannot introduce new targets.
func (s *ToolSnapshot) Filter(allow func(ToolIdentity) bool) *ToolSnapshot {
	out := &ToolSnapshot{manager: s.manager}
	for _, tool := range s.tools {
		if allow(tool.identity()) {
			out.tools = append(out.tools, tool)
		}
	}
	return out
}

func (s *ToolSnapshot) active(server *server) bool {
	s.manager.mu.Lock()
	defer s.manager.mu.Unlock()
	return !s.manager.closed && s.manager.servers[s.manager.owners[server.name]] == server && server.ready()
}

func (s *ToolSnapshot) find(serverName, toolName string) (capturedTool, error) {
	for _, tool := range s.tools {
		if tool.server.name == serverName && tool.definition.Name == toolName {
			if !s.active(tool.server) {
				return capturedTool{}, fmt.Errorf("captured MCP server %q was replaced or closed, or is no longer ready; submit a new task", serverName)
			}
			return tool, nil
		}
	}
	if hint := s.serverNameHint(serverName, toolName); hint != "" {
		return capturedTool{}, fmt.Errorf("server name is incomplete; retry using server=%q", hint)
	}
	return capturedTool{}, fmt.Errorf("MCP tool %q/%q is outside the captured task capability set", serverName, toolName)
}

func (s *ToolSnapshot) ListCapabilities() string {
	return s.renderCapabilities(0)
}

// EnvironmentSummary keeps large role catalogs out of recurring model input.
// The capability tool still lists the full, currently available captured set.
func (s *ToolSnapshot) EnvironmentSummary() string {
	return s.renderCapabilities(8192)
}

func (s *ToolSnapshot) renderCapabilities(maxBytes int) string {
	var out strings.Builder
	var previous *server
	var active bool
	for _, tool := range s.tools {
		if previous != tool.server { // CaptureTools groups methods by server.
			previous, active = tool.server, s.active(tool.server)
		}
		if !active {
			continue
		}
		line := fmt.Sprintf("%s: %s\n", tool.server.name, toolLine(*tool.definition))
		if maxBytes > 0 && out.Len()+len(line) > maxBytes {
			return "Large MCP inventory. Use capability(action=list, query=...) with the identifier or distinctive task words. A unique match may include its input schema. Omit query for the full catalog via capability(action=list)."
		}
		out.WriteString(line)
	}
	if out.Len() == 0 {
		return "No MCP tools in this task's captured capability set."
	}
	return strings.TrimSpace(out.String())
}

func (s *ToolSnapshot) InspectTool(serverName, toolName string) (string, error) {
	tool, err := s.find(serverName, toolName)
	if err != nil {
		return "", err
	}
	return s.manager.describeTool(serverName, *tool.definition)
}

func (s *ToolSnapshot) CallServerTool(ctx context.Context, serverName, toolName string, args map[string]any) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	tool, err := s.find(serverName, toolName)
	if err != nil {
		return "", err
	}
	return s.manager.callTool(ctx, tool.server.client, tool.definition.Name, args)
}

// A role-local server may be supplied without its self/ prefix. Suggest the
// visible exact name on error, leaving selection and invocation to the caller.
func (s *ToolSnapshot) serverNameHint(name, method string) string {
	if s.manager == nil || !s.manager.roleSources || name == "" || strings.HasPrefix(name, "self/") {
		return ""
	}
	qualified := "self/" + name
	var candidate *server
	for _, tool := range s.tools {
		if tool.server.name == name {
			return ""
		}
		if tool.server.name == qualified && (method == "" || tool.definition.Name == method) {
			candidate = tool.server
		}
	}
	if candidate != nil && s.active(candidate) {
		return qualified
	}
	return ""
}

// ReadOnlyMethod checks the single method pinned before a nested MCP invocation.
func (s *ToolSnapshot) ReadOnlyMethod() bool {
	return len(s.tools) == 1 && s.tools[0].definition.Annotations != nil && s.tools[0].definition.Annotations.ReadOnlyHint
}
