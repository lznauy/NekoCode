package a2a

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	wire "github.com/a2aproject/a2a-go/v2/a2a"
)

func TestSavedReferencesCheckConfiguredCredentialsOffline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}]}`, r.Host)
			return
		}
		var req wire.SendMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		switch req.Message.Parts[0].Text() {
		case "completed":
			fmt.Fprint(w, `{"task":{"id":"done","contextId":"chat","status":{"state":"TASK_STATE_COMPLETED"}}}`)
		case "running":
			fmt.Fprint(w, `{"task":{"id":"active","contextId":"chat","status":{"state":"TASK_STATE_WORKING"}}}`)
		case "conversation":
			fmt.Fprint(w, `{"message":{"role":"ROLE_AGENT","messageId":"answer","contextId":"chat","parts":[{"text":"hello"}]}}`)
		default:
			t.Error("unexpected request")
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("A2A_BINDING_TEAM", "local-test-token")
	t.Setenv("A2A_BINDING_RENAMED", "local-test-token")
	m := New(t.TempDir(), func() string { return "session" }, nil)
	const cardQuery = "temporary-card-signature"
	cfg := agentConfig{CardURL: srv.URL + "/card?signature=" + cardQuery, TokenEnv: "A2A_BINDING_TEAM"}
	configure(t, m, map[string]agentConfig{"peer": cfg})
	send := func(text string) result {
		out, err := m.run(t.Context(), "send", "peer", "", text, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	done, running, direct := send("completed"), send("running"), send("conversation")
	for _, name := range []string{done.Ref + ".json", running.Ref + ".json", direct.ContextRef + ".context"} {
		data, err := os.ReadFile(filepath.Join(m.home, "sessions", "session", "a2a", name))
		if err != nil || strings.Contains(string(data), cardQuery) {
			t.Fatal("saved session reference contains the discovery signature or cannot be read", err)
		}
	}
	srv.Close()
	if _, err := m.connect(t.Context(), "peer", nil); err == nil || strings.Contains(err.Error(), cardQuery) {
		t.Fatal("failed discovery included its signed URL in a user-visible diagnostic")
	}
	m = New(m.home, m.session, nil)
	cfg.Description, cfg.WaitForCompletion = "renamed for display", true
	t.Setenv("A2A_BINDING_TEAM", "rotated-local-test-token")
	configure(t, m, map[string]agentConfig{"peer": cfg})
	if out, err := m.run(t.Context(), "status", "", done.Ref, "", nil); err != nil || !out.Saved {
		t.Fatalf("same credential configuration lost offline result: %+v, %v", out, err)
	}
	originalCard := cfg.CardURL
	cfg.CardURL = srv.URL + "/card?signature=changed"
	configure(t, m, map[string]agentConfig{"peer": cfg})
	if _, err := m.run(t.Context(), "status", "", done.Ref, "", nil); err == nil || !strings.Contains(err.Error(), "Agent Card changed") {
		t.Fatalf("accepted a different signed discovery URL, error: %v", err)
	}
	cfg.CardURL = originalCard
	cfg.TokenEnv = "A2A_BINDING_RENAMED"
	configure(t, m, map[string]agentConfig{"peer": cfg})
	for _, ref := range []string{done.Ref, running.Ref} {
		for _, action := range []string{"status", "cancel", "reply"} {
			if _, err := m.run(t.Context(), action, "", ref, "", nil); err == nil || !strings.Contains(err.Error(), "credential settings changed") {
				t.Errorf("%s did not reject changed credentials locally: %v", action, err)
			}
		}
	}
	for _, ref := range []string{running.Ref, direct.ContextRef} {
		if _, err := m.run(t.Context(), "send", "peer", "", "follow up", &sendInput{contextRef: ref}); err == nil || !strings.Contains(err.Error(), "credential settings changed") {
			t.Errorf("continuation did not reject changed credentials locally: %v", err)
		}
	}
	cfg.TokenEnv = "A2A_BINDING_TEAM"
	configure(t, m, map[string]agentConfig{"peer": cfg})
	if out, err := m.run(t.Context(), "status", "", done.Ref, "", nil); err != nil || !out.Saved {
		t.Fatalf("restored credential configuration lost offline result: %+v, %v", out, err)
	}
}

func TestCatalogRevalidatesAgentAfterDiscovery(t *testing.T) {
	for _, edit := range []string{"disable", "replace", "description"} {
		t.Run(edit, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				<-release
				fmt.Fprintf(w, `{"name":"old-catalog","supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}]}`, r.Host)
			}))
			t.Cleanup(srv.Close)
			t.Cleanup(unblock)
			m := New(t.TempDir(), nil, nil)
			cfg := agentConfig{CardURL: srv.URL + "/card"}
			configure(t, m, map[string]agentConfig{"peer": cfg})
			done := make(chan error, 1)
			go func() {
				out, err := (&CatalogTool{Manager: m}).Execute(t.Context(), map[string]any{"agent": "peer"})
				if err == nil && !strings.Contains(out.Text, "old-catalog") {
					err = fmt.Errorf("missing catalog: %s", out.Text)
				}
				done <- err
			}()
			<-started
			switch edit {
			case "disable":
				cfg.Enabled = new(bool)
			case "replace":
				cfg.CardURL = srv.URL + "/other-card"
			case "description":
				cfg.Description = "new label"
			}
			configure(t, m, map[string]agentConfig{"peer": cfg})
			unblock()
			if err := <-done; (err == nil) != (edit == "description") {
				t.Errorf("catalog after %s: %v", edit, err)
			}
		})
	}
}

func TestCredentialBindingUsesConfiguredCredentialSources(t *testing.T) {
	task := agentConfig{APIKeyEnv: "TASK_KEY", APIKeyHeader: "X-Task-Key", TLS: &tlsFiles{CertFile: "./cert", KeyFile: "key"}}
	task.CardAuth = &cardAuth{APIKeyEnv: "CARD_KEY"}
	original := binding{CardURL: task.CardURL, CredentialBinding: task.credentialBinding()}
	equivalent := task
	equivalent.APIKeyHeader = "x-task-key"
	equivalent.TLS = &tlsFiles{CertFile: "cert", KeyFile: "key"}
	equivalent.CardAuth = &cardAuth{APIKeyEnv: "CARD_KEY", APIKeyHeader: "x-api-key"}
	if err := original.checkConfig(equivalent); err != nil {
		t.Fatalf("equivalent certificate path or header was rejected: %v", err)
	}
	for _, edit := range []func(*agentConfig){
		func(c *agentConfig) { c.APIKeyHeader = "Other-Key" },
		func(c *agentConfig) { c.TLS = &tlsFiles{CertFile: "other", KeyFile: "key"} },
		func(c *agentConfig) { c.TLS = &tlsFiles{CertFile: "cert", KeyFile: "key", CAFile: "different-ca"} },
		func(c *agentConfig) { c.CardAuth = &cardAuth{TokenEnv: "CARD_KEY"} },
		func(c *agentConfig) { c.CardAuth = &cardAuth{APIKeyEnv: "OTHER_CARD_KEY"} },
	} {
		changed := task
		edit(&changed)
		if err := original.checkConfig(changed); err == nil {
			t.Fatalf("accepted a different credential source: %+v", changed)
		}
	}
}
