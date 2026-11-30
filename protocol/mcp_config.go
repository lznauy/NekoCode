package protocol

import "maps"

// MCPServerConfig contains the editable settings shared by MCP server declarations and settings views.
type MCPServerConfig struct {
	URL                    string            `json:"url,omitempty"`
	AllowInsecureHTTP      bool              `json:"allow_insecure_http,omitempty"`
	Headers                map[string]string `json:"headers,omitempty"`
	OAuthClientID          string            `json:"oauth_client_id,omitempty"`
	OAuthClientSecret      string            `json:"oauth_client_secret,omitempty"`
	OAuthClientMetadataURL string            `json:"oauth_client_metadata_url,omitempty"`
	OAuthCallbackPort      int               `json:"oauth_callback_port,omitempty"`

	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Enabled bool              `json:"enabled"`
}

// Clone returns independent launch arguments, environment and headers.
func (s MCPServerConfig) Clone() MCPServerConfig {
	s.Args = append([]string(nil), s.Args...)
	s.Env = maps.Clone(s.Env)
	s.Headers = maps.Clone(s.Headers)
	return s
}
