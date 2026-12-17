package a2a

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	wire "github.com/a2aproject/a2a-go/v2/a2a"

	"nekocode/internal/secrets"
	"nekocode/protocol"
)

func TestTaskUsesOriginalInterfaceAndChecksContextBeforeCancel(t *testing.T) {
	var reordered, recycled atomic.Bool
	var cancels atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			endpoints := []*wire.AgentInterface{wire.NewAgentInterface("http://"+r.Host+"/first", wire.TransportProtocolHTTPJSON)}
			if reordered.Load() {
				endpoints = append([]*wire.AgentInterface{wire.NewAgentInterface("http://"+r.Host+"/second", wire.TransportProtocolHTTPJSON)}, endpoints...)
			}
			if err := json.NewEncoder(w).Encode(wire.AgentCard{SupportedInterfaces: endpoints}); err != nil {
				t.Error(err)
			}
			return
		}
		contextID := "original"
		if recycled.Load() {
			contextID = "replacement"
		}
		task := wire.Task{ID: "42", ContextID: contextID, Status: wire.TaskStatus{State: wire.TaskStateWorking}}
		switch r.URL.Path {
		case "/first/message:send":
			if err := json.NewEncoder(w).Encode(map[string]any{"task": task}); err != nil {
				t.Error(err)
			}
		case "/first/tasks/42":
			if err := json.NewEncoder(w).Encode(task); err != nil {
				t.Error(err)
			}
		case "/first/tasks/42:cancel":
			cancels.Add(1)
			if err := json.NewEncoder(w).Encode(task); err != nil {
				t.Error(err)
			}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m := New(t.TempDir(), func() string { return "one" }, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: srv.URL + "/card"}})
	out, err := m.dispatch(t.Context(), "peer", sendInput{text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	reordered.Store(true)
	if _, err = m.task(t.Context(), "status", out.Ref); err != nil {
		t.Error(err)
	}
	reordered.Store(false)
	recycled.Store(true)
	if _, err = m.task(t.Context(), "cancel", out.Ref); err == nil || cancels.Load() != 0 {
		t.Errorf("mismatched context: %v, cancels=%d", err, cancels.Load())
	}
}

func TestTokenProtectedOnReload(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	t.Setenv("REVIEW_A2A_TEST_TOKEN", "synthetic-redaction-test-A2A-4758")
	token := os.Getenv("REVIEW_A2A_TEST_TOKEN")
	configure(t, m, map[string]agentConfig{"peer": {CardURL: "https://peer.example/card", TokenEnv: "REVIEW_A2A_TEST_TOKEN", Description: "configured " + token}})
	menu, _ := m.Menu(t.Context(), []string{"check"})
	if got := m.Command(t.Context(), nil); strings.Contains(got, token) || len(menu.Items) != 1 || strings.Contains(menu.Items[0].Description, token) {
		t.Fatal("configured credential was visible in the local catalog")
	}
	if secrets.Redact(os.Getenv("REVIEW_A2A_TEST_TOKEN")) != secrets.Replacement {
		t.Fatal("configured token is not redacted before discovery")
	}
}

func TestRejectAmbiguousInteractionAndIncompleteAnswers(t *testing.T) {
	questions := wire.NewDataPart(map[string]any{"type": "question", "interactionId": "q", "questions": []protocol.QuestionItem{{Question: "Which color?", Options: []protocol.QuestionOption{{Label: "red"}}}}})
	approval := wire.NewDataPart(map[string]any{"type": "approval", "interactionId": "approval"})
	for _, tc := range []struct {
		name    string
		parts   []*wire.Part
		wantAsk bool
		answer  [][]string
	}{
		{"oversized prompt", []*wire.Part{wire.NewTextPart(strings.Repeat("x", 10000))}, false, nil},
		{"invalid structured question", []*wire.Part{wire.NewDataPart(map[string]any{"type": "question", "interactionId": "q", "questions": []any{}})}, false, nil},
		{"unsafe option", []*wire.Part{wire.NewDataPart(map[string]any{"type": "question", "interactionId": "q", "questions": []protocol.QuestionItem{{Question: "Which?", Options: []protocol.QuestionOption{{Label: "x\x1b[31my"}}}}})}, false, nil},
		{"ambiguous", []*wire.Part{questions, approval}, false, [][]string{{"allow"}}},
		{"empty", []*wire.Part{questions}, true, [][]string{{}}},
		{"unknown option", []*wire.Part{questions}, true, [][]string{{"blue"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := false
			m := New(t.TempDir(), nil, func(protocol.QuestionRequest) protocol.QuestionReply {
				asked = true
				return protocol.QuestionReply{Answers: tc.answer}
			})
			task := &wire.Task{Status: wire.TaskStatus{Message: wire.NewMessage(wire.MessageRoleAgent, tc.parts...)}}
			if _, err := m.answer(t.Context(), "peer", task); err == nil || asked != tc.wantAsk {
				t.Fatalf("asked=%v err=%v", asked, err)
			}
		})
	}
}

func TestOversizedBindingDoesNotReturnUnreadableRef(t *testing.T) {
	var sends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}]}`, r.Host)
			return
		}
		task := wire.Task{ID: "task", ContextID: strings.Repeat("x", 1<<20), Status: wire.TaskStatus{State: wire.TaskStateWorking}}
		if r.Method == "POST" {
			sends.Add(1)
			if err := json.NewEncoder(w).Encode(map[string]any{"task": task}); err != nil {
				t.Error(err)
			}
			return
		}
		if err := json.NewEncoder(w).Encode(task); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	m := New(t.TempDir(), func() string { return "one" }, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: srv.URL + "/card"}})
	turn := WithSendScope(t.Context())
	out, err := m.dispatch(turn, "peer", sendInput{text: "work"})
	if err != nil {
		if out.Ref != "" || !strings.Contains(err.Error(), "do not resend") || !strings.Contains(err.Error(), `task ID "task"`) || len(err.Error()) > 1024 {
			t.Fatal(err)
		}
		if _, err := m.dispatch(turn, "peer", sendInput{text: "work"}); err == nil || sends.Load() != 1 {
			t.Fatalf("same-turn retry after accepted task: sends=%d: %v", sends.Load(), err)
		}
		return
	}
	if _, err = m.task(t.Context(), "status", out.Ref); err != nil {
		t.Fatalf("returned an unreadable ref: %v", err)
	}
}

func TestInvalidPeerResponseDoesNotBecomeAnAnswerOrPollableTask(t *testing.T) {
	for _, response := range []string{
		`{"message":{}}`,
		`{"message":{"messageId":"answer","role":"ROLE_AGENT","parts":[null]}}`,
		`{"message":{"messageId":"answer","role":"ROLE_AGENT","parts":[{"text":"answer"},null]}}`,
		`{"message":{"messageId":"echo","role":"ROLE_USER","parts":[{"text":"original request"}]}}`,
		`{"task":{"id":"task","contextId":"ctx","status":{}}}`,
		`{"task":{"id":"task","contextId":"ctx","status":{"state":"working"}}}`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/card" {
				_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}]}`, r.Host)
				return
			}
			_, _ = fmt.Fprint(w, response)
		}))
		t.Cleanup(srv.Close)
		m := New(t.TempDir(), func() string { return "one" }, nil)
		configure(t, m, map[string]agentConfig{"peer": {CardURL: srv.URL + "/card"}})
		out, err := m.dispatch(t.Context(), "peer", sendInput{text: "work"})
		if err == nil || out.Message != nil || out.Ref != "" {
			t.Errorf("accepted malformed response: %s", response)
		}
	}
}

func TestReplyChecksPromptIdentityBeforeAsking(t *testing.T) {
	for _, p := range []*wire.Message{
		{ID: "q", Role: wire.MessageRoleUser},
		{ID: "q", Role: wire.MessageRoleAgent, TaskID: "other"},
		{ID: "q", Role: wire.MessageRoleAgent, ContextID: "other"},
		{Role: wire.MessageRoleAgent},
	} {
		p.Parts = wire.ContentParts{wire.NewTextPart("What next?")}
		m := New(t.TempDir(), nil, func(protocol.QuestionRequest) protocol.QuestionReply {
			t.Error("showed unbound prompt")
			return protocol.QuestionReply{Rejected: true}
		})
		task := &wire.Task{ID: "task", ContextID: "ctx", Status: wire.TaskStatus{Message: p}}
		if _, err := m.answer(t.Context(), "peer", task); err == nil {
			t.Fatal("accepted mismatched prompt")
		}
	}
}

func TestReplyRechecksPendingQuestionAfterUserInput(t *testing.T) {
	var changed atomic.Bool
	var replies atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s/api"}]}`, r.Host)
			return
		}
		question := "first"
		if changed.Load() {
			question = "second"
		}
		task := fmt.Sprintf(`{"id":"task","contextId":"ctx","status":{"state":"TASK_STATE_INPUT_REQUIRED","message":{"role":"ROLE_AGENT","messageId":"q","parts":[{"text":%q}]}}}`, question)
		switch r.Method + " " + r.URL.Path {
		case "GET /api/tasks/task":
			_, _ = fmt.Fprint(w, task)
		case "POST /api/message:send":
			if changed.Load() {
				replies.Add(1)
			}
			_, _ = fmt.Fprintf(w, `{"task":%s}`, task)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	m := New(t.TempDir(), func() string { return "session" }, func(protocol.QuestionRequest) protocol.QuestionReply {
		changed.Store(true)
		return protocol.QuestionReply{Answers: [][]string{{"answer to first"}}}
	})
	configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
	out, err := m.dispatch(t.Context(), "peer", sendInput{text: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.task(t.Context(), "reply", out.Ref); err == nil || replies.Load() != 0 {
		t.Fatalf("err=%v replies=%d", err, replies.Load())
	}
}

func TestDisableDuringDiscoveryStopsDispatch(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			close(started)
			<-release
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}]}`, r.Host)
			return
		}
		sends.Add(1)
		_, _ = fmt.Fprint(w, `{"message":{"messageId":"a","role":"ROLE_AGENT","parts":[{"text":"done"}]}}`)
	}))
	defer server.Close()
	m := New(t.TempDir(), func() string { return "session" }, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
	done := make(chan error, 1)
	go func() {
		_, err := m.dispatch(t.Context(), "peer", sendInput{text: "work"})
		done <- err
	}()
	<-started
	err := m.setEnabled(t.Context(), "peer", false, "")
	close(release)
	if resultErr := <-done; err != nil || resultErr == nil || sends.Load() != 0 {
		t.Fatalf("disable=%v send=%v requests=%d", err, resultErr, sends.Load())
	}
}

func TestStructuredQuestionDisplaysReasonOnce(t *testing.T) {
	q := protocol.QuestionItem{Question: "Which branch?", Custom: true}
	m := New(t.TempDir(), nil, func(req protocol.QuestionRequest) protocol.QuestionReply {
		if got := req.Questions[0].Question; got != "Branch does not exist.\nWhich branch?" {
			t.Errorf("displayed question %q", got)
		}
		return protocol.QuestionReply{Answers: [][]string{{"main"}}}
	})
	msg := wire.NewMessage(wire.MessageRoleAgent, wire.NewTextPart("Branch does not exist."), wire.NewTextPart(q.Question),
		wire.NewDataPart(map[string]any{"type": "question", "interactionId": "q", "questions": []protocol.QuestionItem{q}}))
	if _, err := m.answer(t.Context(), "peer", &wire.Task{Status: wire.TaskStatus{Message: msg}}); err != nil {
		t.Fatal(err)
	}
}

func TestStructuredTaskStatus(t *testing.T) {
	task := &wire.Task{Status: wire.TaskStatus{State: wire.TaskStateCompleted, Message: wire.NewMessage(wire.MessageRoleAgent, wire.NewDataPart(false))},
		Artifacts: []*wire.Artifact{{Parts: wire.ContentParts{wire.NewDataPart(map[string]any{"count": 2})}}}}
	if got := formatTaskStatus(result{Ref: "ref", Task: task}); !strings.Contains(got, "\nfalse") || !strings.Contains(got, `{"count":2}`) {
		t.Fatalf("missing structured result in %q", got)
	}
}

func TestOneActiveReplyAcrossManagers(t *testing.T) {
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}]}`, r.Host)
			return
		}
		const task = `{"id":"task","contextId":"ctx","status":{"state":"TASK_STATE_INPUT_REQUIRED","message":{"role":"ROLE_AGENT","messageId":"question","parts":[{"text":"Which branch?"}]}}}`
		if r.Method == http.MethodPost {
			sends.Add(1)
			_, _ = fmt.Fprintf(w, `{"task":%s}`, task)
			return
		}
		_, _ = fmt.Fprint(w, task)
	}))
	defer server.Close()
	home := t.TempDir()
	session := func() string { return "session" }
	asked, release := make(chan struct{}), make(chan struct{})
	first := New(home, session, func(protocol.QuestionRequest) protocol.QuestionReply {
		close(asked)
		<-release
		return protocol.QuestionReply{Answers: [][]string{{"main"}}}
	})
	configure(t, first, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
	second := New(home, session, func(protocol.QuestionRequest) protocol.QuestionReply {
		t.Error("second client also displayed the question")
		return protocol.QuestionReply{Answers: [][]string{{"dev"}}}
	})
	out, err := first.dispatch(t.Context(), "peer", sendInput{text: "work"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := first.task(t.Context(), "reply", out.Ref)
		done <- err
	}()
	select {
	case <-asked:
	case err := <-done:
		t.Fatalf("reply ended before prompt: %v", err)
	}
	_, secondErr := second.task(t.Context(), "reply", out.Ref)
	close(release)
	if firstErr := <-done; firstErr != nil || secondErr == nil || sends.Load() != 2 {
		t.Fatalf("first=%v second=%v total sends=%d", firstErr, secondErr, sends.Load())
	}
}

func TestCancelRechecksConfigurationAfterStatus(t *testing.T) {
	var m *Manager
	var cancels atomic.Int32
	const task = `{"id":"task","contextId":"ctx","status":{"state":"TASK_STATE_WORKING"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/card":
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}]}`, r.Host)
		case "/message:send":
			_, _ = fmt.Fprintf(w, `{"task":%s}`, task)
		case "/tasks/task":
			if err := m.setEnabled(r.Context(), "peer", false, ""); err != nil {
				t.Error(err)
			}
			_, _ = fmt.Fprint(w, task)
		case "/tasks/task:cancel":
			cancels.Add(1)
			_, _ = fmt.Fprint(w, task)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	m = New(t.TempDir(), func() string { return "session" }, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
	out, err := m.dispatch(t.Context(), "peer", sendInput{text: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.task(t.Context(), "cancel", out.Ref); err == nil || cancels.Load() != 0 {
		t.Fatalf("cancel=%v requests=%d", err, cancels.Load())
	}
}
