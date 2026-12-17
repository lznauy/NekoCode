package mcp

import (
	"encoding/json"
	"maps"
	"slices"

	"nekocode/protocol"
)

// ServerConfig defines how to launch an MCP server.
type ServerConfig struct {
	launch                 *launchApproval
	URL                    string            `json:"url,omitempty"`
	AllowInsecureHTTP      bool              `json:"allow_insecure_http,omitempty"`
	Headers                map[string]string `json:"headers,omitempty"`
	OAuthClientID          string            `json:"oauth_client_id,omitempty"`
	OAuthClientSecret      string            `json:"oauth_client_secret,omitempty"`
	OAuthClientMetadataURL string            `json:"oauth_client_metadata_url,omitempty"`
	OAuthCallbackPort      int               `json:"oauth_callback_port,omitempty"`
	interactive            bool
	privateCredential      bool
	credentialName         string
	credentialManifest     string
	authorizationScopes    []string
	CWD                    string            `json:"cwd,omitempty"`
	Command                string            `json:"command"`
	Args                   []string          `json:"args,omitempty"`
	Env                    map[string]string `json:"env,omitempty"`
}

// Clone separates launch settings held by the host catalog and by a live
// client from the caller's editable definition.
func (cfg ServerConfig) Clone() ServerConfig {
	cfg.Args = slices.Clone(cfg.Args)
	cfg.Env = maps.Clone(cfg.Env)
	cfg.Headers = maps.Clone(cfg.Headers)
	cfg.authorizationScopes = slices.Clone(cfg.authorizationScopes)
	return cfg
}

// FromSettings snapshots editable settings for a connection in cwd.
// The caller selects enabled services before opening a connection.
func FromSettings(s protocol.MCPServerConfig, cwd string) ServerConfig {
	s = s.Clone()
	return ServerConfig{
		Command: s.Command, Args: s.Args, Env: s.Env, CWD: cwd,
		URL: s.URL, AllowInsecureHTTP: s.AllowInsecureHTTP, Headers: s.Headers,
		OAuthClientID: s.OAuthClientID, OAuthClientSecret: s.OAuthClientSecret,
		OAuthClientMetadataURL: s.OAuthClientMetadataURL, OAuthCallbackPort: s.OAuthCallbackPort,
	}
}

// WithCredentialName makes default and role entry points use the same
// source-qualified identity, independent of their display names.
func (cfg ServerConfig) WithCredentialName(qualifiedName string) ServerConfig {
	cfg.credentialName = qualifiedName
	cfg.credentialManifest = ""
	cfg.privateCredential = false
	return cfg
}

// WithConfiguredCredential also identifies the owning manifest. Projects
// can configure the same process working directory outside their own tree.
func (cfg ServerConfig) WithConfiguredCredential(qualifiedName, manifest string) ServerConfig {
	cfg = cfg.WithCredentialName(qualifiedName)
	cfg.credentialManifest = manifest
	return cfg
}

// WithPrivateCredentialName keeps package tokens separate from all shared
// records, including shared servers with the same literal configuration key.
func (cfg ServerConfig) WithPrivateCredentialName(name string) ServerConfig {
	cfg.credentialName = name
	cfg.credentialManifest = ""
	cfg.privateCredential = true
	return cfg
}

// Registration binds a lifecycle owner ID and user-visible name to one MCP
// server configuration. Replace uses registrations as an atomic set.
type Registration struct {
	ID     string
	Name   string
	Config ServerConfig
	// Methods is required for role connections. Normal transports expose their full inventory.
	Methods []string
}

// toolDef represents a tool discovered from an MCP server.
type toolAnnotations struct {
	ReadOnlyHint bool `json:"readOnlyHint,omitempty"`
}
type toolDef struct {
	Annotations      *toolAnnotations `json:"annotations,omitempty"`
	Name             string           `json:"name"`
	Description      string           `json:"description,omitempty"`
	InputSchema      json.RawMessage  `json:"inputSchema"`
	searchParameters string
}

type jsonrpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type jsonrpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *jsonrpcError   `json:"error,omitempty"`
}

type jsonrpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type jsonrpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}
