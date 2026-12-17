package protocol

import (
	"fmt"
	"maps"
	"runtime"
	"strings"
)

// ValidMCPServerName accepts a complete registration key, including interior
// spaces. Identity must not change between menu lookup and registration.
func ValidMCPServerName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name && !strings.ContainsRune(name, 0)
}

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

// ValidateLaunch checks process arguments and environment without changing
// their spelling. Windows treats environment names as case-insensitive.
func (s *MCPServerConfig) ValidateLaunch() error {
	if strings.ContainsRune(s.Command, '\x00') {
		return fmt.Errorf("NUL in launch parameters")
	}
	for _, arg := range s.Args {
		if strings.ContainsRune(arg, '\x00') {
			return fmt.Errorf("NUL in launch parameters")
		}
	}
	var folded map[string]bool
	if runtime.GOOS == "windows" {
		folded = make(map[string]bool, len(s.Env))
	}
	for key, value := range s.Env {
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, '\x00') {
			return fmt.Errorf("invalid environment entry")
		}
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
			if folded[key] {
				return fmt.Errorf("duplicate environment variable %q", key)
			}
			folded[key] = true
		}
	}
	return nil
}

// Clone returns independent launch arguments, environment and headers.
func (s MCPServerConfig) Clone() MCPServerConfig {
	s.Args = append([]string(nil), s.Args...)
	s.Env = maps.Clone(s.Env)
	s.Headers = maps.Clone(s.Headers)
	return s
}
