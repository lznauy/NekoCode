package protocol

// ProviderConfig owns connection settings shared by its models.
type ProviderConfig struct {
	Name     string            `json:"name"`
	BaseURL  string            `json:"base_url,omitempty"`
	APIKey   string            `json:"api_key,omitempty"`
	Protocol string            `json:"protocol,omitempty"`
	Models   []ModelDefinition `json:"models"`
}

type ImageGenConfig struct {
	Name      string `json:"name"`
	Provider  string `json:"provider"`
	APIKey    string `json:"api_key"`
	SecretKey string `json:"secret_key"`
	BaseURL   string `json:"base_url,omitempty"`
	Model     string `json:"model,omitempty"`
}

// ImageUnderstandConfig describes a multimodal model used by the
// image_understand tool. ModelRef selects a configured provider/model.
// Inline connections use Provider as a label and Protocol for the wire format.
type ImageUnderstandConfig struct {
	Name     string `json:"name"`
	ModelRef string `json:"model_ref,omitempty"`
	Provider string `json:"provider,omitempty"`
	APIKey   string `json:"api_key,omitempty"`
	Model    string `json:"model,omitempty"`
	BaseURL  string `json:"base_url,omitempty"`
	Protocol string `json:"protocol,omitempty"`
}

type WorkspaceConfig struct {
	Path   string `json:"path"`
	Access string `json:"access,omitempty"`
}

// JevConfig enables the optional Jev decision engine. Only api_key (or the
// TYPESAFE_API_KEY environment variable) is required — every other field
// carries a sensible default, so a minimal config is three lines:
//
//	"jev": { "api_key": "..." }
type JevConfig struct {
	APIKey        string   `json:"api_key,omitempty"`        // falls back to the TYPESAFE_API_KEY environment variable
	Model         string   `json:"model,omitempty"`          // default jev-latest; pin jev-1.x for stable thresholds
	BaseURL       string   `json:"base_url,omitempty"`       // default https://api.typesafe.ai/v1/systemone
	KeepThreshold *float64 `json:"keep_threshold,omitempty"` // noul below this prunes a tool result; default 0.2, explicit 0 disables pruning
	Enabled       *bool    `json:"enabled,omitempty"`        // master switch; nil/true enables the engine, explicit false disables it even when a key is present
}

// Clone keeps an editable settings snapshot independent of its source.
func (j *JevConfig) Clone() *JevConfig {
	if j == nil {
		return nil
	}
	out := *j
	if j.Enabled != nil {
		enabled := *j.Enabled
		out.Enabled = &enabled
	}
	if j.KeepThreshold != nil {
		threshold := *j.KeepThreshold
		out.KeepThreshold = &threshold
	}
	return &out
}

// PermissionsConfig contains editable values shared by the host and policy loader.
// Rule evaluation stays with the executor.
type PermissionsConfig struct {
	Allow   []string                 `json:"allow,omitempty"`
	Ask     []string                 `json:"ask,omitempty"`
	Deny    []string                 `json:"deny,omitempty"`
	Sandbox map[string]SandboxConfig `json:"sandbox,omitempty"`
}

// SandboxConfig preserves the difference between omitted and empty domain lists.
type SandboxConfig struct {
	SandboxMode     string   `json:"sandbox_mode,omitempty"`
	Network         bool     `json:"network,omitempty"`
	OutboundDomains []string `json:"outbound_domains"`
	DeniedDomains   []string `json:"denied_domains,omitempty"`
	UpstreamProxy   string   `json:"upstream_proxy,omitempty"`
	WritableRoots   []string `json:"writable_roots,omitempty"`
	DenyRead        []string `json:"deny_read,omitempty"`
	AllowRead       []string `json:"allow_read,omitempty"`
	AllowGitConfig  bool     `json:"allow_git_config,omitempty"`
}
