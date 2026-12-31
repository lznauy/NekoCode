package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nekocode/internal/fs"
	utilhttp "nekocode/internal/httpx"
	"nekocode/protocol"
	modelcatalog "nekocode/provider/catalog"
	"nekocode/tools/permission"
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
	BaseModel       string `json:"base_model,omitempty"`
	BaseURL         string `json:"base_url,omitempty"`
	Protocol        string `json:"protocol,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// ContextWindow overrides the context window for this model. When 0,
	// the window is resolved from the public catalog, built-in table, then Default.
	ContextWindow int `json:"context_window,omitempty"`
	// MaxTokens optionally overrides the per-request output token limit for this model.
	MaxTokens int `json:"max_tokens,omitempty"`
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
	out.ImageUnderstandModels = slices.Clone(c.ImageUnderstandModels)
	out.Workspaces = slices.Clone(c.Workspaces)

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

	if err := cfg.validateSelection(); err != nil {
		return err
	}
	if err := cfg.validateImageModels(); err != nil {
		return err
	}
	if err := validateJev(cfg.Jev); err != nil {
		return err
	}
	for i := range cfg.Workspaces {
		w := &cfg.Workspaces[i]
		w.Path = strings.TrimSpace(w.Path)
		w.Access = strings.TrimSpace(w.Access)
		if w.Path == "" {
			return fmt.Errorf("workspace #%d path is required", i+1)
		}
		switch w.Access {
		case "":
			w.Access = "read-only"
		case "read-only", "read-write":
		default:
			return fmt.Errorf("workspace %q access must be read-only or read-write", w.Path)
		}
	}
	return nil
}

// Generation names are case-sensitive. Image understanding uses case-insensitive lookup.
func (cfg *Config) validateImageModels() error {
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
		m.ModelRef = strings.TrimSpace(m.ModelRef)
		m.Provider = strings.TrimSpace(m.Provider)
		m.APIKey = strings.TrimSpace(m.APIKey)
		m.Model = strings.TrimSpace(m.Model)
		m.BaseURL = strings.TrimSpace(m.BaseURL)
		m.Protocol = strings.ToLower(strings.TrimSpace(m.Protocol))
		if m.Name == "" {
			return fmt.Errorf("image understand model #%d name is required", i+1)
		}
		nameKey := strings.ToLower(m.Name)
		if imageUnderstandSeen[nameKey] {
			return fmt.Errorf("duplicate image understand model name %q", m.Name)
		}
		imageUnderstandSeen[nameKey] = true
		resolved, err := cfg.resolveImageModel(*m)
		if err != nil {
			return err
		}
		if resolved.Provider == "" {
			return fmt.Errorf("image understand model %q provider is required", m.Name)
		}
		if resolved.Model == "" {
			return fmt.Errorf("image understand model %q model id is required", m.Name)
		}
		if !validProtocol(resolved.Protocol) {
			return fmt.Errorf("image understand model %q protocol must be openai, openai-responses, or anthropic", m.Name)
		}
	}
	return nil
}

// Resolve the entire connection together so an image entry cannot redirect
// a referenced provider's credentials to another endpoint.
func (cfg *Config) resolveImageModel(m ImageUnderstandConfig) (ImageUnderstandConfig, error) {
	if m.ModelRef != "" {
		if m.Provider != "" || m.Model != "" || m.APIKey != "" || m.BaseURL != "" || m.Protocol != "" {
			return ImageUnderstandConfig{}, fmt.Errorf("image understand model %q cannot combine model_ref with inline connection settings", m.Name)
		}
		model, ok := cfg.LookupModelConfig(m.ModelRef)
		if !ok {
			return ImageUnderstandConfig{}, fmt.Errorf("image understand model %q references unknown model %q", m.Name, m.ModelRef)
		}
		m.ModelRef = ""
		m.Provider, m.Model = model.Provider, model.Model
		m.APIKey, m.BaseURL, m.Protocol = model.APIKey, model.effectiveBaseURL(), model.Protocol
		if m.Protocol == "" {
			m.Protocol = "openai"
		}
	}
	if _, err := utilhttp.NormalizeSecureURL(m.BaseURL); err != nil {
		return ImageUnderstandConfig{}, fmt.Errorf("image understand model %q base URL: %w", m.Name, err)
	}
	return m, nil
}

// ResolvedImageUnderstandModels returns tool settings from a validated config.
// Keep credentials out of the editable image entries, including after rotation.
func (cfg *Config) ResolvedImageUnderstandModels() []ImageUnderstandConfig {
	models := slices.Clone(cfg.ImageUnderstandModels)
	for i, m := range models {
		resolved, err := cfg.resolveImageModel(m)
		if err != nil {
			return nil
		}
		models[i] = resolved
	}
	return models
}

func validateJev(jev *JevConfig) error {
	if jev == nil {
		return nil
	}
	jev.APIKey = strings.TrimSpace(jev.APIKey)
	jev.Model = strings.TrimSpace(jev.Model)
	jev.BaseURL = strings.TrimSpace(jev.BaseURL)
	if jev.KeepThreshold != nil && (*jev.KeepThreshold < 0 || *jev.KeepThreshold > 1) {
		return fmt.Errorf("invalid jev keep_threshold: must be between 0 and 1")
	}
	if jev.BaseURL != "" {
		if err := utilhttp.ValidateSecureURL(jev.BaseURL); err != nil {
			return err
		}
	}
	if jev.Model != "" && !strings.HasPrefix(jev.Model, "jev-") {
		return fmt.Errorf("invalid jev model %q: expected a jev-* model id", jev.Model)
	}
	return nil
}

var reasoningEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// ParseReasoningEffort normalizes a configured or command-line value. Auto
// is the user-facing spelling of the empty provider-default value.
func ParseReasoningEffort(value string) (string, bool) {
	effort := strings.ToLower(strings.TrimSpace(value))
	if automaticEffort(effort) {
		return ReasoningAuto, true
	}
	return effort, slices.Contains(reasoningEfforts, effort)
}

func automaticEffort(normalized string) bool {
	return normalized == ReasoningAuto || normalized == "auto"
}

// CompactionModelFor follows the parent conversation when no separate
// summarizer is configured, even if a worker overrides its own model.
func (c *Config) CompactionModelFor(parent ModelConfig) ModelConfig {
	if c.CompactionModel == "" {
		return parent
	}
	return c.ResolveModel(c.CompactionModel)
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
