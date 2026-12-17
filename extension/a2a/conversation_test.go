package a2a

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	wire "github.com/a2aproject/a2a-go/v2/a2a"

	"nekocode/protocol"
)

func TestInvalidRoutingArgumentsNeverStartANewConversation(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/card" {
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolVersion":"1.0","protocolBinding":"HTTP+JSON","url":"http://%s"}]}`, r.Host)
			return
		}
		_, _ = fmt.Fprint(w, `{"message":{"role":"ROLE_AGENT","messageId":"answer","parts":[{"text":"received"}]}}`)
	}))
	defer server.Close()
	m := New(t.TempDir(), func() string { return "session" }, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
	task := &TaskTool{Manager: m}
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"contextRef", "saved-conversation"},
		{"ref", map[string]any{"id": "saved-task"}},
	} {
		args := map[string]any{"action": "send", "agent": "peer", "text": "continue", tc.key: tc.value}
		if _, err := task.Execute(t.Context(), args); err == nil || !strings.Contains(err.Error(), tc.key) {
			t.Errorf("invalid %s was not explained: %v", tc.key, err)
		}
	}
	if got := requests.Load(); got != 0 {
		t.Errorf("invalid continuation contacted the peer %d times", got)
	}
	if _, err := (&CatalogTool{Manager: m}).Execute(t.Context(), map[string]any{"agentName": "peer"}); err == nil {
		t.Error("misspelled agent selector returned the whole catalog")
	}
}

func TestConversationSurvivesRestart(t *testing.T) {
	const version = "1.0"
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolVersion":%q,"protocolBinding":"JSONRPC","url":"http://%s/rpc"}]}`, version, r.Host)
			return
		}
		var req struct {
			ID     json.RawMessage
			Params struct {
				Message struct {
					ContextID, TaskID string
					ReferenceTaskIDs  []string
					Parts             []struct{ Text string }
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		sends.Add(1)
		msg := req.Params.Message
		if msg.TaskID != "" {
			t.Error("restarted an existing task")
		}
		text := msg.Parts[0].Text
		if text == "first" && msg.ContextID != "" || text != "first" && msg.ContextID != "server/context" {
			t.Errorf("unexpected context %q for %s", msg.ContextID, text)
		}
		if text == "third" && (len(msg.ReferenceTaskIDs) != 1 || msg.ReferenceTaskIDs[0] != "previous-task") {
			t.Errorf("missing related task: %v", msg.ReferenceTaskIDs)
		}
		var result string
		state, role := "TASK_STATE_COMPLETED", "ROLE_AGENT"
		if text == "second" || text == "wrong-task-context" {
			contextID := "server/context"
			if text == "wrong-task-context" {
				contextID = "other"
			}
			result = fmt.Sprintf(`{"kind":"task","id":"previous-task","contextId":%q,"status":{"state":%q}}`, contextID, state)
			result = `{"task":` + result + "}"
		} else {
			context := "server/context"
			if text == "mismatch" {
				context = "other"
			}
			result = fmt.Sprintf(`{"kind":"message","messageId":"answer","role":%q,"contextId":%q,"parts":[{"kind":"text","text":"hello"}]}`, role, context)
			result = `{"message":` + result + "}"
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
	}))
	defer server.Close()
	home := t.TempDir()
	owner := "one"
	session := func() string { return owner }
	cfg := agentConfig{CardURL: server.URL + "/card"}
	configure(t, New(home, session, nil), map[string]agentConfig{"a": cfg, "b": cfg})
	turn := WithSendScope(t.Context())
	send := func(alias, text, ref string) (map[string]any, error) {
		args := map[string]any{"action": "send", "agent": alias, "text": text}
		if ref != "" {
			args["context_ref"] = ref
		}
		out, err := (&TaskTool{Manager: New(home, session, nil)}).Execute(turn, args)
		if err != nil {
			return nil, err
		}
		var r map[string]any
		err = json.Unmarshal([]byte(out.Text), &r)
		return r, err
	}
	first, err := send("a", "first", "")
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := first["context_ref"].(string)
	if ref == "" || first["ref"] != nil {
		t.Fatal("direct message missing independent context reference")
	}
	if _, err = send("b", "second", ref); err == nil {
		t.Error("accepted context from another agent")
	}
	owner = "two"
	if _, err = send("a", "second", ref); err == nil {
		t.Error("accepted context from another session")
	}
	owner = "one"
	if sends.Load() != 1 {
		t.Fatal("sent invalid cross-context request")
	}
	second, err := send("a", "second", ref)
	if err != nil || second["ref"] == nil || second["context_ref"] != second["ref"] {
		t.Fatalf("task refs: %v %v", second, err)
	}
	if _, err = send("a", "third", second["ref"].(string)); err != nil {
		t.Fatal(err)
	}
	if sends.Load() != 3 {
		t.Fatalf("%d sends", sends.Load())
	}
	for _, mismatch := range []string{"mismatch", "wrong-task-context"} {
		turn = WithSendScope(t.Context())
		if _, err = send("a", mismatch, ref); err == nil || !strings.Contains(err.Error(), "may already have been executed") {
			t.Fatalf("%s: %v", mismatch, err)
		}
		before := sends.Load()
		for _, retryRef := range []string{"", ref} {
			if _, err = send("a", "rephrased", retryRef); err == nil || !strings.Contains(err.Error(), "no new message was sent") {
				t.Fatalf("retry with ref %q: %v", retryRef, err)
			}
		}
		if sends.Load() != before {
			t.Fatal("sent another request after a context mismatch")
		}
		if _, err = send("b", "first", ""); err != nil {
			t.Fatalf("unrelated peer blocked: %v", err)
		}
	}
	turn = WithSendScope(t.Context())
	if _, err = send("a", "first", ""); err != nil {
		t.Fatalf("fresh send in new turn: %v", err)
	}
}

func TestThirdPartyJSONQuestion(t *testing.T) {
	for _, v := range []any{[]any{"Which city?", "Tokyo", "Paris"}, map[string]any{"type": "question", "prompt": "Which city?"}} {
		m := New(t.TempDir(), nil, func(q protocol.QuestionRequest) protocol.QuestionReply {
			if len(q.Questions) != 1 || !strings.Contains(q.Questions[0].Question, "Which city?") {
				t.Fatalf("missing question: %v", q)
			}
			return protocol.QuestionReply{Answers: [][]string{{"Tokyo"}}}
		})
		task := &wire.Task{ID: "task", ContextID: "chat", Status: wire.TaskStatus{Message: wire.NewMessage(wire.MessageRoleAgent, wire.NewDataPart(v))}}
		msg, err := m.answer(t.Context(), "peer", task)
		if err != nil || msg.Parts[0].Text() != "Tokyo" || msg.ContextID != "chat" || msg.TaskID != "task" {
			t.Fatalf("reply: %v %v", msg, err)
		}
	}
}

func TestReplyToHistoryOnlyPrompt(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprint("changed=", change), func(t *testing.T) {
			var sends, reads atomic.Int32
			const initial = `{"id":"t","contextId":"c","status":{"state":"TASK_STATE_INPUT_REQUIRED"}}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/card":
					_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s","protocolVersion":"1.0","protocolBinding":"HTTP+JSON"}]}`, r.Host)
				case "/message:send":
					if sends.Add(1) == 1 {
						_, _ = fmt.Fprintf(w, `{"task":%s}`, initial)
						return
					}
					var req wire.SendMessageRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Error(err)
						return
					}
					if req.Message.TaskID != "t" || req.Message.ContextID != "c" || req.Message.Parts[0].Text() != "Tokyo" {
						t.Error("foreign or incomplete reply")
					}
					_, _ = fmt.Fprint(w, `{"message":{"role":"ROLE_AGENT","messageId":"ack","parts":[{"text":"ok"}]}}`)
				case "/tasks/t":
					if r.URL.Query().Get("historyLength") != "1" {
						_, _ = fmt.Fprint(w, initial)
						return
					}
					prompt := "Which city?"
					if reads.Add(1) > 1 && change {
						prompt = "Which country?"
					}
					_, _ = fmt.Fprintf(w, `{"id":"t","contextId":"c","status":{"state":"TASK_STATE_INPUT_REQUIRED"},"history":[{"messageId":"q","role":"ROLE_AGENT","parts":[{"text":%q}]}]}`, prompt)
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer server.Close()
			m := New(t.TempDir(), func() string { return "session" }, func(q protocol.QuestionRequest) protocol.QuestionReply {
				if len(q.Questions) != 1 || q.Questions[0].Question != "Which city?" {
					t.Fatalf("wrong prompt: %v", q)
				}
				return protocol.QuestionReply{Answers: [][]string{{"Tokyo"}}}
			})
			configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
			start, err := m.dispatch(t.Context(), "peer", sendInput{text: "start"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.task(t.Context(), "reply", start.Ref)
			if change {
				if err == nil || !strings.Contains(err.Error(), "changed") || sends.Load() != 1 {
					t.Fatalf("stale prompt: sends=%d err=%v", sends.Load(), err)
				}
			} else if err != nil || sends.Load() != 2 {
				t.Fatalf("reply: sends=%d err=%v", sends.Load(), err)
			}
		})
	}
}
