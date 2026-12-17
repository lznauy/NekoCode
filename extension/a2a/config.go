// Package a2a connects the main agent to explicitly configured external agents.
package a2a

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"

	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	utilhttp "nekocode/internal/httpx"
	"nekocode/internal/secrets"
	"nekocode/internal/text"
	"nekocode/protocol"
)

// Card credentials apply only to the configured discovery URL.
type cardAuth struct {
	TLS          *tlsFiles `json:"tls,omitempty"`
	TokenEnv     string    `json:"bearer_token_env,omitempty"`
	BearerToken  string    `json:"bearer_token,omitempty"`
	APIKey       string    `json:"api_key,omitempty"`
	APIKeyEnv    string    `json:"api_key_env,omitempty"`
	APIKeyHeader string    `json:"api_key_header,omitempty"`
}

func (a cardAuth) usesAPIKey() bool { return a.APIKey != "" || a.APIKeyEnv != "" }

func (a cardAuth) hasCredential() bool {
	return a.usesAPIKey() || a.TokenEnv != "" || a.BearerToken != ""
}

func (a cardAuth) credential() (header, env, literal string) {
	if a.usesAPIKey() {
		header = a.APIKeyHeader
		if header == "" {
			header = "X-API-Key"
		}
		return header, a.APIKeyEnv, a.APIKey
	}
	return "Authorization", a.TokenEnv, a.BearerToken
}

func (a cardAuth) validateCredential() error {
	count := 0
	for _, field := range []string{a.TokenEnv, a.APIKeyEnv, a.BearerToken, a.APIKey} {
		if field != "" {
			count++
		}
	}
	if count > 1 {
		return fmt.Errorf("choose only one of bearer_token, api_key, bearer_token_env or api_key_env")
	}
	if a.TokenEnv != "" && !envPattern.MatchString(a.TokenEnv) {
		return fmt.Errorf("invalid bearer_token_env: use an environment variable name, or put the token in bearer_token")
	}
	if a.APIKeyEnv != "" && !envPattern.MatchString(a.APIKeyEnv) {
		return fmt.Errorf("invalid api_key_env: use an environment variable name, or put the key in api_key")
	}
	_, _, literal := a.credential()
	if !validCredentialValue(literal) {
		return fmt.Errorf("credential must contain only visible ASCII characters without spaces")
	}
	if a.APIKeyHeader != "" && (!a.usesAPIKey() || !validAPIKeyHeader(a.APIKeyHeader)) {
		return fmt.Errorf("api_key_header requires api_key or api_key_env and a non-reserved header name")
	}
	return nil
}

type agentConfig struct {
	TLS               *tlsFiles `json:"tls,omitempty"`
	CardAuth          *cardAuth `json:"card_auth,omitempty"`
	Enabled           *bool     `json:"enabled,omitempty"`
	Description       string    `json:"description,omitempty"`
	BaseURL           string    `json:"base_url,omitempty"`
	CardURL           string    `json:"card_url,omitempty"`
	AllowHTTP         bool      `json:"allow_insecure_http,omitempty"`
	TokenEnv          string    `json:"bearer_token_env,omitempty"`
	BearerToken       string    `json:"bearer_token,omitempty"`
	APIKey            string    `json:"api_key,omitempty"`
	APIKeyEnv         string    `json:"api_key_env,omitempty"`
	APIKeyHeader      string    `json:"api_key_header,omitempty"`
	WaitForCompletion bool      `json:"wait_for_completion,omitempty"`
}

func (a agentConfig) enabled() bool { return a.Enabled == nil || *a.Enabled }

func (a agentConfig) definition() agentConfig {
	a.Description = ""
	a.Enabled = nil
	return a
}

func (a agentConfig) statusLabel() string {
	if a.enabled() {
		return "已启用"
	}
	return "已停用"
}

func (a agentConfig) displayDescription() string {
	return strings.Join(strings.Fields(displayOutput(a.Description)), " ")
}

func (a agentConfig) taskAuth() cardAuth {
	return cardAuth{TLS: a.TLS, TokenEnv: a.TokenEnv, APIKeyEnv: a.APIKeyEnv, BearerToken: a.BearerToken, APIKey: a.APIKey, APIKeyHeader: a.APIKeyHeader}
}

type Manager struct {
	home         string
	session      func() string
	ask          protocol.QuestionFunc
	mu           sync.RWMutex
	configTarget string
	agents       map[string]agentConfig
	loadErr      error
}

var aliasPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
var envPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func New(home string, session func() string, ask protocol.QuestionFunc) *Manager {
	m := &Manager{home: home, session: session, ask: ask}
	_ = m.Reload(context.Background()) // Reload stores the error in m.loadErr.
	return m
}

func (m *Manager) path() string { return filepath.Join(m.home, ".a2a.json") }

// Called under m.mu. Bind a displayed action to the source and peer the user saw.
func (m *Manager) menuRevision(name string, cfg agentConfig) string {
	data, err := json.Marshal([3]any{m.configTarget, name, cfg.definition()})
	if err != nil {
		return "" // An empty --if-match is rejected by Command.
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

func (m *Manager) verifyMenuRevision(name, revision string) error {
	if revision != "" {
		cfg, ok := m.agents[name]
		if !ok || m.menuRevision(name, cfg) != revision {
			return fmt.Errorf("远程 Agent %q 的菜单已过期，请重新打开 /a2a 并核对目标", name)
		}
	}
	return nil
}

func (m *Manager) Reload(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	path := m.path()
	target, err := filepath.EvalSymlinks(path)
	var agents map[string]agentConfig
	if err == nil {
		agents, err = loadConfig(ctx, target)
	} else if errors.Is(err, os.ErrNotExist) {
		// A dangling link is a configured but unreadable source.
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			err = nil
			if _, oldErr := os.Lstat(filepath.Join(m.home, "a2a.json")); oldErr == nil {
				err = fmt.Errorf("unsupported configuration filename a2a.json; use %s", path)
			}
		}
	}
	if cancelled := ctx.Err(); cancelled != nil {
		return cancelled
	}
	// Only a read of the same source may fall back to its last valid agents.
	if target != m.configTarget {
		m.configTarget = target
		m.agents = nil
	}
	m.loadErr = err
	if err == nil {
		m.applyConfig(agents)
	}
	return err
}

func (m *Manager) applyConfig(agents map[string]agentConfig) {
	for _, agent := range agents {
		if agent.CardAuth != nil {
			_, env, literal := agent.CardAuth.credential()
			secrets.Register(os.Getenv(env), literal)
		}
		_, env, literal := agent.taskAuth().credential()
		secrets.Register(os.Getenv(env), literal)
	}
	m.agents = agents
}

const maxConfigBytes = 1 << 20

func loadConfig(ctx context.Context, path string) (map[string]agentConfig, error) {
	data, err := fs.ReadRegularFile(ctx, path, maxConfigBytes)
	if err != nil {
		return nil, err
	}
	return parseConfig(data)
}

func parseConfig(data []byte) (map[string]agentConfig, error) {
	var config struct {
		Agents map[string]agentConfig `json:"agents"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return nil, err
	}
	if decoder.Decode(new(any)) != io.EOF || config.Agents == nil {
		return nil, fmt.Errorf("expected one JSON object with an agents map")
	}
	keys := json.NewDecoder(bytes.NewReader(data))
	if _, err := keys.Token(); err != nil {
		return nil, err
	}
	if err := checkConfigKeys(keys, 0); err != nil {
		return nil, err
	}
	for name, a := range config.Agents {
		if !aliasPattern.MatchString(name) {
			return nil, fmt.Errorf("invalid agent alias %q", name)
		}
		if a.BaseURL != "" {
			if a.CardURL != "" {
				return nil, fmt.Errorf("%s: choose either base_url or card_url", name)
			}
			u, err := url.Parse(a.BaseURL)
			if err != nil || (u.EscapedPath() != "" && u.EscapedPath() != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
				return nil, fmt.Errorf("%s.base_url: use a service origin or specify the complete card_url", name)
			}
			if err := utilhttp.ValidateServiceURL(a.BaseURL, a.AllowHTTP); err != nil {
				return nil, fmt.Errorf("%s.base_url: %w", name, err)
			}
			a.CardURL = u.JoinPath(".well-known", "agent-card.json").String()
			config.Agents[name] = a
		} else if a.CardURL == "" {
			return nil, fmt.Errorf("%s: base_url or card_url is required", name)
		} else if err := utilhttp.ValidateServiceURL(a.CardURL, a.AllowHTTP); err != nil {
			return nil, fmt.Errorf("%s.card_url: %w", name, err)
		}
		if auth := a.CardAuth; auth != nil {
			if auth.TLS != nil {
				if err := auth.TLS.validate(); err != nil {
					return nil, fmt.Errorf("%s.card_auth.tls: %w", name, err)
				}
				if !strings.HasPrefix(a.CardURL, "https://") {
					return nil, fmt.Errorf("%s.card_auth.tls requires an HTTPS card_url", name)
				}
			}
			if !auth.hasCredential() && auth.TLS == nil {
				return nil, fmt.Errorf("%s.card_auth: provide a credential or TLS settings", name)
			}
			if err := auth.validateCredential(); err != nil {
				return nil, fmt.Errorf("%s.card_auth: %w", name, err)
			}
		}
		if a.TLS != nil {
			if err := a.TLS.validate(); err != nil {
				return nil, fmt.Errorf("%s.tls: %w", name, err)
			}
		}
		if err := a.taskAuth().validateCredential(); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return config.Agents, nil
}

// The typed decode above establishes the schema: every container is an object.
// Inspect its original keys before a toggle can write back a merged definition.
func checkConfigKeys(d *json.Decoder, depth int) error {
	seen := make(map[string]bool)
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		name := key.(string)
		if depth != 1 && name != strings.ToLower(name) {
			return fmt.Errorf("invalid configuration field %q; use lowercase field names", name)
		}
		if seen[name] {
			return fmt.Errorf("duplicate A2A configuration key %q", key)
		}
		seen[name] = true
		value, err := d.Token()
		if err != nil {
			return err
		}
		if value == json.Delim('{') {
			if err := checkConfigKeys(d, depth+1); err != nil {
				return err
			}
		}
	}
	_, err := d.Token()
	return err
}

func (m *Manager) inventory(includeDisabled bool) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var b strings.Builder
	fmt.Fprintln(&b, m.path())
	if m.loadErr != nil {
		fmt.Fprintf(&b, "Configuration error: %v. Fix the file and run /a2a reload.\n", m.loadErr)
		if !includeDisabled || len(m.agents) == 0 {
			return displayOutput(b.String())
		}
		b.WriteString("Showing last valid definitions.\n")
	}
	listed := false
	for _, name := range slices.Sorted(maps.Keys(m.agents)) {
		cfg := m.agents[name]
		label := name
		if includeDisabled {
			label += " · " + cfg.statusLabel()
		} else if !cfg.enabled() {
			continue
		}
		fmt.Fprintf(&b, "%s  %s\n", label, cfg.displayDescription())
		listed = true
	}
	if !listed {
		b.WriteString("No enabled external agents. Use /a2a setup for a configuration example.")
	}
	return secrets.Redact(text.NormalizeTerminalOutput(strings.TrimSpace(b.String())))
}

// Serialize menu edits across NekoCode processes and re-read the file under
// the lock, preserving definitions that were edited since the last reload.
func (m *Manager) setEnabled(ctx context.Context, name string, enabled bool, revision string) error {
	source := m.path()
	path, err := filepath.EvalSymlinks(source)
	if err != nil {
		return err
	}
	unlock, err := filelock.AcquireContext(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loadErr != nil {
		return fmt.Errorf("修正配置后请运行 /a2a reload：%w", m.loadErr)
	}
	if err := m.verifyMenuRevision(name, revision); err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(source)
	if err != nil {
		return err
	}
	if resolved != path || (m.configTarget != "" && m.configTarget != path) {
		return fmt.Errorf("A2A configuration source changed; run /a2a reload and retry")
	}

	data, err := fs.ReadRegularFile(ctx, path, maxConfigBytes)
	if err != nil {
		return err
	}
	agents, err := parseConfig(data)
	if err != nil {
		m.loadErr = err
		return err
	}
	cfg, ok := agents[name]
	if !ok {
		return fmt.Errorf("unknown A2A agent %q", name)
	}
	// A stale menu names an alias. Keep edits to other agents and this
	// one's label, but never toggle a different peer or credential binding.
	if previous, known := m.agents[name]; !known || !reflect.DeepEqual(previous.definition(), cfg.definition()) {
		return fmt.Errorf("A2A agent %q definition changed; run /a2a reload and retry", name)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if cfg.enabled() != enabled {
		cfg.Enabled = &enabled
		agents[name] = cfg
		// CardURL is derived at load time when the user specified a base URL.
		onDisk := maps.Clone(agents)
		for alias, entry := range onDisk {
			if entry.BaseURL != "" {
				entry.CardURL = ""
				onDisk[alias] = entry
			}
		}
		data, err = fs.MarshalBoundedJSON(map[string]any{"agents": onDisk}, maxConfigBytes)
		if err != nil {
			return err
		}
		if err := fs.WritePrivateAtomic(path, data); err != nil {
			return err
		}
	}
	// Other peers may have been replaced on disk. Only reload may adopt them.
	m.agents[name] = cfg
	return nil
}
