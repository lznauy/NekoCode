package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nekocode/bot/extension/tool/runtime/permission"
	"nekocode/bot/modelcatalog"
	"nekocode/protocol"
	"nekocode/util/fs"
	utilhttp "nekocode/util/http"
)

func Path() string {
	return filepath.Join(fs.NekocodeHome(), "config.json")
}

func Exists() bool {
	_, err := os.Stat(Path())
	return err == nil
}

type ModelConfig struct {
	catalog         *modelcatalog.Catalog
	Name            string `json:"name"`
	Provider        string `json:"provider"`
	APIKey          string `json:"api_key"`
	Model           string `json:"model"`
	BaseURL         string `json:"base_url,omitempty"`
	Protocol        string `json:"protocol,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// ContextWindow overrides the context window for this model. When 0,
	// the window is resolved from the public catalog, built-in table, then Default.
	ContextWindow int `json:"context_window,omitempty"`
	// Vision controls native image input (multimodal). nil resolves from
	// the built-in model table (false for unknown models); an explicit
	// value always overrides it. When enabled, pasted images are sent to
	// the model as image content parts instead of only being available
	// through the image_understand tool.
	Vision *bool `json:"vision,omitempty"`
}

type ImageGenConfig = protocol.ImageGenConfig

type ImageUnderstandConfig = protocol.ImageUnderstandConfig

type MCPServerConfig = protocol.MCPServerConfig

type PermissionsConfig = permission.PermissionsDecl

type SandboxConfig = permission.SandboxProfile

type WorkspaceConfig = protocol.WorkspaceConfig

type Config struct {
	userMCPSkipped bool
	// Catalog is a runtime-only immutable snapshot, never saved as an override.
	Catalog                *modelcatalog.Catalog      `json:"-"`
	Active                 string                     `json:"active"`                     // name of the active model
	CompactionModel        string                     `json:"compaction_model,omitempty"` // optional context-compaction model reference; empty uses the active model
	AutoCompactPercent     int                        `json:"auto_compact_percent,omitempty"`
	MaxConcurrentSubagents int                        `json:"max_concurrent_subagents,omitempty"`
	Providers              []ProviderConfig           `json:"providers"`
	ImageGenModels         []ImageGenConfig           `json:"image_gen_models,omitzero"`         // text-to-image models
	ImageUnderstandModels  []ImageUnderstandConfig    `json:"image_understand_models,omitempty"` // image-to-text models
	MCPServers             map[string]MCPServerConfig `json:"-"`                                 // persisted in .mcp.json
	Permissions            *PermissionsConfig         `json:"permissions,omitempty"`
	Workspaces             []WorkspaceConfig          `json:"workspaces,omitempty"`
	Jev                    *JevConfig                 `json:"jev,omitempty"` // optional "System One" decision engine (e.g. context-compaction relevance pruning)
}

type JevConfig = protocol.JevConfig

// DefaultContextWindow is the final fallback context window for models the
// built-in table does not know and no config value overrides.
const DefaultContextWindow = 128000

// DefaultAutoCompactPercent starts full-summary compaction before the model's
// context window is exhausted, leaving room for the summary request and output.
const DefaultAutoCompactPercent = 80

const DefaultMaxConcurrentSubagents = 8

var Default = Config{
	Active:                 "deepseek/default",
	AutoCompactPercent:     DefaultAutoCompactPercent,
	MaxConcurrentSubagents: DefaultMaxConcurrentSubagents,
	Providers: []ProviderConfig{{
		Name: "deepseek", BaseURL: "https://api.deepseek.com/v1", Protocol: "openai",
		Models: []ModelDefinition{{Name: "default", Model: "deepseek-v4-flash"}},
	}},
	ImageGenModels: []ImageGenConfig{
		{
			Name:     "jimeng",
			Provider: "jimeng",
			Model:    "jimeng_t2i_v31",
			BaseURL:  "https://visual.volcengineapi.com",
		},
	},
}

// EffectiveContextWindow resolves the context window for the active model:
// the per-model override wins, then exact catalog metadata, the compatibility
// table and DefaultContextWindow (128000). The catalog snapshot is fixed when
// configuration is loaded; getters do not access the filesystem or network.
func (c *Config) EffectiveContextWindow() int {
	return c.ActiveModelConfig().EffectiveContextWindow()
}

func (c *Config) EffectiveAutoCompactPercent() int {
	if c.AutoCompactPercent >= 1 && c.AutoCompactPercent <= 99 {
		return c.AutoCompactPercent
	}
	return DefaultAutoCompactPercent
}

func (c *Config) EffectiveMaxConcurrentSubagents() int {
	if c.MaxConcurrentSubagents > 0 {
		return c.MaxConcurrentSubagents
	}
	return DefaultMaxConcurrentSubagents
}

// Clone returns an independently mutable configuration value.
func (c Config) Clone() Config {
	out := c
	out.Providers = slices.Clone(c.Providers)
	for i := range out.Providers {
		out.Providers[i].Models = slices.Clone(c.Providers[i].Models)
		for j := range out.Providers[i].Models {
			if value := c.Providers[i].Models[j].Vision; value != nil {
				vision := *value
				out.Providers[i].Models[j].Vision = &vision
			}
		}
	}
	out.ImageGenModels = slices.Clone(c.ImageGenModels)
	out.ImageUnderstandModels = append([]ImageUnderstandConfig(nil), c.ImageUnderstandModels...)
	out.Workspaces = append([]WorkspaceConfig(nil), c.Workspaces...)

	if c.MCPServers != nil {
		out.MCPServers = make(map[string]MCPServerConfig, len(c.MCPServers))
		for name, server := range c.MCPServers {
			out.MCPServers[name] = server.Clone()
		}
	}
	if c.Permissions != nil {
		permissions := c.Permissions.Clone()
		out.Permissions = &permissions
	}
	out.Jev = c.Jev.Clone()
	return out
}

func Validate(cfg *Config) error {
	if err := validateMain(cfg); err != nil {
		return err
	}
	return cfg.validateMCPServers()
}

func validateMain(cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	if cfg.Permissions != nil {
		if err := cfg.Permissions.Validate(); err != nil {
			return err
		}
	}
	if err := cfg.validateProviders(); err != nil {
		return err
	}
	if cfg.AutoCompactPercent == 0 {
		cfg.AutoCompactPercent = DefaultAutoCompactPercent
	}
	if cfg.AutoCompactPercent < 1 || cfg.AutoCompactPercent > 99 {
		return fmt.Errorf("auto_compact_percent must be between 1 and 99")
	}
	if cfg.MaxConcurrentSubagents < 0 {
		return fmt.Errorf("max_concurrent_subagents must be a positive integer (0 uses the default)")
	}
	if cfg.MaxConcurrentSubagents == 0 {
		cfg.MaxConcurrentSubagents = DefaultMaxConcurrentSubagents
	}

	models := cfg.AllModels()
	seen := make(map[string]bool, len(models))
	for _, model := range models {
		seen[model.Name] = true
	}
	cfg.Active = strings.TrimSpace(cfg.Active)
	if cfg.Active == "" {
		cfg.Active = models[0].Name
	}
	if !seen[cfg.Active] {
		return fmt.Errorf("active model %q does not exist; use provider/model", cfg.Active)
	}
	cfg.CompactionModel = strings.TrimSpace(cfg.CompactionModel)
	if cfg.CompactionModel != "" && !seen[cfg.CompactionModel] {
		return fmt.Errorf("compaction model %q does not exist; use provider/model", cfg.CompactionModel)
	}

	imageSeen := make(map[string]bool, len(cfg.ImageGenModels))
	for i := range cfg.ImageGenModels {
		m := &cfg.ImageGenModels[i]
		m.Name = strings.TrimSpace(m.Name)
		m.Provider = strings.TrimSpace(m.Provider)
		m.APIKey = strings.TrimSpace(m.APIKey)
		m.SecretKey = strings.TrimSpace(m.SecretKey)
		m.BaseURL = strings.TrimSpace(m.BaseURL)
		m.Model = strings.TrimSpace(m.Model)
		if m.Name == "" {
			return fmt.Errorf("image model #%d name is required", i+1)
		}
		if imageSeen[m.Name] {
			return fmt.Errorf("duplicate image model name %q", m.Name)
		}
		imageSeen[m.Name] = true
		if m.Provider == "" {
			return fmt.Errorf("image model %q provider is required", m.Name)
		}
	}

	imageUnderstandSeen := make(map[string]bool, len(cfg.ImageUnderstandModels))
	for i := range cfg.ImageUnderstandModels {
		m := &cfg.ImageUnderstandModels[i]
		m.Name = strings.TrimSpace(m.Name)
		m.Provider = strings.TrimSpace(m.Provider)
		m.APIKey = strings.TrimSpace(m.APIKey)
		m.Model = strings.TrimSpace(m.Model)
		var err error
		m.BaseURL, err = utilhttp.NormalizeSecureURL(m.BaseURL)
		if err != nil {
			return fmt.Errorf("image understand model %q base URL: %w", m.Name, err)
		}
		m.Protocol = strings.ToLower(strings.TrimSpace(m.Protocol))
		if m.Name == "" {
			return fmt.Errorf("image understand model #%d name is required", i+1)
		}
		nameKey := strings.ToLower(m.Name)
		if imageUnderstandSeen[nameKey] {
			return fmt.Errorf("duplicate image understand model name %q", m.Name)
		}
		imageUnderstandSeen[nameKey] = true
		if m.Provider == "" {
			return fmt.Errorf("image understand model %q provider is required", m.Name)
		}
		if m.Model == "" {
			return fmt.Errorf("image understand model %q model id is required", m.Name)
		}
		if m.Protocol != "" && m.Protocol != "openai" && m.Protocol != "anthropic" {
			return fmt.Errorf("image understand model %q protocol must be openai or anthropic", m.Name)
		}
	}

	if cfg.Jev != nil {
		cfg.Jev.APIKey = strings.TrimSpace(cfg.Jev.APIKey)
		cfg.Jev.Model = strings.TrimSpace(cfg.Jev.Model)
		cfg.Jev.BaseURL = strings.TrimSpace(cfg.Jev.BaseURL)
		if cfg.Jev.KeepThreshold != nil && (*cfg.Jev.KeepThreshold < 0 || *cfg.Jev.KeepThreshold > 1) {
			return fmt.Errorf("invalid jev keep_threshold: must be between 0 and 1")
		}
		if cfg.Jev.BaseURL != "" {
			if err := utilhttp.ValidateSecureURL(cfg.Jev.BaseURL); err != nil {
				return err
			}
		}
		if cfg.Jev.Model != "" && !strings.HasPrefix(cfg.Jev.Model, "jev-") {
			return fmt.Errorf("invalid jev model %q: expected a jev-* model id", cfg.Jev.Model)
		}
	}

	for i := range cfg.Workspaces {
		cfg.Workspaces[i].Path = strings.TrimSpace(cfg.Workspaces[i].Path)
		cfg.Workspaces[i].Access = strings.TrimSpace(cfg.Workspaces[i].Access)
		if cfg.Workspaces[i].Path == "" {
			return fmt.Errorf("workspace #%d path is required", i+1)
		}
		switch cfg.Workspaces[i].Access {
		case "", "read-only", "read-write":
			if cfg.Workspaces[i].Access == "" {
				cfg.Workspaces[i].Access = "read-only"
			}
		default:
			return fmt.Errorf("workspace %q access must be read-only or read-write", cfg.Workspaces[i].Path)
		}
	}

	return nil
}

var reasoningEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// ParseReasoningEffort normalizes a configured or command-line value. Auto
// is the user-facing spelling of the empty provider-default value.
func ParseReasoningEffort(value string) (string, bool) {
	effort := strings.ToLower(strings.TrimSpace(value))
	if effort == "" || effort == "auto" {
		return "", true
	}
	for _, candidate := range reasoningEfforts {
		if effort == candidate {
			return effort, true
		}
	}
	return effort, false
}

// ResolveModel looks up a named model. Empty names use the active model.
// Unknown names use the active provider settings with the given model name.
func (c *Config) ResolveModel(name string) ModelConfig {
	if name == "" {
		return c.ActiveModelConfig()
	}
	if fm, ok := c.LookupModelConfig(name); ok {
		return fm
	}
	am := c.ActiveModelConfig()
	am.Model = name
	return am
}

// ActiveModelConfig returns the ModelConfig for the currently active model.
func (c *Config) ActiveModelConfig() ModelConfig {
	for _, m := range c.AllModels() {
		if m.Name == c.Active {
			return m
		}
	}
	// Fallback to first model if active not found
	if len(c.AllModels()) > 0 {
		return c.AllModels()[0]
	}
	return ModelConfig{}
}

// LookupModelConfig returns the ModelConfig for a named model.
func (c *Config) LookupModelConfig(name string) (ModelConfig, bool) {
	for _, m := range c.AllModels() {
		if m.Name == name {
			return m, true
		}
	}
	return ModelConfig{}, false
}

// AllModelNames returns all available model names.
func (c *Config) AllModelNames() []string {
	names := make([]string, 0, len(c.AllModels()))
	for _, m := range c.AllModels() {
		names = append(names, m.Name)
	}
	return names
}

// SwitchModel switches to the named model. Returns false if not found.
func (c *Config) SwitchModel(name string) bool {
	for _, m := range c.AllModels() {
		if m.Name == name {
			c.Active = name
			return true
		}
	}
	return false
}
