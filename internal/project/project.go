// Package project reads optional configuration belonging to one project root.
// It does not change the process directory or grant filesystem permissions.
package project

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"nekocode/internal/cleanup"
	"nekocode/internal/config"
	"nekocode/internal/fs"
	"nekocode/internal/mcpconfig"
	"nekocode/protocol"
)

const MaxInstructionsBytes = 128 * 1024
const maxMCPBytes = 1024 * 1024

// Server is a complete project override, never a field-wise merge.
type Server struct {
	protocol.MCPServerConfig
	CWD string `json:"cwd"`
}

// Project holds the last valid contents of each independently optional file.
// The owner serializes Refresh with agent runs; Root remains fixed.
type Project struct {
	Root         string
	Instructions string
	Servers      map[string]Server
	Diagnostics  []string
	MCPError     error
}

func New(root string) (*Project, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("project root %q is not a directory", abs)
	}
	return &Project{Root: abs}, nil
}

func (p *Project) InstructionsPath() string { return filepath.Join(p.Root, "NEKOCODE.md") }
func (p *Project) MCPPath() string          { return filepath.Join(p.Root, ".nekocode", ".mcp.json") }

// Refresh retains the last valid value on read/parse failure. Missing files
// explicitly clear their value. Failures in one file do not block the other.
func (p *Project) Refresh() []error {
	return p.RefreshWithMCP(config.ReadMCPFiles(context.Background(), p.MCPPath(), false))
}

// RefreshWithMCP uses the same captured manifest as a caller loading user MCP.
func (p *Project) RefreshWithMCP(files config.MCPFiles) []error {
	var diagnostics []error
	data, err := readOptional(p.InstructionsPath(), MaxInstructionsBytes)
	if err == nil && !utf8.Valid(data) {
		err = fmt.Errorf("%s: expected UTF-8 text", p.InstructionsPath())
	}
	if err != nil {
		diagnostics = append(diagnostics, err)
	} else {
		p.Instructions = strings.TrimSpace(strings.TrimPrefix(string(data), "\ufeff"))
	}
	p.ApplyMCP(files)
	if p.MCPError != nil {
		diagnostics = append(diagnostics, p.MCPError)
	}
	p.Diagnostics = nil
	for _, err := range diagnostics {
		p.Diagnostics = append(p.Diagnostics, err.Error())
	}
	return diagnostics
}

// ApplyMCP updates only the captured project manifest. A failed read keeps
// the last good servers, but role binding must honor MCPError.
func (p *Project) ApplyMCP(files config.MCPFiles) {
	var servers map[string]Server
	err := files.ProjectErr
	if err == nil && files.Project != nil {
		servers, err = parseServers(p.MCPPath(), p.Root, files.Project)
	}
	p.MCPError = err
	if err == nil {
		registerServerCredentials(servers)
		p.Servers = servers
	}
}

func registerServerCredentials(servers map[string]Server) {
	for name, server := range servers {
		config.RegisterMCPCredentials(name, server.OAuthClientSecret, server.Env, server.Headers)
	}
}

func readOptional(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: expected a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	defer cleanup.Close(f)
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: exceeds %d bytes", path, limit)
	}
	return data, nil
}

func parseServers(path, root string, data []byte) (map[string]Server, error) {
	entries, err := mcpconfig.Entries(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// Validate in a stable order so diagnostics do not depend on map iteration.
	servers := make(map[string]Server, len(entries))
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		var raw Server
		raw.Enabled = true
		decoder := json.NewDecoder(bytes.NewReader(entries[name]))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&raw); err != nil {
			return nil, fmt.Errorf("%s: server %q: %w", path, name, err)
		}
		if !protocol.ValidMCPServerName(name) {
			return nil, fmt.Errorf("%s: invalid server name %q", path, name)
		}
		if err := mcpconfig.NormalizeServer(&raw.MCPServerConfig); err != nil {
			return nil, fmt.Errorf("%s: server %q: %w", path, name, err)
		}
		if raw.Enabled && raw.Command == "" && raw.URL == "" {
			return nil, fmt.Errorf("%s: server %q requires command", path, name)
		}
		if strings.ContainsRune(raw.CWD, '\x00') {
			return nil, fmt.Errorf("%s: server %q has NUL in working directory", path, name)
		}
		if !filepath.IsAbs(raw.CWD) {
			raw.CWD = filepath.Join(root, raw.CWD)
		}
		raw.CWD = filepath.Clean(raw.CWD)
		// A relative executable path is relative to its server. Bare names
		// still use PATH and arguments retain their exact spelling.
		if !filepath.IsAbs(raw.Command) && strings.ContainsAny(raw.Command, `/\`) {
			raw.Command = filepath.Join(raw.CWD, raw.Command)
		}
		servers[name] = raw
	}
	return servers, nil
}

// UpdateMCPEnabled preserves other entries, relative launch paths and arguments. A change in ownership or launch settings requires a workspace reload.
func (p *Project) UpdateMCPEnabled(ctx context.Context, name string, enabled bool, expectedTarget string) error {
	path := p.MCPPath()
	expected, owned := p.Servers[name]
	resolved, err := filepath.EvalSymlinks(path)
	if os.IsNotExist(err) && !owned {
		return nil
	}
	if err != nil {
		return err
	}
	unlock, err := config.LockProjectMCP(ctx, resolved)
	if err != nil {
		return err
	}
	defer unlock()
	currentTarget, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if currentTarget != resolved || (owned && expectedTarget != "" && currentTarget != expectedTarget) {
		return fmt.Errorf("MCP %q 的配置来源已变化，请执行 /workspace reload 后重试", name)
	}
	data, err := readOptional(resolved, maxMCPBytes)
	if err != nil {
		return err
	}
	servers, err := parseServers(path, p.Root, data)
	if err != nil {
		return err
	}
	current, exists := servers[name]
	if exists != owned || (owned && !reflect.DeepEqual(current, expected)) {
		return fmt.Errorf("MCP %q 的项目配置已变化，请执行 /workspace reload 后重试", name)
	}
	if !owned || current.Enabled == enabled {
		return nil
	}
	entries, err := mcpconfig.Entries(data)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(entries[name], &fields); err != nil {
		return err
	}
	fields["enabled"], _ = json.Marshal(enabled)
	entries[name], err = json.Marshal(fields)
	if err != nil {
		return err
	}
	data, err = fs.MarshalBoundedJSON(map[string]any{"mcpServers": entries}, maxMCPBytes)
	if err != nil {
		return err
	}
	servers, err = parseServers(path, p.Root, data)
	if err != nil {
		return err
	}
	if err = fs.WritePrivateAtomic(resolved, data); err != nil {
		return err
	}
	registerServerCredentials(servers)
	// Only the selected definition was approved by this menu operation.
	p.Servers = maps.Clone(p.Servers)
	p.Servers[name] = servers[name]
	return nil
}
