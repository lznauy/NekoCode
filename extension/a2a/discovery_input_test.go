package a2a

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPrivateCardAndTaskCredentialsAreIndependent(t *testing.T) {
	for _, tc := range []struct{ name, cardConfig, header, want string }{
		{"bearer", `"bearer_token_env":"CARD_TEST_KEY"`, "Authorization", "Bearer synthetic-card-key"},
		{"api key", `"api_key_env":"CARD_TEST_KEY","api_key_header":"Client-Key"`, "Client-Key", "synthetic-card-key"},
		{"default API header", `"api_key_env":"CARD_TEST_KEY"`, "X-API-Key", "synthetic-card-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CARD_TEST_KEY", "synthetic-card-key")
			t.Setenv("TASK_TEST_KEY", "synthetic-task-key")
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/card" {
					if r.Header.Get(tc.header) != tc.want {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s","protocolVersion":"1.0","protocolBinding":"HTTP+JSON"}]}`, r.Host)
					return
				}
				if r.Header.Get("Authorization") != "Bearer synthetic-task-key" || r.Header.Get("Client-Key") != "" || r.Header.Get("X-API-Key") != "" {
					t.Error("incorrect task credential")
				}
				_, _ = fmt.Fprint(w, `{"message":{"role":"ROLE_AGENT","messageId":"m","parts":[{"text":"ok"}]}}`)
			}))
			defer s.Close()
			agents, err := parseConfig([]byte(fmt.Sprintf(`{"agents":{"p":{"card_url":%q,"bearer_token_env":"TASK_TEST_KEY","card_auth":{%s}}}}`, s.URL+"/card", tc.cardConfig)))
			if err != nil {
				t.Fatal(err)
			}
			m := New(t.TempDir(), func() string { return "s" }, nil)
			configure(t, m, agents)
			if _, err := m.dispatch(t.Context(), "p", sendInput{text: "hi"}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestArbitraryJSONDataOnWire(t *testing.T) {
	const version = "1.0"
	for _, transport := range []string{"JSONRPC", "HTTP+JSON"} {
		t.Run(version+"/"+transport, func(t *testing.T) {
			var posts atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/card" {
					_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s","protocolVersion":%q,"protocolBinding":%q}]}`, r.Host, version, transport)
					return
				}
				posts.Add(1)
				var req struct {
					ID      json.RawMessage
					Message struct{ Parts []map[string]json.RawMessage }
					Params  struct {
						Message struct{ Parts []map[string]json.RawMessage }
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				p := req.Message.Parts
				if transport == "JSONRPC" {
					p = req.Params.Message.Parts
				}
				if len(p) != 1 || p[0]["data"] == nil {
					t.Error("missing data")
					return
				}
				msg := fmt.Sprintf(`{"message":{"role":"ROLE_AGENT","messageId":"m","parts":[{"data":%s}]}}`, p[0]["data"])
				if transport == "JSONRPC" {
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, msg)
				} else {
					_, _ = fmt.Fprint(w, msg)
				}
			}))
			defer s.Close()
			m := New(t.TempDir(), func() string { return "s" }, nil)
			configure(t, m, map[string]agentConfig{"p": {CardURL: s.URL + "/card"}})
			for _, raw := range []string{`[1,"a"]`, `false`, `0`, `""`, `null`} {
				out, err := (&TaskTool{Manager: m}).Execute(t.Context(), map[string]any{"action": "send", "agent": "p", "data_json": raw})
				if err != nil || !strings.Contains(out.Text, `"data":`+raw) {
					t.Errorf("%s: %s %v", raw, out.Text, err)
				}
			}
		})
	}
}

func TestPrivateCardDoesNotForwardDiscoveryCredential(t *testing.T) {
	t.Setenv("PRIVATE_CARD_KEY", "synthetic-discovery-only")
	var calls atomic.Int32
	task := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("discovery credential reached another origin")
		}
		_, _ = fmt.Fprint(w, `{"message":{"role":"ROLE_AGENT","messageId":"m","parts":[{"text":"ok"}]}}`)
	}))
	defer task.Close()
	var redirect atomic.Bool
	card := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-discovery-only" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if redirect.Load() {
			http.Redirect(w, r, task.URL, http.StatusFound)
			return
		}
		_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":%q,"protocolVersion":"1.0","protocolBinding":"HTTP+JSON"}]}`, task.URL)
	}))
	defer card.Close()
	m := New(t.TempDir(), func() string { return "s" }, nil)
	configure(t, m, map[string]agentConfig{"p": {CardURL: card.URL, CardAuth: &cardAuth{TokenEnv: "PRIVATE_CARD_KEY"}}})
	if _, err := m.dispatch(t.Context(), "p", sendInput{text: "hello"}); err != nil || calls.Load() != 1 {
		t.Fatalf("calls=%d err=%v", calls.Load(), err)
	}
	redirect.Store(true)
	if _, err := m.connect(t.Context(), "p", nil); err == nil || calls.Load() != 1 {
		t.Fatalf("followed redirect: calls=%d err=%v", calls.Load(), err)
	}
}

func TestInvalidCardAuthAndEncodedData(t *testing.T) {
	for _, auth := range []string{`{}`, `{"bearer_token_env":"A","api_key_env":"B"}`, `{"api_key_env":"BAD KEY"}`, `{"api_key_env":"A","api_key_header":"Host"}`, `{"bearer_token_env":"A","api_key_header":"X-Key"}`} {
		if _, err := parseConfig([]byte(fmt.Sprintf(`{"agents":{"p":{"base_url":"https://example.org","card_auth":%s}}}`, auth))); err == nil {
			t.Errorf("accepted %s", auth)
		}
	}
	tool := TaskTool{Manager: New(t.TempDir(), func() string { return "s" }, nil)}
	for _, args := range []map[string]any{
		{"action": "send", "data_json": "[1"},
		{"action": "send", "data_json": "false true"},
		{"action": "send", "data_json": strings.Repeat(" ", maxPayloadBytes) + "0"},
		{"action": "send", "data": map[string]any{}, "data_json": "null"},
		{"action": "status", "data_json": "null"},
	} {
		if _, err := tool.Execute(t.Context(), args); err == nil || !strings.Contains(err.Error(), "data_json") {
			t.Errorf("expected data_json validation error: %v", err)
		}
	}
}
