// Package mcpconfig reads the shared document format of MCP configuration files.
package mcpconfig

import (
	"encoding/json"
	"fmt"
	"strings"

	utilhttp "nekocode/internal/httpx"
	"nekocode/internal/jsonutil"
	"nekocode/protocol"
)

// Entries checks the field names before Go's case-insensitive struct decoder runs.
func Entries(data []byte) (map[string]json.RawMessage, error) {
	var doc map[string]map[string]json.RawMessage
	if err := jsonutil.Decode(data, &doc, nil); err != nil {
		return nil, err
	}
	servers := doc["mcpServers"]
	if len(doc) != 1 || servers == nil {
		return nil, fmt.Errorf("expected an mcpServers object")
	}
	for name, raw := range servers {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, fmt.Errorf("mcp server %q: %w", name, err)
		}
		if fields == nil {
			return nil, fmt.Errorf("mcp server %q must be an object", name)
		}
		for field := range fields {
			if field != strings.ToLower(field) {
				return nil, fmt.Errorf("mcp server %q: unexpected field %q", name, field)
			}
		}
	}
	return servers, nil
}

// NormalizeServer applies the shared transport rules. The owning source
// decides whether a disabled entry may omit both endpoints, and how to
// resolve its executable and working directory.
func NormalizeServer(s *protocol.MCPServerConfig) error {
	var err error
	s.Command = strings.TrimSpace(s.Command)
	s.URL, err = utilhttp.NormalizeServiceURL(s.URL, s.AllowInsecureHTTP)
	if err != nil {
		return fmt.Errorf("URL: %w", err)
	}
	if s.Command != "" && s.URL != "" {
		return fmt.Errorf("must specify command or URL, not both")
	}
	s.OAuthClientID = strings.TrimSpace(s.OAuthClientID)
	s.OAuthClientSecret = strings.TrimSpace(s.OAuthClientSecret)
	s.OAuthClientMetadataURL, err = utilhttp.NormalizeSecureURL(s.OAuthClientMetadataURL)
	if err != nil {
		return fmt.Errorf("OAuth metadata URL: %w", err)
	}
	if s.OAuthCallbackPort < 0 || s.OAuthCallbackPort > 65535 {
		return fmt.Errorf("invalid OAuth callback port")
	}
	if err := s.ValidateLaunch(); err != nil {
		return err
	}
	s.Headers, err = utilhttp.NormalizeHeaders(s.Headers)
	return err
}
