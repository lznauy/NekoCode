package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// ToolIdentity is a concrete server/tool pair, never a wildcard or display line.
type ToolIdentity struct{ Server, Tool string }

type capturedTool struct {
	identity   ToolIdentity
	server     *server
	definition toolDef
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
		seen := map[*server]bool{}
		for _, tool := range s.tools {
			_ = enc.Encode(tool.identity)
			_ = enc.Encode(tool.definition)
			_ = enc.Encode(tool.server.client.config)
			if seen[tool.server] {
				continue
			}
			seen[tool.server] = true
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
				current := !s.manager.closed && s.manager.servers[owner] == tool.server && s.manager.health[tool.server.name].Status == StatusReady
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
	defer m.mu.Unlock()
	out := &ToolSnapshot{manager: m}
	if m.closed {
		return out
	}
	for _, s := range m.servers {
		if m.health[s.name].Status != StatusReady {
			continue
		}
		for _, def := range s.tools {
			def.InputSchema = bytes.Clone(def.InputSchema)
			out.tools = append(out.tools, capturedTool{identity: ToolIdentity{s.name, def.Name}, server: s, definition: def})
		}
	}
	sort.Slice(out.tools, func(i, j int) bool {
		a, b := out.tools[i].identity, out.tools[j].identity
		if a.Server == b.Server {
			return a.Tool < b.Tool
		}
		return a.Server < b.Server
	})
	return out
}

// CaptureMethod freezes the connection and definition that one approval covers.
func (m *Manager) CaptureMethod(serverName, method string) *ToolSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := &ToolSnapshot{manager: m}
	s := m.servers[m.owners[serverName]]
	if s != nil && !m.closed && m.health[serverName].Status == StatusReady {
		for _, def := range s.tools {
			if def.Name == method {
				def.InputSchema = bytes.Clone(def.InputSchema)
				out.tools = []capturedTool{{ToolIdentity{serverName, method}, s, def}}
				break
			}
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
		out = append(out, tool.identity)
	}
	return out
}

// Filter returns another immutable view and cannot introduce new targets.
func (s *ToolSnapshot) Filter(allow func(ToolIdentity) bool) *ToolSnapshot {
	out := &ToolSnapshot{manager: s.manager}
	for _, tool := range s.tools {
		if allow(tool.identity) {
			out.tools = append(out.tools, tool)
		}
	}
	return out
}
func (s *ToolSnapshot) active(server *server) bool {
	s.manager.mu.Lock()
	defer s.manager.mu.Unlock()
	return !s.manager.closed && s.manager.servers[s.manager.owners[server.name]] == server
}

func (s *ToolSnapshot) find(serverName, toolName string) (capturedTool, error) {
	for _, tool := range s.tools {
		if tool.identity.Server == serverName && tool.identity.Tool == toolName {
			if !s.active(tool.server) {
				return capturedTool{}, fmt.Errorf("captured MCP server %q was replaced or closed; submit a new task", serverName)
			}
			return tool, nil
		}
	}
	return capturedTool{}, fmt.Errorf("MCP tool %q/%q is outside the captured task capability set", serverName, toolName)
}
func (s *ToolSnapshot) ListCapabilities() string {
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
		fmt.Fprintf(&out, "%s: %s\n", tool.identity.Server, toolLine(tool.definition))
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
	return s.manager.describeTool(serverName, tool.definition)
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
