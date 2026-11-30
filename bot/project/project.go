// Package project reads optional configuration belonging to one project root.
// It does not change the process directory or grant filesystem permissions.
package project

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"

	"nekocode/bot/config"
	"nekocode/bot/internal/mcpconfig"
	"nekocode/protocol"
	"nekocode/util/fs"
	utilhttp "nekocode/util/http"
)

const MaxInstructionsBytes = 128 * 1024
const maxMCPBytes = 1024 * 1024

// Server is a complete project override, never a field-wise merge.
type Server struct {
	URL                    string            `json:"url,omitempty"`
	AllowInsecureHTTP      bool              `json:"allow_insecure_http,omitempty"`
	Headers                map[string]string `json:"headers,omitempty"`
	OAuthClientID          string            `json:"oauth_client_id,omitempty"`
	OAuthClientSecret      string            `json:"oauth_client_secret,omitempty"`
	OAuthClientMetadataURL string            `json:"oauth_client_metadata_url,omitempty"`
	OAuthCallbackPort      int               `json:"oauth_callback_port,omitempty"`

	Command string
	Args    []string
	Env     map[string]string
	CWD     string
	Enabled bool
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
	return p.RefreshWithMCP(config.ReadMCPFiles(p.MCPPath(), false))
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
	var servers map[string]Server
	err = files.ProjectErr
	if err == nil && files.Project != nil {
		servers, err = parseServers(p.MCPPath(), p.Root, files.Project)
	}
	p.MCPError = err
	if err != nil {
		diagnostics = append(diagnostics, err)
	} else {
		registerServerCredentials(servers)
		p.Servers = servers
	}
	p.Diagnostics = nil
	for _, err := range diagnostics {
		p.Diagnostics = append(p.Diagnostics, err.Error())
	}
	return diagnostics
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
	defer f.Close()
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
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	servers := make(map[string]Server, len(entries))
	for _, name := range names {
		var raw struct {
			protocol.MCPServerConfig
			CWD string `json:"cwd"`
		}
		raw.Enabled = true
		decoder := json.NewDecoder(bytes.NewReader(entries[name]))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&raw); err != nil {
			return nil, fmt.Errorf("%s: server %q: %w", path, name, err)
		}
		if name == "" || strings.TrimSpace(name) != name {
			return nil, fmt.Errorf("%s: invalid server name %q", path, name)
		}
		enabled := raw.Enabled
		raw.Command = strings.TrimSpace(raw.Command)
		var err error
		raw.URL, err = utilhttp.NormalizeServiceURL(raw.URL, raw.AllowInsecureHTTP)
		if err != nil {
			return nil, fmt.Errorf("%s: server %q URL: %w", path, name, err)
		}
		raw.OAuthClientMetadataURL, err = utilhttp.NormalizeSecureURL(raw.OAuthClientMetadataURL)
		if err != nil {
			return nil, fmt.Errorf("%s: server %q OAuth metadata URL: %w", path, name, err)
		}
		raw.OAuthClientID = strings.TrimSpace(raw.OAuthClientID)
		raw.OAuthClientSecret = strings.TrimSpace(raw.OAuthClientSecret)
		headers, err := utilhttp.NormalizeHeaders(raw.Headers)
		if err != nil {
			return nil, fmt.Errorf("%s: server %q: %w", path, name, err)
		}
		raw.Headers = headers
		if raw.URL != "" {
			if raw.Command != "" {
				return nil, fmt.Errorf("MCP server must specify command or URL, not both")
			}
		}
		if raw.OAuthCallbackPort < 0 || raw.OAuthCallbackPort > 65535 {
			return nil, fmt.Errorf("invalid OAuth callback port")
		}

		if enabled && strings.TrimSpace(raw.Command) == "" && raw.URL == "" {
			return nil, fmt.Errorf("%s: server %q requires command", path, name)
		}
		for _, value := range append([]string{raw.Command, raw.CWD}, raw.Args...) {
			if strings.ContainsRune(value, '\x00') {
				return nil, fmt.Errorf("%s: server %q has NUL in launch parameters", path, name)
			}
		}
		for key, value := range raw.Env {
			if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, '\x00') {
				return nil, fmt.Errorf("%s: server %q has invalid environment entry", path, name)
			}
		}
		cwd := raw.CWD
		if !filepath.IsAbs(cwd) {
			cwd = filepath.Join(root, cwd)
		}
		command := raw.Command
		// A relative executable path is relative to the server's cwd; bare
		// names continue to use PATH. Arguments are never rewritten.
		if !filepath.IsAbs(command) && strings.ContainsAny(command, `/\`) {
			command = filepath.Join(cwd, command)
		}
		servers[name] = Server{URL: raw.URL, AllowInsecureHTTP: raw.AllowInsecureHTTP, Headers: raw.Headers, OAuthClientID: raw.OAuthClientID, OAuthClientSecret: raw.OAuthClientSecret, OAuthClientMetadataURL: raw.OAuthClientMetadataURL, OAuthCallbackPort: raw.OAuthCallbackPort, Command: command, Args: raw.Args, Env: raw.Env,
			CWD: filepath.Clean(cwd), Enabled: enabled}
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
	p.Servers[name] = servers[name]
	return nil
}
