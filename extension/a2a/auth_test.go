package a2a

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	wire "github.com/a2aproject/a2a-go/v2/a2a"

	"nekocode/internal/testutil"
)

func TestConfiguredAuthNegotiatesAdvertisedScheme(t *testing.T) {
	const key = "synthetic-a2a-test-credential"
	t.Setenv("TEST_INTEROP_CREDENTIAL", key)
	for _, tc := range []struct {
		name, schemes, requirements, config, wantHeader, want string
	}{
		{"inline bearer", `{"bearer":{"httpAuthSecurityScheme":{"scheme":"Bearer"}}}`, `[{"schemes":{"bearer":{}}}]`, `"bearer_token":"synthetic-inline-bearer"`, "Authorization", "Bearer synthetic-inline-bearer"},
		{"inline key", `{"key":{"apiKeySecurityScheme":{"location":"header","name":"Client-Key"}}}`, `[{"schemes":{"key":{}}}]`, `"api_key":"synthetic-inline-key","api_key_header":"Client-Key"`, "Client-Key", "synthetic-inline-key"},
		{"custom header", `{"key":{"apiKeySecurityScheme":{"location":"header","name":"Client-Secret-Id"}}}`, `[{"schemes":{"key":{"list":[]}}}]`, `"api_key_env":"TEST_INTEROP_CREDENTIAL","api_key_header":"client-secret-id"`, "Client-Secret-Id", key},
		{"common header", `{"key":{"apiKeySecurityScheme":{"location":"header","name":"api-key"}}}`, `[{"schemes":{"key":{"list":[]}}}]`, `"api_key_env":"TEST_INTEROP_CREDENTIAL"`, "Api-Key", key},
		{"preferred standard header", `{"one":{"apiKeySecurityScheme":{"location":"header","name":"Api-Key"}},"two":{"apiKeySecurityScheme":{"location":"header","name":"X-API-Key"}}}`, `[{"schemes":{"one":{}}},{"schemes":{"two":{}}}]`, `"api_key_env":"TEST_INTEROP_CREDENTIAL"`, "X-API-Key", key},
		{"ambiguous alternatives", `{"one":{"apiKeySecurityScheme":{"location":"header","name":"Api-Key"}},"two":{"apiKeySecurityScheme":{"location":"header","name":"X-Goog-Api-Key"}}}`, `[{"schemes":{"one":{}}},{"schemes":{"two":{}}}]`, `"api_key_env":"TEST_INTEROP_CREDENTIAL"`, "", ""},
		{"custom header not advertised", `{"key":{"apiKeySecurityScheme":{"location":"header","name":"X-API-Key"}}}`, `[{"schemes":{"key":{}}}]`, `"api_key_env":"TEST_INTEROP_CREDENTIAL","api_key_header":"Other-Credential"`, "", ""},
		{"card nominates unrelated header", `{"key":{"apiKeySecurityScheme":{"location":"header","name":"X-Request-ID"}}}`, `[{"schemes":{"key":{}}}]`, `"api_key_env":"TEST_INTEROP_CREDENTIAL"`, "", ""},
		{"card nominates cookie auth", `{"key":{"apiKeySecurityScheme":{"location":"cookie","name":"X-API-Key"}}}`, `[{"schemes":{"key":{}}}]`, `"api_key_env":"TEST_INTEROP_CREDENTIAL"`, "", ""},
		{"oauth2 provisioned token", `{"oauth":{"oauth2SecurityScheme":{"flows":{"authorizationCode":{"tokenUrl":"https://issuer.example/token"}}}}}`, `[{"schemes":{"oauth":{"list":["read"]}}}]`, `"bearer_token_env":"TEST_INTEROP_CREDENTIAL"`, "Authorization", "Bearer " + key},
		{"oauth2 provisioned token", `{"oauth":{"oauth2SecurityScheme":{}}}`, `[{"schemes":{"oauth":{}}}]`, `"bearer_token_env":"TEST_INTEROP_CREDENTIAL"`, "Authorization", "Bearer " + key},
		{"oauth2 and key", `{"oauth":{"oauth2SecurityScheme":{}},"key":{"apiKeySecurityScheme":{"location":"header","name":"X-API-Key"}}}`, `[{"schemes":{"oauth":{},"key":{}}}]`, `"bearer_token_env":"TEST_INTEROP_CREDENTIAL"`, "", ""},
		{"configured incompatible bearer", `{"key":{"apiKeySecurityScheme":{"location":"header","name":"X-API-Key"}}}`, `[{},{"schemes":{"key":{}}}]`, `"bearer_token_env":"TEST_INTEROP_CREDENTIAL"`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/card" {
					if tc.wantHeader != "" && r.Header.Get(tc.wantHeader) != "" {
						t.Error("discovery carried credential")
					}
					_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s","protocolBinding":"HTTP+JSON","protocolVersion":"1.0"}],"securitySchemes":%s,"securityRequirements":%s}`, r.Host, tc.schemes, tc.requirements)
					return
				}
				if tc.wantHeader == "" || r.Header.Get(tc.wantHeader) != tc.want {
					t.Errorf("unexpected task credential header")
				}
				_, _ = fmt.Fprint(w, `{"message":{"role":"ROLE_AGENT","messageId":"response","parts":[{"text":"ok"}]}}`)
			}))
			defer s.Close()
			m := New(t.TempDir(), func() string { return "session" }, nil)
			agents, err := parseConfig([]byte(fmt.Sprintf(`{"agents":{"peer":{"card_url":%q,%s}}}`, s.URL+"/card", tc.config)))
			if err != nil {
				t.Fatal(err)
			}
			configure(t, m, agents)
			_, err = m.dispatch(t.Context(), "peer", sendInput{text: "hello"})
			if (err == nil) != (tc.wantHeader != "") {
				t.Fatalf("unexpected send result: %v", err)
			}
		})
	}
}

func TestCustomCredentialHeaderValidation(t *testing.T) {
	for _, header := range []string{"Host", "Connection", "Authorization", "Content-Type", "X-Forwarded-For", "Grpc-Timeout", "TE", "A2A-Version", "Cookie", "Proxy-Authorization", "Bad Header", "X-Key\r\nOther", "Custom-bin"} {
		raw := fmt.Sprintf(`{"agents":{"peer":{"base_url":"https://peer.example","api_key_env":"TEST_API_KEY","api_key_header":%q}}}`, header)
		if _, err := parseConfig([]byte(raw)); err == nil {
			t.Errorf("accepted reserved or malformed header %q", header)
		}
	}
	raw := `{"agents":{"peer":{"base_url":"https://peer.example","api_key_header":"Client-Key"}}}`
	if _, err := parseConfig([]byte(raw)); err == nil {
		t.Error("accepted custom header without api_key_env")
	}
}

func TestConnectionRechecksCredentialBeforeDispatch(t *testing.T) {
	for _, change := range []string{"token", "header", "inline key"} {
		t.Run(change, func(t *testing.T) {
			t.Setenv("TEST_A2A_ROTATING_KEY", "synthetic-key-before-change")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/card" {
					t.Error("sent task with stale credential settings")
					http.NotFound(w, r)
					return
				}
				_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s","protocolVersion":"1.0","protocolBinding":"HTTP+JSON"}],"securitySchemes":{"client":{"apiKeySecurityScheme":{"location":"header","name":"Client-Key"}}},"securityRequirements":[{"schemes":{"client":{}}}]}`, r.Host)
			}))
			defer server.Close()
			m := New(t.TempDir(), func() string { return "session" }, nil)
			cfg := agentConfig{CardURL: server.URL + "/card", APIKeyEnv: "TEST_A2A_ROTATING_KEY", APIKeyHeader: "Client-Key"}
			if change == "inline key" {
				cfg.APIKeyEnv = ""
				cfg.APIKey = "synthetic-inline-original"
			}
			configure(t, m, map[string]agentConfig{"peer": cfg})
			conn, err := m.connect(t.Context(), "peer", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer testutil.Cleanup(t, conn.client.Destroy)
			switch change {
			case "token":
				t.Setenv("TEST_A2A_ROTATING_KEY", "synthetic-replacement-key")
			case "inline key":
				cfg.APIKey = "synthetic-inline-replacement"
				configure(t, m, map[string]agentConfig{"peer": cfg})
			default:
				cfg.APIKeyHeader = "New-Client-Key"
				configure(t, m, map[string]agentConfig{"peer": cfg})
			}
			_, err = conn.send(t.Context(), wire.NewMessage(wire.MessageRoleUser, wire.NewTextPart("hello")))
			if err == nil || !strings.Contains(err.Error(), "connection settings changed") {
				t.Fatalf("expected credential settings change, got %v", err)
			}
		})
	}
}

func TestInlineCredentialValidation(t *testing.T) {
	for _, fields := range []string{
		`"bearer_token":"example-key","bearer_token_env":"KEY"`,
		`"api_key":"example-key","bearer_token":"second-key"`,
		`"card_auth":{"api_key":"example-key","api_key_env":"KEY"}`,
		`"api_key":"example-key\ninvalid"`,
	} {
		raw := fmt.Sprintf(`{"agents":{"peer":{"base_url":"https://peer.example",%s}}}`, fields)
		if _, err := parseConfig([]byte(raw)); err == nil || strings.Contains(err.Error(), "example-key") {
			t.Fatal("expected a validation error without the configured secret")
		}
	}
}

func TestInlineDiscoveryCredential(t *testing.T) {
	const key = "synthetic-private-card-key"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != key || r.Header.Get("Authorization") != "" {
			t.Error("discovery used the wrong credential")
		}
		_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s","protocolVersion":"1.0","protocolBinding":"HTTP+JSON"}]}`, r.Host)
	}))
	defer server.Close()
	m := New(t.TempDir(), nil, nil)
	cfg := agentConfig{CardURL: server.URL, CardAuth: &cardAuth{APIKey: key}, BearerToken: "synthetic-task-token"}
	configure(t, m, map[string]agentConfig{"peer": cfg})
	if _, err := m.discover(t.Context(), "peer", cfg); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{key, cfg.BearerToken} {
		if strings.Contains(displayOutput("error: "+secret), secret) {
			t.Fatal("inline credential visible in output")
		}
	}
}
