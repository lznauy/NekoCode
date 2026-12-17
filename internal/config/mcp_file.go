package config

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nekocode/internal/fs"
	"nekocode/internal/mcpconfig"
	"nekocode/protocol"
)

const maxMCPBytes = 1 << 20

// A process-scoped MAC pins displayed definitions without publishing hashes of credentials.
var mcpRevisionKey = []byte(rand.Text())

func MCPRevision(path, target, source, name string, settings any) string {
	mac := hmac.New(sha256.New, mcpRevisionKey)
	_ = json.NewEncoder(mac).Encode([]any{path, target, source, name, settings})
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func (cfg Config) UserMCPRevisions() map[string]string {
	if len(cfg.MCPServers) == 0 {
		return nil
	}
	path := MCPPath()
	target, _ := filepath.EvalSymlinks(path)
	revisions := make(map[string]string, len(cfg.MCPServers))
	for name, server := range cfg.MCPServers {
		revisions[name] = MCPRevision(path, target, "配置", name, server)
	}
	return revisions
}

// MCPFiles contains a project document and, when requested, the user definitions.
// The two sources have independent schemas and may report independent errors.
type MCPFiles struct {
	Project    []byte
	ProjectErr error
	User       map[string]MCPServerConfig
	UserErr    error
}

func sameConfigTarget(left, right string) bool {
	if left == right {
		return true
	}
	a, err := os.Stat(left)
	if err != nil {
		return false
	}
	b, err := os.Stat(right)
	return err == nil && os.SameFile(a, b)
}

func isUserMCPTarget(target string) bool { return sameConfigTarget(target, MCPPath()) }

// ReadMCPFiles takes one committed snapshot when both names point at the same
// document. Project-only reads stay independent of unrelated user settings.
func ReadMCPFiles(ctx context.Context, projectPath string, includeUser bool) MCPFiles {
	if !includeUser {
		return readMCPFiles(ctx, projectPath, false, false)
	}
	// Resolve the paths inside the snapshot: a dangling project link can
	// become a user manifest when a combined save creates its first file.
	files, err := readSettings(ctx, func() (MCPFiles, error) {
		return readMCPFiles(ctx, projectPath, true, true), nil
	})
	if ctx.Err() != nil {
		return MCPFiles{ProjectErr: ctx.Err(), UserErr: ctx.Err()}
	}
	if err != nil {
		// An unrelated project file remains usable on user recovery failure.
		files = readMCPFiles(ctx, projectPath, false, false)
		files.UserErr = err
	}
	if files.UserErr == nil {
		(&Config{MCPServers: files.User}).registerCredentials()
	}
	return files
}

func readMCPFiles(ctx context.Context, projectPath string, includeUser, settingsLocked bool) (files MCPFiles) {
	var shared bool
	if projectPath != "" {
		target, err := filepath.EvalSymlinks(projectPath)
		if err == nil {
			read := func() ([]byte, error) {
				return fs.ReadRegularFile(ctx, target, maxMCPBytes)
			}
			shared = isUserMCPTarget(target)
			if shared && !settingsLocked {
				files.Project, err = readSettings(ctx, read)
			} else {
				files.Project, err = read()
			}
		}
		if !os.IsNotExist(err) {
			files.ProjectErr = err
		}
	}
	if !includeUser {
		return files
	}
	switch {
	case !shared:
		files.User, files.UserErr = loadMCPFile(ctx, MCPPath())
	case files.ProjectErr != nil:
		files.UserErr = files.ProjectErr
	case files.Project != nil:
		files.User, files.UserErr = decodeUserMCP(MCPPath(), files.Project)
	}
	return files
}

func loadMCPFile(ctx context.Context, path string) (map[string]MCPServerConfig, error) {
	data, err := fs.ReadRegularFile(ctx, path, maxMCPBytes)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeUserMCP(path, data)
}

func decodeUserMCP(path string, data []byte) (map[string]MCPServerConfig, error) {
	_ = os.Chmod(path, 0600)
	servers, err := decodeMCPFile(data)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return servers, nil
}

// LoadPackageMCP reads a standalone definition within an opened role directory.
func LoadPackageMCP(ctx context.Context, root *os.Root) (map[string]MCPServerConfig, error) {
	data, err := fs.ReadRegularFileAt(ctx, root, ".mcp.json", maxMCPBytes)
	if err != nil {
		return nil, err
	}
	servers, err := decodeMCPFile(data)
	if err == nil {
		(&Config{MCPServers: servers}).registerCredentials()
	}
	return servers, err
}

func decodeMCPFile(data []byte) (map[string]MCPServerConfig, error) {
	entries, err := mcpconfig.Entries(data)
	if err != nil {
		return nil, err
	}
	servers := make(map[string]MCPServerConfig, len(entries))
	for name, raw := range entries {
		// Servers are enabled unless explicitly disabled.
		server := MCPServerConfig{Enabled: true}
		if err := decodeConfigJSON(raw, &server); err != nil {
			return nil, fmt.Errorf("mcp server %q: %w", name, err)
		}
		servers[name] = server
	}
	cfg := Config{MCPServers: servers}
	if err := cfg.validateMCPServers(); err != nil {
		return nil, err
	}
	return cfg.MCPServers, nil
}

func (cfg *Config) validateMCPServers() error {
	if cfg.MCPServers == nil {
		return nil
	}
	normalized := make(map[string]MCPServerConfig, len(cfg.MCPServers))
	for _, rawName := range slices.Sorted(maps.Keys(cfg.MCPServers)) {
		name := strings.TrimSpace(rawName)
		if !protocol.ValidMCPServerName(name) {
			return fmt.Errorf("mcp server name is required and must not contain NUL")
		}
		if _, exists := normalized[name]; exists {
			return fmt.Errorf("duplicate mcp server name %q", name)
		}
		srv := cfg.MCPServers[rawName]
		if srv.Env != nil {
			env := make(map[string]string, len(srv.Env))
			for k, v := range srv.Env {
				key := strings.TrimSpace(k)
				if _, found := env[key]; found {
					return fmt.Errorf("mcp server %q has duplicate env key %q", name, key)
				}
				env[key] = v
			}
			srv.Env = env
		}
		if err := mcpconfig.NormalizeServer(&srv); err != nil {
			return fmt.Errorf("mcp server %q: %w", name, err)
		}
		if srv.Command == "" && srv.URL == "" {
			return fmt.Errorf("mcp server %q command is required", name)
		}
		normalized[name] = srv
	}
	cfg.MCPServers = normalized
	return nil
}
