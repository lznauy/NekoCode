package a2a

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	wire "github.com/a2aproject/a2a-go/v2/a2a"
)

func TestAgentCardSecurityRequirements(t *testing.T) {
	const prefix = `{"supportedInterfaces":[{"url":"https://peer.example/rpc","protocolBinding":"JSONRPC","protocolVersion":"1.0"}],"securitySchemes":{"bearer":{"httpAuthSecurityScheme":{"scheme":"bearer"}}}`
	for _, tc := range []struct {
		fields         string
		allowAnonymous bool
		badCard        bool
	}{
		{`"securityRequirements":[{},{"schemes":{"bearer":{}}}]`, true, false},
		{`"securityRequirements":[{"schemes":{"bearer":[]}}]`, false, true},
		{`"security":[{},{"bearer":[]}]`, false, true},
		{`"security":[{"bearer":[]}]`, false, true},
		{`"security":[{}],"securityRequirements":[{"schemes":{"bearer":{}}}]`, false, true},
		{`"securityRequirements":[{"schemes":{"bearer":{"list":[]}}},{"schemes":{"oauth":{"list":["read"]}}}]`, false, false},
		{`"securityRequirements":[{"schemes":{"bearer":{}}}]`, false, false},
		{`"securityRequirements":[{"schemes":{"bearer":{"unexpected":[]}}}]`, false, true},
		{`"securityRequirements":[{"schemes":{"bearer":{"list":null}}}]`, false, true},
		{`"securityRequirements":[{"bearer":[]}]`, false, true},
		{`"security":[null]`, false, true},
	} {
		card, err := readAgentCard(strings.NewReader(prefix + "," + tc.fields + "}"))
		if tc.badCard {
			if err == nil {
				t.Errorf("accepted malformed requirement %s", tc.fields)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(card.SupportedInterfaces) != 1 || card.SupportedInterfaces[0].ProtocolVersion != "1.0" {
			t.Fatal("lost modern interface")
		}
		_, _, err = credential(card, agentConfig{})
		if (err == nil) != tc.allowAnonymous {
			t.Errorf("%s: anonymous=%t, err=%v", tc.fields, tc.allowAnonymous, err)
		}
		t.Setenv("NEKO_COMPAT_TOKEN", "test-token")
		if got, _, err := credential(card, agentConfig{TokenEnv: "NEKO_COMPAT_TOKEN"}); err != nil || got != "test-token" {
			t.Fatal(got, err)
		}
	}
}

func TestRejectsCardsWithoutSupportedInterfaces(t *testing.T) {
	for _, version := range []string{"", "0.3", "0.3.0", "1.0"} {
		raw := fmt.Sprintf(`{"url":"https://peer.example/a2a","preferredTransport":"JSONRPC","protocolVersion":%q}`, version)
		if _, err := readAgentCard(strings.NewReader(raw)); err == nil {
			t.Errorf("accepted legacy card with protocolVersion %q", version)
		}
	}
}

func TestTerminalResultAfterRestartWithoutGetTask(t *testing.T) {
	const secret = "synthetic-A2A-restored-credential"
	t.Setenv("NEKO_SNAPSHOT_TOKEN", secret)
	var lookups atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/card":
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}]}`, r.Host)
		case "/message:send":
			_, _ = fmt.Fprintf(w, `{"task":{"id":"task","contextId":"ctx","history":[{"messageId":"prev","role":"ROLE_USER","parts":[{"text":"excluded history"}]}],"status":{"state":"TASK_STATE_COMPLETED","message":{"messageId":"answer","role":"ROLE_AGENT","parts":[{"text":%q}]}},"artifacts":[{"artifactId":"a","parts":[{"data":{"rides":4}}]}]}}`, secret)
		default:
			lookups.Add(1)
			http.Error(w, "Method not found. Use message/send.", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	session := func() string { return "session" }
	home := t.TempDir()
	m := New(home, session, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card", TokenEnv: "NEKO_SNAPSHOT_TOKEN"}})
	out, err := m.dispatch(t.Context(), "peer", sendInput{text: "list rides"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(home, "sessions", "session", "a2a", out.Ref+".result"))
	if err != nil || strings.Contains(string(raw), secret) || strings.Contains(string(raw), "excluded history") {
		t.Fatal("snapshot did not protect result data", err)
	}
	m = New(home, session, nil)
	status := m.Command(t.Context(), []string{"status", out.Ref})
	if !strings.Contains(status, `"rides":4`) || !strings.Contains(status, "本地") || lookups.Load() != 0 {
		t.Fatalf("status=%q lookups=%d", status, lookups.Load())
	}
	if err := m.setEnabled(t.Context(), "peer", false, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = m.task(t.Context(), "status", out.Ref); err == nil {
		t.Fatal("disabled agent exposed result")
	}
}

func TestXAPIKeySentOnlyToConfiguredTaskOrigin(t *testing.T) {
	const key = "synthetic-interop-key"
	t.Setenv("NEKO_INTEROP_KEY", key)
	var other atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/card":
			if r.Header.Get("X-API-Key") != "" || r.Header.Get("Authorization") != "" {
				t.Error("credential sent to Card")
			}
			host := r.Host
			if other.Load() {
				host = "other.example"
			}
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}],"securityRequirements":[{"schemes":{"key":{}}}],"securitySchemes":{"key":{"apiKeySecurityScheme":{"location":"header","name":"x-api-key"}}}}`, host)
		case "/message:send":
			if r.Header.Get("X-API-Key") != key || r.Header.Get("Authorization") != "" {
				t.Error("wrong credentials")
			}
			_, _ = fmt.Fprint(w, `{"message":{"messageId":"a","role":"ROLE_AGENT","parts":[{"text":"ok"}]}}`)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	m := New(t.TempDir(), func() string { return "session" }, nil)
	raw := fmt.Sprintf(`{"agents":{"peer":{"card_url":"%s/card","allow_insecure_http":true,"api_key_env":"NEKO_INTEROP_KEY"}}}`, server.URL)
	if err := os.WriteFile(m.path(), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.dispatch(t.Context(), "peer", sendInput{text: "hello"}); err != nil {
		t.Fatal(err)
	}
	other.Store(true)
	if _, err := m.dispatch(t.Context(), "peer", sendInput{text: "hello"}); err == nil || !strings.Contains(err.Error(), "origin") {
		t.Fatalf("cross-origin: %v", err)
	}
}

func TestUnreadableFinalSnapshotFallsBackToLiveAndRepairs(t *testing.T) {
	var gets atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const task = `{"id":"task","contextId":"ctx","status":{"state":"TASK_STATE_COMPLETED"}}`
		switch r.URL.Path {
		case "/card":
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}]}`, r.Host)
		case "/message:send":
			_, _ = fmt.Fprint(w, `{"task":{"id":"task","contextId":"ctx","status":{"state":"TASK_STATE_WORKING"}}}`)
		case "/tasks/task":
			gets.Add(1)
			_, _ = fmt.Fprint(w, task)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	}))
	defer server.Close()
	home := t.TempDir()
	m := New(home, func() string { return "session" }, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
	out, err := m.dispatch(t.Context(), "peer", sendInput{text: "work"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "sessions", "session", "a2a", out.Ref+".result")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("nonterminal result persisted: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"id":"bad","contextId":"ctx","status":{"state":"TASK_STATE_COMPLETED"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, wantSaved := range []bool{false, true} {
		got, err := m.task(t.Context(), "status", out.Ref)
		if err != nil || got.Task.ID != "task" || got.Saved != wantSaved || gets.Load() != 1 {
			t.Fatalf("got=%+v gets=%d err=%v", got, gets.Load(), err)
		}
	}
}

func TestPeerWireOptionsAtDispatchAndRecovery(t *testing.T) {

	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s/service","protocolBinding":"JSONRPC","protocolVersion":"1.0"}]}`, r.Host)
			return
		}
		var rpc struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Message       struct{ Role string }
				Configuration struct{ Blocking, ReturnImmediately bool }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
			t.Error(err)
			return
		}
		var reply string
		switch rpc.Method {
		case "SendMessage":
			sends.Add(1)
			if rpc.Params.Message.Role != "ROLE_USER" || rpc.Params.Configuration.ReturnImmediately {
				t.Errorf("unexpected modern send: %+v", rpc.Params)
			}
			reply = `{"task":{"id":"job","contextId":"ctx","status":{"state":"TASK_STATE_COMPLETED"},"artifacts":[{"artifactId":"a","parts":[{"text":"answer"}]}]}}`
		default:
			t.Errorf("unexpected method %s", rpc.Method)
			return
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, rpc.ID, reply)
	}))
	defer server.Close()
	home := t.TempDir()
	session := func() string { return "session" }
	m := New(home, session, nil)
	cfg := fmt.Sprintf(`{"agents":{"peer":{"card_url":"%s/card","wait_for_completion":true}}}`, server.URL)
	if err := os.WriteFile(m.path(), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := m.dispatch(t.Context(), "peer", sendInput{text: "lookup"})
	if err != nil {
		t.Fatal(err)
	}
	got, err = New(home, session, nil).task(t.Context(), "status", got.Ref)
	if err != nil || got.Task.Status.State != wire.TaskStateCompleted || !got.Saved || sends.Load() != 1 {
		t.Fatalf("out=%+v err=%v sends=%d", got, err, sends.Load())
	}
}

func TestMissingRemoteTaskPreservesRefWithoutResending(t *testing.T) {
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s","protocolBinding":"JSONRPC","protocolVersion":"1.0"}]}`, r.Host)
			return
		}
		var req struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Configuration struct{ ReturnImmediately bool }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		switch req.Method {
		case "SendMessage":
			sends.Add(1)
			if !req.Params.Configuration.ReturnImmediately {
				t.Error("default dispatch should return immediately")
			}
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"task":{"id":"lost","contextId":"ctx","status":{"state":"TASK_STATE_SUBMITTED"}}}}`, req.ID)
		case "GetTask":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32001,"message":"Task not found"}}`, req.ID)
		default:
			t.Errorf("unexpected method %s", req.Method)
		}
	}))
	defer server.Close()
	m := New(t.TempDir(), func() string { return "session" }, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
	sent, err := m.dispatch(t.Context(), "peer", sendInput{text: "lookup"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.task(t.Context(), "status", sent.Ref)
	if !errors.Is(err, wire.ErrTaskNotFound) || !strings.Contains(err.Error(), "outcome unknown") || sends.Load() != 1 {
		t.Fatalf("err=%v sends=%d", err, sends.Load())
	}
	if !strings.Contains(m.Command(t.Context(), []string{"tasks"}), sent.Ref) {
		t.Fatal("lost local reference")
	}
}
