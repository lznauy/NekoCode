package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	logger "nekocode/internal/logging"
	modelcatalog "nekocode/provider/catalog"
)

func MCPPath() string { return filepath.Join(fs.NekocodeHome(), ".mcp.json") }

func Load() (*Config, error) { return LoadForRole(true) }

// LoadForRole reads host settings and only opens the user MCP file when referenced.
func LoadForRole(requireUserMCP bool) (*Config, error) {
	cfg, _, err := LoadWithProjectMCP(context.Background(), "", requireUserMCP)
	return cfg, err
}

// LoadWithProjectMCP captures startup settings and selected MCP sources in the
// same transaction. Project diagnostics remain independent of user settings.
func LoadWithProjectMCP(ctx context.Context, projectPath string, requireUserMCP bool) (*Config, MCPFiles, error) {
	var files MCPFiles
	cfg, err := readSettings(ctx, func() (*Config, error) {
		cfg, err := readMainConfig()
		if err != nil {
			return nil, err
		}
		files = readMCPFiles(ctx, projectPath, requireUserMCP, true)
		if files.UserErr != nil {
			return nil, files.UserErr
		}
		cfg.MCPServers = files.User
		cfg.userMCPSkipped = !requireUserMCP
		return cfg, nil
	})
	if err != nil {
		return nil, MCPFiles{}, err
	}
	cfg.registerCredentials()
	return cfg, files, nil
}

// Read the selected file through one verified handle, including permission
// tightening on load. Snapshot reads for saves and recovery leave its mode alone.
func readMainConfigBytes(path string, tightenPermissions bool) ([]byte, error) {
	file, err := fs.OpenRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(file)
	data, err := io.ReadAll(file)
	if err == nil && tightenPermissions {
		_ = file.Chmod(0600)
	}
	return data, err
}

func readMainConfig() (*Config, error) {
	cfg := Default.Clone()
	cfg.Catalog = modelcatalog.Load()
	data, err := readMainConfigBytes(Path(), true)
	if err == nil {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("config %s: %w", Path(), err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := validateMain(&cfg); err != nil {
		return nil, fmt.Errorf("config %s: %w", Path(), err)
	}
	return &cfg, nil
}

// Save replaces both parts of a complete configuration.
func Save(cfg Config) error {
	cfg = cfg.Clone()
	saveMCP := !cfg.userMCPSkipped || len(cfg.MCPServers) != 0
	return saveConfig(context.Background(), &cfg, nil, true, saveMCP)
}

// SaveChanges writes the edited sections and returns the settings to install, including
// concurrent edits to other servers when the MCP configuration was saved.
// Unrelated main-file edits stay on disk until reload: adopting them here
// could change a running role or its sandbox without a runtime transition.
func SaveChanges(ctx context.Context, previous, next Config) (Config, error) {
	next = next.Clone()
	// A full config may omit this section to inherit defaults. Removing an
	// existing list in an edit must persist an explicit empty array.
	if next.ImageGenModels == nil && previous.ImageGenModels != nil {
		next.ImageGenModels = []ImageGenConfig{}
	}
	mcpChanged := !sameMCPSettings(previous.MCPServers, next.MCPServers)
	next.userMCPSkipped = previous.userMCPSkipped && !mcpChanged
	if err := saveConfig(ctx, &next, &previous, !sameSettingsJSON(previous, next), mcpChanged); err != nil {
		return Config{}, err
	}
	return next, nil
}

// SameSettings compares both persisted configuration files and ignores runtime metadata.
func (c Config) SameSettings(other Config) bool {
	return sameSettingsJSON(c, other) && sameMCPSettings(c.MCPServers, other.MCPServers)
}

func sameMCPSettings(a, b map[string]MCPServerConfig) bool {
	return (len(a) == 0 && len(b) == 0) || sameSettingsJSON(a, b)
}

// Compare the persisted fields. Empty slices and maps returned by a settings
// client serialize like omitted optional fields, and the catalog is runtime-only.
func sameSettingsJSON(a, b any) bool {
	left, err := json.Marshal(a)
	if err != nil {
		return false
	}
	right, err := json.Marshal(b)
	return err == nil && bytes.Equal(left, right)
}

func saveConfig(ctx context.Context, cfg *Config, previous *Config, saveMain, saveMCP bool) error {
	if err := Validate(cfg); err != nil {
		return err
	}
	unlock, err := lockSettings(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	mainData, err := readMainConfigBytes(Path(), false)
	missingMain := os.IsNotExist(err)
	if err != nil && !missingMain {
		return err
	}
	saveMain = saveMain || (missingMain && !saveMCP)
	// Merge under the same lock that protects publication of both files.
	mainSettings := cfg
	if previous != nil && saveMain {
		merged := cfg.Clone()
		current := Default.Clone()
		current.Catalog = cfg.Catalog
		// Removing config.json resets every setting to its default.
		if !missingMain {
			if err := json.Unmarshal(mainData, &current); err != nil {
				return fmt.Errorf("config %s: %w", Path(), err)
			}
		}
		if err := mergeMainChanges(current, *previous, &merged); err != nil {
			return err
		}
		mainSettings = &merged
	}
	var mcpPath string
	if saveMCP {
		var release func()
		mcpPath, release, err = lockUserMCP(ctx)
		if err != nil {
			return err
		}
		defer release()
	}
	if saveMCP && previous != nil {
		current, err := loadMCPFile(ctx, mcpPath)
		if err != nil {
			return err
		}
		cfg.MCPServers, err = mergeMCPChanges(current, previous.MCPServers, cfg.MCPServers)
		if err != nil {
			return err
		}
	}

	var mainFile *stagedConfig
	if saveMain {
		data, err := json.MarshalIndent(mainSettings, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		if !bytes.Equal(data, mainData) {
			mainFile, err = stageConfig(Path(), data)
			if err != nil {
				return err
			}
			defer cleanup.Remove(mainFile.tmp)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if saveMCP {
		if err := saveMCPAndMain(ctx, mcpPath, cfg.MCPServers, mainFile, mainData); err != nil {
			return err
		}
	} else if mainFile != nil {
		// A main-only edit may skip parsing user MCP, but still cannot publish
		// main settings over the manifest when its link names the same target.
		if mcp, err := configTarget(MCPPath(), false); err == nil && sameConfigTarget(mcp, mainFile.path) {
			return fmt.Errorf("main config and MCP config resolve to the same file %s", mainFile.path)
		}
		if err := mainFile.commit(mainData); err != nil {
			return err
		}
	}
	// Filter credentials from both published files even when an unrelated
	// main-file edit will only be installed in the runtime on reload.
	published := *mainSettings
	published.MCPServers = cfg.MCPServers
	published.registerCredentials()
	return nil
}

// MergeEdits applies an editor's changes to the current runtime snapshot.
// Disk publication then checks the same edits against concurrent file changes.
func MergeEdits(current, base, draft Config) (Config, error) {
	draft = draft.Clone()
	draft.Catalog, base.Catalog = current.Catalog, current.Catalog
	if err := Validate(&draft); err != nil {
		return Config{}, err
	}
	if err := mergeMainChanges(current.Clone(), base, &draft); err != nil {
		return Config{}, err
	}
	servers, err := mergeMCPChanges(maps.Clone(current.MCPServers), base.MCPServers, draft.MCPServers)
	if err != nil {
		return Config{}, err
	}
	draft.MCPServers = servers
	return draft, nil
}

// A top-level setting (including a provider list) is one edit unit. Compare
// normalized persisted values so omitted defaults and runtime fields do not
// turn an unrelated edit into a conflict.
func mergeMainChanges(current, previous Config, next *Config) error {
	previous = previous.Clone()
	for _, c := range []*Config{&current, &previous} {
		if err := validateMain(c); err != nil {
			return err
		}
	}
	fields := func(c Config) (map[string]json.RawMessage, error) {
		data, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		var m map[string]json.RawMessage
		err = json.Unmarshal(data, &m)
		return m, err
	}
	before, err := fields(previous)
	if err != nil {
		return err
	}
	after, err := fields(*next)
	if err != nil {
		return err
	}
	merged, err := fields(current)
	if err != nil {
		return err
	}
	for key := range configFieldNames {
		if bytes.Equal(before[key], after[key]) || bytes.Equal(merged[key], after[key]) {
			continue
		}
		if !bytes.Equal(merged[key], before[key]) {
			return fmt.Errorf("setting %q changed in %s; reload settings and retry", key, Path())
		}
		if after[key] == nil {
			delete(merged, key)
		} else {
			merged[key] = after[key]
		}
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	result := Config{Catalog: next.Catalog, MCPServers: next.MCPServers, userMCPSkipped: next.userMCPSkipped}
	if err := json.Unmarshal(raw, &result); err != nil {
		return err
	}
	if err := validateMain(&result); err != nil {
		return err
	}
	*next = result
	return nil
}

// Only apply edits made against the caller's original snapshot. A repeated
// change is harmless, but a divergent edit to the same server must be retried.
func mergeMCPChanges(current, previous, next map[string]MCPServerConfig) (map[string]MCPServerConfig, error) {
	if current == nil {
		current = make(map[string]MCPServerConfig)
	}
	names := slices.AppendSeq(slices.Collect(maps.Keys(previous)), maps.Keys(next))
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		before, had := previous[name]
		after, want := next[name]
		if had == want && sameSettingsJSON(before, after) {
			continue
		}
		stored, exists := current[name]
		if exists == want && sameSettingsJSON(stored, after) {
			continue
		}
		if exists != had || !sameSettingsJSON(stored, before) {
			return nil, fmt.Errorf("MCP server %q changed in %s; reopen this window to load the current settings and retry", name, MCPPath())
		}
		if want {
			current[name] = after
		} else {
			delete(current, name)
		}
	}
	return current, nil
}

// Coordinate all writers, including a project manifest linking to the user file.
func lockUserMCP(ctx context.Context) (string, func(), error) {
	path, err := configTarget(MCPPath(), true)
	if err != nil {
		return "", nil, err
	}
	unlock, err := lockMCPManifest(ctx, path)
	if err != nil {
		return "", nil, err
	}
	current, err := configTarget(MCPPath(), false)
	if err != nil || current != path {
		unlock()
		if err != nil {
			return "", nil, err
		}
		return "", nil, fmt.Errorf("MCP configuration source changed; reload and retry")
	}
	return path, unlock, nil
}

// UpdateMCPEnabled verifies the selected record even for an idempotent request.
// Other clients' changes stay on disk until explicitly reloaded.
func UpdateMCPEnabled(ctx context.Context, name string, expected MCPServerConfig, enabled bool, expectedTarget string) error {
	release, err := lockSettings(ctx)
	if err != nil {
		return err
	}
	defer release()
	path, unlock, err := lockUserMCP(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if expectedTarget != "" && path != expectedTarget {
		return fmt.Errorf("MCP %q 的配置来源已变化，请执行 /workspace reload 后重试", name)
	}
	servers, err := loadMCPFile(ctx, path)
	if err != nil {
		return err
	}
	current, exists := servers[name]
	if !exists || !sameSettingsJSON(current, expected) {
		return fmt.Errorf("MCP %q 的用户配置已变化，请执行 /workspace reload 后重试", name)
	}
	if current.Enabled == enabled {
		return nil
	}
	current.Enabled = enabled
	servers[name] = current
	if err := saveMCPAndMain(ctx, path, servers, nil, nil); err != nil {
		return err
	}
	(&Config{MCPServers: servers}).registerCredentials()
	return nil
}

func saveMCPAndMain(ctx context.Context, path string, servers map[string]MCPServerConfig, main *stagedConfig, oldMain []byte) error {
	mainPath, err := configTarget(Path(), false)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && sameConfigTarget(path, mainPath) {
		return fmt.Errorf("main config and MCP config resolve to the same file %s", path)
	}
	before, err := fs.ReadRegularFile(ctx, path, maxMCPBytes)
	missing := os.IsNotExist(err)
	if err != nil && !missing {
		return err
	}
	if servers == nil {
		servers = map[string]MCPServerConfig{}
	}
	document := struct {
		Servers map[string]MCPServerConfig `json:"mcpServers"`
	}{servers}
	data, err := fs.MarshalBoundedJSON(document, maxMCPBytes)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if (missing && len(servers) == 0) || bytes.Equal(before, data) {
		return main.commit(oldMain)
	}
	mcp, err := stageConfig(path, data)
	if err != nil {
		return err
	}
	defer cleanup.Remove(mcp.tmp)
	if main == nil {
		return mcp.commit(before)
	}
	undo := configUndo{
		MainPath: main.path, MCPPath: mcp.path, OldMainHash: configHash(oldMain), NewMCPHash: configHash(data),
		OldMCP: before,
	}
	// Once publication begins, rollback must finish even if the caller exits.
	ctx = context.WithoutCancel(ctx)
	if err := undo.persist(); err != nil {
		return err
	}
	if err := mcp.commit(before); err != nil {
		return errors.Join(err, undo.recover(ctx, main.path, mcp.path))
	}
	if err := main.commit(oldMain); err != nil {
		return errors.Join(err, undo.recover(ctx, main.path, mcp.path))
	}
	// Both replacements are durable. A journal left behind is safe to recover
	// on the next access and must not prevent the caller installing this pair.
	if err := clearConfigUndo(); err != nil {
		logger.Log("clean up committed settings journal: %v", err)
	}
	return nil
}

type stagedConfig struct{ tmp, path string }

func (f *stagedConfig) commit(before []byte) error {
	if f == nil {
		return nil
	}
	if err := os.Rename(f.tmp, f.path); err != nil {
		return err
	}
	if err := fs.SyncDirectory(filepath.Dir(f.path)); err != nil {
		// Rename already made the new bytes visible. Restore the previous
		// file before returning a failure to the running configuration.
		return errors.Join(err, restoreConfigFile(f.path, before))
	}
	return nil
}

func configTarget(path string, createParents bool) (string, error) {
	// Resolve the final symlink chain, including links to a not-yet-created
	// file, so replacement updates the target without destroying the link.
	seen := make(map[string]bool)
	for {
		// Split preserves .. until directory links have been resolved.
		parent, name := filepath.Split(path)
		if createParents {
			if err := os.MkdirAll(parent, 0o755); err != nil {
				return "", err
			}
		}
		parent, err := filepath.EvalSymlinks(parent)
		if err != nil {
			return "", err
		}
		path = filepath.Join(parent, name)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return "", err
		}
		if info.IsDir() {
			return "", fmt.Errorf("configuration path %q is a directory", path)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			break
		}
		if seen[path] {
			return "", fmt.Errorf("configuration symlink cycle at %q", path)
		}
		seen[path] = true
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = parent + string(filepath.Separator) + target
		}
		path = target
	}
	return path, nil
}

func stageConfig(path string, data []byte) (*stagedConfig, error) {
	path, err := configTarget(path, true)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = os.Remove(tmp.Name())
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	ready = true
	return &stagedConfig{tmp.Name(), path}, nil
}
