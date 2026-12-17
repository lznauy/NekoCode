package a2a

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestToolSendsStructuredMessage(t *testing.T) {
	payload := map[string]any{"skill": "lookup", "arguments": map[string]any{"items": []any{"one", float64(2), false, nil}}}
	const version = "1.0"
	for _, transport := range []string{"JSONRPC", "HTTP+JSON"} {
		t.Run(version+"/"+transport, func(t *testing.T) {
			var wantText atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/card" {
					_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s/api","protocolVersion":%q,"protocolBinding":%q}]}`, r.Host, version, transport)
					return
				}
				type message struct {
					Parts   []map[string]any `json:"parts"`
					Content []map[string]any `json:"content"`
				}
				var req struct {
					ID      json.RawMessage
					Params  struct{ Message message }
					Message message
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				parts := req.Message.Parts
				if transport == "JSONRPC" {
					parts = req.Params.Message.Parts
				}
				if wantText.Load() {
					if len(parts) != 2 || parts[0]["text"] != "context" {
						t.Errorf("mixed parts: %v", parts)
						return
					}
					parts = parts[1:]
				}
				if len(parts) != 1 {
					t.Errorf("parts: %v", parts)
					return
				}
				data := parts[0]["data"]
				if !reflect.DeepEqual(data, payload) {
					t.Errorf("data on wire: %v", parts[0])
				}
				if parts[0]["mediaType"] != "application/json" {
					t.Errorf("missing JSON media type: %v", parts[0])
				}
				task := `{"task":{"id":"job","contextId":"ctx","status":{"state":"TASK_STATE_WORKING"}}}`
				if transport == "JSONRPC" {
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, task)
				} else {
					_, _ = fmt.Fprint(w, task)
				}
			}))
			defer server.Close()
			m := New(t.TempDir(), func() string { return "session" }, nil)
			configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
			tool := &TaskTool{Manager: m}
			args := map[string]any{"action": "send", "agent": "peer", "data": payload}
			for _, mixed := range []bool{false, true} {
				wantText.Store(mixed)
				if mixed {
					args["text"] = "context"
				}
				if _, err := tool.Execute(t.Context(), args); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestRejectInvalidStructuredSendBeforeDiscovery(t *testing.T) {
	m := New(t.TempDir(), func() string { return "session" }, nil)
	tool := &TaskTool{Manager: m}
	for _, args := range []map[string]any{
		{"action": "send", "agent": "peer", "data": "{}"},
		{"action": "send", "agent": "peer", "data": nil, "text": "hello"},
		{"action": "send", "agent": "peer", "data": map[string]any{}, "text": 42},
		{"action": "send", "agent": "peer", "data": map[string]any{"value": strings.Repeat("a", 1<<20)}},
		{"action": "send", "agent": "peer", "data": map[string]any{"a": true}, "text": strings.Repeat("a", 1<<20)},
		{"action": "list", "data": map[string]any{}},
		{"action": "reply", "ref": "fake", "data": map[string]any{"answer": "yes"}},
	} {
		if _, err := tool.Execute(t.Context(), args); err == nil || (!strings.Contains(err.Error(), "data") && !strings.Contains(err.Error(), "text") && !strings.Contains(err.Error(), "1 MiB")) {
			t.Errorf("%s: %v", args["action"], err)
		}
	}
}

func TestJSONRPCBareSendResult(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
	}{
		{"task", `{"id":"job","contextId":"ctx","status":{"state":"TASK_STATE_WORKING"}}`},
		{"message", `{"messageId":"msg","role":"ROLE_AGENT","parts":[{"text":"done"}]}`},
		{"missing context", `{"id":"job","status":{"state":"TASK_STATE_WORKING"}}`},
		{"ambiguous", `{"id":"job","contextId":"ctx","status":{"state":"TASK_STATE_WORKING"},"messageId":"msg","role":"ROLE_AGENT","parts":[{"text":"done"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/card" {
					_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s/api","protocolVersion":"1.0","protocolBinding":"JSONRPC"}]}`, r.Host)
					return
				}
				var envelope struct{ ID json.RawMessage }
				if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil {
					t.Error(err)
					return
				}
				sends.Add(1)
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, envelope.ID, tc.raw)
			}))
			defer server.Close()
			m := New(t.TempDir(), func() string { return "session" }, nil)
			configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
			tool := &TaskTool{Manager: m}
			_, err := tool.Execute(t.Context(), map[string]any{"action": "send", "agent": "peer", "data": map[string]any{}})
			if err == nil || sends.Load() != 1 {
				t.Fatalf("sends=%d err=%v", sends.Load(), err)
			}
		})
	}
}

func TestInitialSendHonorsDeclaredInputMode(t *testing.T) {
	for _, tc := range []struct {
		name, modes, skills, text string
		data, wantSend            bool
		hint                      string
	}{
		{"text only rejects data", `["text/plain"]`, `[{}]`, "", true, false, "text/plain"},
		{"mixed includes unsupported data", `["text/plain"]`, `[]`, "hello", true, false, "text/plain"},
		{"JSON only rejects text", `["application/json"]`, `[]`, "hello", false, false, "application/json"},
		{"skill overrides default", `["text/plain"]`, `[{},{"inputModes":["application/json"]}]`, "", true, true, ""},
		{"all skills override default", `["application/json"]`, `[{"inputModes":["text/plain"]}]`, "hello", false, true, ""},
		{"override rules out default", `["application/json"]`, `[{"inputModes":["text/plain"]}]`, "", true, false, "text/plain"},
		{"skill with no known default", `null`, `[{},{"inputModes":["text/plain"]}]`, "", true, true, ""},
		{"parameterized mixed-case text", `["Text/Plain; charset=utf-8"]`, `[]`, "", true, false, "text/plain"},
		{"both formats supported", `["text/plain","application/json"]`, `[]`, "hello", true, true, ""},
		{"missing declarations", `null`, `[{}]`, "", true, true, ""},
		{"malformed optional metadata", `["text/plain"]`, `[{"inputModes":"application/json"}]`, "", true, false, "inputModes"},
		{"wildcard skill", `["text/plain"]`, `[{"inputModes":["*/*"]}]`, "", true, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/card" {
					_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s/api","protocolVersion":"1.0","protocolBinding":"JSONRPC"}],"defaultInputModes":%s,"skills":%s}`, r.Host, tc.modes, tc.skills)
					return
				}
				sends.Add(1)
				var req struct{ ID json.RawMessage }
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"message":{"messageId":"answer","role":"ROLE_AGENT","parts":[{"text":"ok"}]}}}`, req.ID)
			}))
			defer server.Close()
			m := New(t.TempDir(), func() string { return "session" }, nil)
			configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
			args := map[string]any{"action": "send", "agent": "peer", "text": tc.text}
			if tc.data {
				args["data"] = map[string]any{"action": "hello"}
			}
			_, err := (&TaskTool{Manager: m}).Execute(t.Context(), args)
			if tc.wantSend {
				if err != nil || sends.Load() != 1 {
					t.Fatalf("sends=%d err=%v", sends.Load(), err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.hint) || sends.Load() != 0 {
				t.Fatalf("sends=%d err=%v", sends.Load(), err)
			}
		})
	}
}
