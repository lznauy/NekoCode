package api

import (
	"nekocode/protocol"
)

// ConfigView is the configuration contract exposed to interaction surfaces.
type ConfigView struct {
	MCPRevisions           map[string]string          `json:"mcp_revisions,omitempty"`
	Path                   string                     `json:"path"`
	Exists                 bool                       `json:"exists"`
	Active                 string                     `json:"active"`
	AutoCompactPercent     int                        `json:"auto_compact_percent"`
	MaxConcurrentSubagents int                        `json:"max_concurrent_subagents,omitempty"`
	CompactionModel        string                     `json:"compaction_model,omitempty"`
	Providers              []ProviderConfig           `json:"providers"`
	Models                 []ModelConfig              `json:"models"`
	ImageGenModels         []ImageGenConfig           `json:"image_gen_models,omitzero"`
	ImageUnderstandModels  []ImageUnderstandConfig    `json:"image_understand_models,omitempty"`
	MCPServers             map[string]MCPServerConfig `json:"mcp_servers,omitempty"`
	Permissions            *PermissionsConfig         `json:"permissions,omitempty"`
	Workspaces             []WorkspaceConfig          `json:"workspaces,omitempty"`
	Jev                    *JevConfig                 `json:"jev,omitempty"`
}

type JevConfig protocol.JevConfig

// ProviderConfig preserves the editable provider groups. ConfigView.Models is
// derived catalog metadata and is never used as the persistence source.
type ProviderConfig protocol.ProviderConfig

type ModelConfig struct {
	Name            string       `json:"name"`
	Provider        string       `json:"provider"`
	APIKey          string       `json:"api_key"`
	Model           string       `json:"model"`
	BaseURL         string       `json:"base_url,omitempty"`
	Protocol        string       `json:"protocol,omitempty"`
	ReasoningEffort string       `json:"reasoning_effort,omitempty"`
	ContextWindow   int          `json:"context_window,omitempty"`
	Vision          *bool        `json:"vision,omitempty"`
	Profile         ModelProfile `json:"profile"`
}

// ModelProfile contains derived model metadata. It is read-only projection
// state: only ModelConfig's explicit fields are persisted.
type ModelProfile struct {
	ContextWindow       int      `json:"context_window"`
	ContextWindowSource string   `json:"context_window_source"`
	ReasoningEfforts    []string `json:"reasoning_efforts,omitempty"`
	ReasoningSource     string   `json:"reasoning_source,omitempty"`
	ReasoningReference  string   `json:"reasoning_reference,omitempty"`
}

// ModelSpec contains only the fields needed to resolve derived model metadata.
type ModelSpec struct {
	Provider      string `json:"provider"`
	BaseURL       string `json:"base_url,omitempty"`
	Model         string `json:"model"`
	Protocol      string `json:"protocol,omitempty"`
	ContextWindow int    `json:"context_window,omitempty"`
}

type ImageGenConfig protocol.ImageGenConfig

type ImageUnderstandConfig protocol.ImageUnderstandConfig

type MCPServerConfig protocol.MCPServerConfig

// MCPServerSpec names one transport-supplied MCP server configuration.
type MCPServerSpec struct {
	Name   string          `json:"name"`
	Config MCPServerConfig `json:"config"`
}

type PermissionsConfig struct {
	Allow   []string                 `json:"allow,omitempty"`
	Ask     []string                 `json:"ask,omitempty"`
	Deny    []string                 `json:"deny,omitempty"`
	Sandbox map[string]SandboxConfig `json:"sandbox,omitempty"`
}

type SandboxConfig struct {
	SandboxMode   string   `json:"sandbox_mode,omitempty"`
	Network       bool     `json:"network,omitempty"`
	WritableRoots []string `json:"writable_roots,omitempty"`
}

type WorkspaceConfig protocol.WorkspaceConfig
