package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/a2aproject/a2a-go/v2/a2a"

	"nekocode/internal/testutil"
	"nekocode/protocol"
)

func configure(t *testing.T, m *Manager, agents map[string]agentConfig) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"agents": agents})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(m.path(), b, 0600); err != nil {
		t.Fatal(err)
	}
	if err = m.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// Serve independent wire JSON; do not use the same SDK to construct both ends.
func TestRESTLifecycle(t *testing.T) {
	owner := "one"
	var asks int
	m := New(t.TempDir(), func() string { return owner }, func(q protocol.QuestionRequest) protocol.QuestionReply {
		asks++
		if len(q.Questions) != 1 || !strings.Contains(q.Questions[0].Question, "Which branch?") {
			t.Fatalf("wrong remote question: %+v", q)
		}
		return protocol.QuestionReply{Answers: [][]string{{"main"}}}
	})
	var messages atomic.Int32
	var replyID string
	const task = `{"id":"same-id","contextId":"context","status":{"state":"TASK_STATE_INPUT_REQUIRED","message":{"messageId":"q","role":"ROLE_AGENT","parts":[{"text":"Which branch?"}]}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/card" {
			if r.Header.Get("Authorization") != "" {
				t.Error("token sent to public Card")
			}
			_, _ = fmt.Fprintf(w, `{"name":"Reviewer","supportedInterfaces":[{"protocolVersion":"1.0","protocolBinding":"HTTP+JSON","url":"http://%s/service"}]}`, r.Host)
			return
		}
		if r.Header.Get("A2A-Version") != "1.0" || r.Header.Get("Authorization") != "Bearer token1234" {
			t.Errorf("incorrect headers at %s", r.URL.Path)
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /service/message:send":
			var req wire.SendMessageRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			if req.Config == nil || !req.Config.ReturnImmediately || req.Message.ID == "" {
				t.Error("invalid dispatch")
			}
			messages.Add(1)
			switch req.Message.Parts[0].Text() {
			case "delegate":
				replyID = req.Message.ID
				_, _ = fmt.Fprint(w, `{"task":`+task+"}")
			case "main":
				if req.Message.ContextID != "context" || req.Message.TaskID != "same-id" || req.Message.ID == replyID || req.Message.Metadata["interactionId"] != nil {
					t.Error("invalid generic reply")
				}
				fallthrough
			case "direct":
				_, _ = fmt.Fprint(w, `{"message":{"messageId":"answer","role":"ROLE_AGENT","parts":[{"text":"result"}]}}`)
			default:
				t.Errorf("unexpected message: %+v", req)
			}
		case "GET /service/tasks/same-id":
			_, _ = fmt.Fprint(w, task)
		case "POST /service/tasks/same-id:cancel":
			_, _ = fmt.Fprint(w, `{"id":"same-id","contextId":"context","status":{"state":"TASK_STATE_CANCELED"}}`)
		default:
			t.Errorf("unexpected operation: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("TEST_A2A_TOKEN", "token1234")
	agents := map[string]agentConfig{"review": {CardURL: srv.URL + "/card", TokenEnv: "TEST_A2A_TOKEN"}}
	configure(t, m, agents)
	if got := m.Command(t.Context(), []string{"check", "review"}); !strings.Contains(got, "Reviewer") || messages.Load() != 0 {
		t.Fatal(got)
	}
	direct, err := m.dispatch(t.Context(), "review", sendInput{text: "direct"})
	if err != nil || direct.Ref != "" || direct.Message.Parts[0].Text() != "result" {
		t.Fatalf("direct: %+v %v", direct, err)
	}
	sent, err := m.dispatch(t.Context(), "review", sendInput{text: "delegate"})
	if err != nil || sent.Ref == "" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	ref := sent.Ref
	m = New(m.home, m.session, m.ask)
	if _, err = m.task(t.Context(), "status", ref); err != nil {
		t.Fatal(err)
	}
	owner = "two"
	if _, err = m.task(t.Context(), "status", ref); err == nil {
		t.Fatal("cross-session access")
	}
	owner = "one"
	if _, err = (&TaskTool{Manager: m}).Execute(t.Context(), map[string]any{"action": "reply", "ref": ref, "text": "invented"}); err == nil {
		t.Fatal("accepted model-supplied decision")
	}
	reply, err := m.task(t.Context(), "reply", ref)
	if err != nil || asks != 1 || reply.Message.Parts[0].Text() != "result" {
		t.Fatalf("reply: %+v %v", reply, err)
	}
	cancel, err := m.task(t.Context(), "cancel", ref)
	if err != nil || cancel.Task.Status.State != wire.TaskStateCanceled {
		t.Fatalf("cancel: %+v %v", cancel, err)
	}
	changed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/card" {
			t.Error("task sent to replacement service")
		}
		_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolVersion":"1.0","protocolBinding":"HTTP+JSON","url":"http://%s/service"}]}`, r.Host)
	}))
	defer changed.Close()
	agents["review"] = agentConfig{CardURL: changed.URL + "/card"}
	configure(t, m, agents)
	if _, err = m.task(t.Context(), "cancel", ref); err == nil {
		t.Fatal("old reference rebound to changed endpoint")
	}
	if messages.Load() != 3 {
		t.Fatalf("unexpected sends: %d", messages.Load())
	}
}

func TestReloadAndEndpointPolicy(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	if m.loadErr != nil {
		t.Fatal(m.loadErr)
	}
	cfg := agentConfig{CardURL: "http://review.intra/card", AllowHTTP: true}
	configure(t, m, map[string]agentConfig{"review": cfg})
	for _, bad := range []string{`{"agents":{"review":{"card_url":"http://review.intra/card"}}}`, `{"agents":{}}{}`, `{"agents":{"review":{"typo":1}}}`, `{"agents":{"review":{"legacy_jsonrpc":false}}}`} {
		if err := os.WriteFile(m.path(), []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if err := m.Reload(t.Context()); err == nil || m.agents["review"] != cfg {
			t.Fatal("invalid reload replaced configuration")
		}
		if _, err := m.enabledAgent("review"); err == nil {
			t.Fatal("enabled invalid configuration")
		}
	}
	if err := os.Remove(m.path()); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(t.Context()); err != nil || len(m.agents) != 0 {
		t.Fatal("removal did not clear agents")
	}
	cardURL, _ := url.Parse("https://known.example/card")
	card := wire.AgentCard{SupportedInterfaces: []*wire.AgentInterface{wire.NewAgentInterface("https://other.example/service", wire.TransportProtocolHTTPJSON)}}
	for _, cfg := range []agentConfig{{TokenEnv: "TOKEN"}, {BearerToken: "inline-token"}, {APIKey: "inline-key"}} {
		if _, err := selectEndpoint(&card, cardURL, cfg); err == nil {
			t.Fatal("cross-origin credential accepted")
		}
	}
	card.SupportedInterfaces = append(card.SupportedInterfaces, wire.NewAgentInterface("https://known.example:443/service", wire.TransportProtocolHTTPJSON))
	if _, err := selectEndpoint(&card, cardURL, agentConfig{TokenEnv: "TOKEN"}); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchDisconnectIsNotRetried(t *testing.T) {
	var sends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolVersion":"1.0","protocolBinding":"HTTP+JSON","url":"http://%s/service"}]}`, r.Host)
			return
		}
		sends.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		testutil.Cleanup(t, conn.Close)
	}))
	defer srv.Close()
	m := New(t.TempDir(), func() string { return "one" }, nil)
	configure(t, m, map[string]agentConfig{"review": {CardURL: srv.URL + "/card"}})
	turn := WithSendScope(t.Context())
	_, err := m.dispatch(turn, "review", sendInput{text: "work"})
	if err == nil || !strings.Contains(err.Error(), "do not automatically resend") || sends.Load() != 1 {
		t.Fatalf("sends=%d: %v", sends.Load(), err)
	}
	if _, err := m.dispatch(turn, "review", sendInput{text: "work"}); err == nil || sends.Load() != 1 || !strings.Contains(err.Error(), "no new message was sent") {
		t.Fatalf("same-turn retry after lost receipt: sends=%d: %v", sends.Load(), err)
	}
	if _, err := m.dispatch(WithSendScope(t.Context()), "review", sendInput{text: "work"}); err == nil || sends.Load() != 2 {
		t.Fatalf("new turn did not reach peer: sends=%d: %v", sends.Load(), err)
	}
	files, _ := filepath.Glob(filepath.Join(m.home, "sessions", "one", "a2a", "*.json"))
	if len(files) != 0 {
		t.Fatal("fabricated a task reference")
	}
}

func TestRejectedDispatchCanBeCorrectedInSameTurn(t *testing.T) {
	var sends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolVersion":"1.0","protocolBinding":"JSONRPC","url":"http://%s/rpc"}]}`, r.Host)
			return
		}
		var req struct{ ID json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if sends.Add(1) == 1 {
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"invalid params"}}`, req.ID)
			return
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"message":{"messageId":"answer","role":"ROLE_AGENT","parts":[{"text":"done"}]}}}`, req.ID)
	}))
	defer srv.Close()
	m := New(t.TempDir(), func() string { return "one" }, nil)
	configure(t, m, map[string]agentConfig{"review": {CardURL: srv.URL + "/card"}})
	turn := WithSendScope(t.Context())
	if _, err := m.dispatch(turn, "review", sendInput{text: "original"}); !errors.Is(err, wire.ErrInvalidParams) {
		t.Fatalf("expected remote validation error: %v", err)
	}
	if out, err := m.dispatch(turn, "review", sendInput{text: "corrected"}); err != nil || out.Message == nil || sends.Load() != 2 {
		t.Fatalf("corrected send: %+v %v", out, err)
	}
}

func TestSameRemoteIDOnTwoAgents(t *testing.T) {
	m := New(t.TempDir(), func() string { return "session" }, nil)
	agents := map[string]agentConfig{}
	for _, name := range []string{"alpha", "beta"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/card" {
				_, _ = fmt.Fprintf(w, `{"name":%q,"supportedInterfaces":[{"protocolVersion":"1.0","protocolBinding":"HTTP+JSON","url":"http://%s/tasks-api"}]}`, name, r.Host)
				return
			}
			task := fmt.Sprintf(`{"id":"shared","contextId":"shared-context","status":{"state":"TASK_STATE_COMPLETED"},"artifacts":[{"artifactId":"result","parts":[{"text":%q}]}]}`, name)
			switch r.URL.Path {
			case "/tasks-api/message:send":
				_, _ = fmt.Fprint(w, `{"task":`+task+`}`)
			case "/tasks-api/tasks/shared":
				_, _ = fmt.Fprint(w, task)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		agents[name] = agentConfig{CardURL: srv.URL + "/card"}
	}
	configure(t, m, agents)
	refs := map[string]string{}
	for _, name := range []string{"alpha", "beta"} {
		out, err := m.dispatch(t.Context(), name, sendInput{text: "work"})
		if err != nil {
			t.Fatal(err)
		}
		refs[name] = out.Ref
	}
	if refs["alpha"] == refs["beta"] {
		t.Fatal("remote task ID reused as local ref")
	}
	for name, ref := range refs {
		out, err := m.task(t.Context(), "status", ref)
		if err != nil || out.Task.Artifacts[0].Parts[0].Text() != name {
			t.Fatalf("%s: %+v %v", name, out, err)
		}
	}
}

func TestRemoteApprovalRequiresActualUserDecision(t *testing.T) {
	task := &wire.Task{ID: "remote", ContextID: "ctx", Status: wire.TaskStatus{State: wire.TaskStateInputRequired, Message: wire.NewMessage(wire.MessageRoleAgent, wire.NewTextPart("Allow tool?"), wire.NewDataPart(map[string]any{"type": "approval", "interactionId": "pending", "toolName": "update", "args": map[string]any{"file": "target"}}))}}
	var answer protocol.QuestionReply
	m := New(t.TempDir(), nil, func(q protocol.QuestionRequest) protocol.QuestionReply {
		if len(q.Questions) != 1 || !strings.Contains(q.Questions[0].Question, "target") || q.Questions[0].Header != "A2A · peer" {
			t.Fatal("approval details or source missing")
		}
		return answer
	})
	answer.Rejected = true
	if _, err := m.answer(t.Context(), "peer", task); err == nil {
		t.Fatal("dismissed prompt produced an approval")
	}
	answer = protocol.QuestionReply{Answers: [][]string{{"deny"}}}
	msg, err := m.answer(t.Context(), "peer", task)
	if err != nil || msg.Parts[0].Text() != "deny" || msg.Meta()["interactionId"] != "pending" || msg.TaskID != "remote" || msg.ContextID != "ctx" {
		t.Fatalf("reply: %+v %v", msg, err)
	}
}

func TestJSONRPCTaskKeepsBindingAfterRestart(t *testing.T) {
	var restFirst atomic.Bool
	const remoteID = "jobs/example"
	const task = `{"id":"jobs/example","contextId":"context","status":{"state":"TASK_STATE_WORKING"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/card":
			if r.Header.Get("Authorization") != "" {
				t.Error("credential sent during discovery")
			}
			rpc := fmt.Sprintf(`{"protocolVersion":"1.0","protocolBinding":"JSONRPC","url":"http://%s/rpc","tenant":"team/alpha"}`, r.Host)
			rest := fmt.Sprintf(`{"protocolVersion":"1.0","protocolBinding":"HTTP+JSON","url":"http://%s/rest"}`, r.Host)
			interfaces := []string{rpc, rest}
			if restFirst.Load() {
				interfaces = []string{rest, rpc}
			}
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[%s]}`, strings.Join(interfaces, ","))
		case "/rpc":
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("A2A-Version") != "1.0" || r.Header.Get("Authorization") != "Bearer test-rpc-token" {
				t.Error("unexpected JSON-RPC request headers or method")
			}
			var req struct {
				JSONRPC string
				Method  string
				ID      json.RawMessage
				Params  struct {
					ID      string
					Tenant  string
					Message *wire.Message
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			if req.JSONRPC != "2.0" || req.Params.Tenant != "team/alpha" || len(req.ID) == 0 {
				t.Errorf("unexpected JSON-RPC envelope: %+v", req)
			}
			result := task
			switch req.Method {
			case "SendMessage":
				if req.Params.Message == nil || req.Params.Message.Parts[0].Text() != "hello" {
					t.Error("missing message")
				}
				result = `{"task":` + task + `}`
			case "GetTask", "CancelTask":
				if req.Params.ID != remoteID {
					t.Errorf("task ID changed: %q", req.Params.ID)
				}
				if req.Method == "CancelTask" {
					result = strings.Replace(task, "WORKING", "CANCELED", 1)
				}
			default:
				t.Errorf("unexpected RPC method %q", req.Method)
			}
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
		default:
			t.Errorf("task routed to wrong binding: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	home := t.TempDir()
	session := func() string { return "caller" }
	m := New(home, session, nil)
	t.Setenv("TEST_JSONRPC_TOKEN", "test-rpc-token")
	configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card", TokenEnv: "TEST_JSONRPC_TOKEN"}})
	if check := m.Command(t.Context(), []string{"check", "peer"}); !strings.Contains(check, "1.0 JSONRPC") {
		t.Fatal(check)
	}
	sent, err := m.dispatch(t.Context(), "peer", sendInput{text: "hello"})
	if err != nil || sent.Ref == "" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	restFirst.Store(true)
	m = New(home, session, nil)
	if check := m.Command(t.Context(), []string{"check", "peer"}); !strings.Contains(check, "1.0 HTTP+JSON") {
		t.Fatal(check)
	}
	if _, err := m.task(t.Context(), "status", sent.Ref); err != nil {
		t.Fatal(err)
	}
	out, err := m.task(t.Context(), "cancel", sent.Ref)
	if err != nil || out.Task.Status.State != wire.TaskStateCanceled {
		t.Fatalf("cancel: %+v %v", out, err)
	}
}

func TestCancelledDispatchDoesNotWaitForEarlierSend(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	m := New(t.TempDir(), func() string {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return ""
	}, nil)
	tool := TaskTool{Manager: m}
	args := map[string]any{"action": "send", "agent": "peer", "text": "work"}
	turn := WithSendScope(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _, _ = tool.Execute(turn, args) }()
	defer func() { close(release); <-done }()
	select {
	case <-entered:
	case <-done:
		t.Fatal("first dispatch did not reach the session")
	}
	ctx, cancel := context.WithTimeout(turn, 20*time.Millisecond)
	defer cancel()
	reply := make(chan error, 1)
	go func() { _, err := tool.Execute(ctx, args); reply <- err }()
	select {
	case err := <-reply:
		if !errors.Is(err, context.DeadlineExceeded) || calls.Load() != 1 {
			t.Errorf("queued dispatch = %v, sessions = %d", err, calls.Load())
		}
	case <-time.After(2 * time.Second):
		t.Error("timed out dispatch blocked on previous message")
	}
}

func TestCancelledRemotePromptIsNotShown(t *testing.T) {
	m := New(t.TempDir(), nil, func(protocol.QuestionRequest) protocol.QuestionReply {
		t.Error("asked a user after cancellation")
		return protocol.QuestionReply{Rejected: true}
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	task := &wire.Task{ID: "task", ContextID: "ctx", Status: wire.TaskStatus{State: wire.TaskStateInputRequired, Message: wire.NewMessage(wire.MessageRoleAgent, wire.NewTextPart("Continue?"))}}
	if _, err := m.answer(ctx, "peer", task); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}
