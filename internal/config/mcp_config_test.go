package config

import "testing"

func TestValidateMCPServers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		server MCPServerConfig
		valid  bool
	}{
		{"remote", MCPServerConfig{URL: "https://example.com/mcp", Enabled: true}, true},
		{"loopback", MCPServerConfig{URL: "http://127.0.0.1:1234/mcp", Enabled: true}, true},
		{"plaintext", MCPServerConfig{URL: "http://example.com/mcp", Enabled: true}, false},
		{"internal HTTP enabled", MCPServerConfig{URL: "http://mcp.lan:3000/mcp", AllowInsecureHTTP: true}, true},
		{"public HTTP enabled", MCPServerConfig{URL: "http://example.com/mcp", AllowInsecureHTTP: true}, true},
		{"invalid scheme", MCPServerConfig{URL: "ftp://mcp.lan/mcp", AllowInsecureHTTP: true}, false},
		{"userinfo", MCPServerConfig{URL: "http://user@mcp.lan/mcp", AllowInsecureHTTP: true}, false},
		{"fragment", MCPServerConfig{URL: "http://mcp.lan/mcp#part", AllowInsecureHTTP: true}, false},
		{"insecure OAuth metadata", MCPServerConfig{URL: "http://mcp.lan/mcp", OAuthClientMetadataURL: "http://example.com/client", AllowInsecureHTTP: true}, false},
		{"ambiguous", MCPServerConfig{URL: "https://example.com/mcp", Command: "npx", Enabled: true}, false},
		{"NUL in executable", MCPServerConfig{Command: "service\x00"}, false},
		{"NUL in arguments", MCPServerConfig{Command: "service", Args: []string{"left", "right\x00"}}, false},
		{"invalid environment key", MCPServerConfig{Command: "service", Env: map[string]string{"a=b": "value"}}, false},
		{"invalid environment value", MCPServerConfig{Command: "service", Env: map[string]string{"a": "value\x00"}}, false},
		{"bad callback", MCPServerConfig{URL: "https://example.com/mcp", OAuthCallbackPort: -1, Enabled: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{Active: "openai/main", Providers: []ProviderConfig{{Name: "openai", Models: []ModelDefinition{{Name: "main", Model: "gpt-4o"}}}}, MCPServers: map[string]MCPServerConfig{"docs": tc.server}}
			if err := Validate(cfg); (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}
		})
	}
}
