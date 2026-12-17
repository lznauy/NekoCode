package agent

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/provider/anthropic"
	"nekocode/provider/openai"
	"nekocode/provider/reasoning"
	"nekocode/provider/types"
)

func TestOpenAIRefusalDeltaWithNormalStopIsIncomplete(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"I will check."}}]}

data: {"choices":[{"delta":{"refusal":"I cannot fulfill that request."}}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer server.Close()
	a := newTestAgent()
	a.deps.llmClient = openai.New("", server.URL, "local-test-model")
	result := a.RunContext(t.Context(), "review the request", nil, nil)
	if result.StopReason != "incomplete" || result.FinalOutput != "" || result.Error == nil || !strings.Contains(result.Error.Error(), "refusal") {
		t.Fatalf("provider refusal reported as answer: %+v", result)
	}
}

func TestConflictingStreamedToolCalls(t *testing.T) {
	first := types.ToolCallDelta{Index: 0, ID: "first", Name: "read", Arguments: "{}"}
	for _, second := range []types.ToolCallDelta{
		{Index: 1, ID: "first", Name: "glob", Arguments: "{}"},
		{Index: -1, ID: "bad", Name: "read", Arguments: "{}"},
		{Index: 0, ID: "second"},
		{Index: 0, Name: "glob"},
	} {
		a, _ := newTestAgentWithLLM(types.StreamToken{ToolCallDelta: &first}, types.StreamToken{ToolCallDelta: &second})
		before := a.deps.ctxMgr.Len()
		result := a.modelRunner.reason("check")
		if !errors.Is(a.run.err, protocol.ErrIncompleteResponse) || len(result.ToolCalls) != 0 || a.deps.ctxMgr.Len() != before {
			t.Fatalf("accepted conflicting delta %+v: result=%+v err=%v", second, result, a.run.err)
		}
	}
}

func TestOpenAIRejectsToolCallAfterStop(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"Done."},"finish_reason":"stop"}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"x","function":{"name":"read","arguments":"{}"}}]}}]}

data: [DONE]

`)
	}))
	defer server.Close()
	a := newTestAgent()
	a.deps.llmClient = openai.New("", server.URL, "local-test")
	before := a.deps.ctxMgr.Len()
	result := a.modelRunner.reason("check")
	if !errors.Is(a.run.err, protocol.ErrIncompleteResponse) || len(result.ToolCalls) != 0 || a.deps.ctxMgr.Len() != before {
		t.Fatalf("late call accepted: result=%+v err=%v", result, a.run.err)
	}
}

func TestMalformedWireFieldsCannotCommit(t *testing.T) {
	const toolStart = `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"read","input":{}}}`
	const toolStop = `{"type":"content_block_stop","index":0}`
	const messageStop = `{"type":"message_stop"}`
	const firstCall = `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"read"}}]}}]}`
	for _, tc := range []struct {
		name      string
		anthropic bool
		frames    []string
	}{
		{"openai null choice", false, []string{`{"choices":[{"delta":{"content":"partial"}}]}`, `{"choices":[null]}`, `{"choices":[{"finish_reason":"stop"}]}`, "[DONE]"}},
		{"openai ambiguous choice", false, []string{`{"choices":[{"index":0,"delta":{"content":"A"}},{"index":1,"delta":{"content":"B"}}]}`, `{"choices":[{"index":null,"delta":{"content":"X"}}]}`, "[DONE]"}},
		{"openai unindexed choice in mixed stream", false, []string{`{"choices":[{"index":1,"delta":{"content":"B"}}]}`, `{"choices":[{"delta":{"content":"X"}}]}`, "[DONE]"}},
		{"openai null index", false, []string{firstCall, `{"choices":[{"delta":{"tool_calls":[{"index":null,"function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`, "[DONE]"}},
		{"openai missing index", false, []string{firstCall, `{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`, "[DONE]"}},
		{"openai malformed finish", false, []string{`{"choices":[{"delta":{"content":"partial"}}]}`, `{"choices":[{"delta":{"content":{}},"finish_reason":"length"}]}`, "[DONE]"}},
		{"anthropic malformed terminal JSON", true, []string{`{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}`, `{"type":"message_delta","delta":{"stop_reason":"max_tokens"}`, messageStop}},
		{"anthropic ambiguous input", true, []string{`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"read","input":{"path":"sample.txt"}}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"limit\":2}"}}`, toolStop, messageStop}},
		{"anthropic missing index", true, []string{toolStart, `{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{}"}}`, toolStop, messageStop}},
		{"anthropic null stop index", true, []string{toolStart, `{"type":"content_block_stop","index":null}`, messageStop}},
		{"anthropic missing text", true, []string{`{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}`, `{"type":"content_block_delta","delta":{"type":"text_delta"}}`, messageStop}},
		{"anthropic null text", true, []string{`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"partial"}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":null}}`, toolStop, messageStop}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for _, frame := range tc.frames {
					_, _ = io.WriteString(w, "data: "+frame+"\n\n")
				}
			}))
			defer server.Close()
			a := newTestAgent()
			if tc.anthropic {
				a.deps.llmClient = anthropic.New("", server.URL, "local")
			} else {
				a.deps.llmClient = openai.New("", server.URL, "local")
			}
			before := a.deps.ctxMgr.Len()
			r := a.modelRunner.reason("check")
			if !errors.Is(a.run.err, protocol.ErrIncompleteResponse) || r.ActionInput != "" || len(r.ToolCalls) != 0 || a.deps.ctxMgr.Len() != before {
				t.Fatalf("result=%+v err=%v", r, a.run.err)
			}
			if tc.name == "openai malformed finish" && !strings.Contains(a.run.err.Error(), "token limit") {
				t.Fatalf("lost truncation reason: %v", a.run.err)
			}
		})
	}
}

func TestSignedThinkingSurvivesTranscriptReplay(t *testing.T) {
	frames := []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"before"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"thinking","thinking":"one","signature":"first"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"thinking_delta","thinking":"two"}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"signature_delta","signature":"second"}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"r","name":"read","input":{}}}`,
		`{"type":"content_block_stop","index":4}`,
		`{"type":"content_block_start","index":5,"content_block":{"type":"text","text":"after"}}`,
		`{"type":"content_block_stop","index":5}`,
		`{"type":"message_stop"}`,
	}
	requests := make(chan []byte, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		requests <- body
		for _, frame := range frames {
			_, _ = io.WriteString(w, "data: "+frame+"\n\n")
		}
	}))
	defer server.Close()
	client := anthropic.New("", server.URL, "local")
	client.SetReasoningSettings(types.ReasoningSettings{Replay: reasoning.ReplaySigned})
	a := newTestAgent()
	a.deps.llmClient = client
	result := a.modelRunner.reason("check")
	if a.run.err != nil || len(result.ToolCalls) != 1 {
		t.Fatalf("result=%+v err=%v", result, a.run.err)
	}
	<-requests
	data, err := json.Marshal(a.deps.ctxMgr.Snapshot().Transcript)
	if err != nil {
		t.Fatal(err)
	}
	var restored []types.Message
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	tokens, errs := client.ChatStream(t.Context(), restored, nil)
	for range tokens {
	}
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Messages []struct {
			Role    string
			Content json.RawMessage
		}
	}
	if err := json.Unmarshal(<-requests, &wire); err != nil {
		t.Fatal(err)
	}
	var blocks []struct{ Type, Thinking, Signature, Text, Data string }
	if err := json.Unmarshal(wire.Messages[len(wire.Messages)-1].Content, &blocks); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, b := range blocks {
		kinds = append(kinds, b.Type)
	}
	if !slices.Equal(kinds, []string{"text", "redacted_thinking", "thinking", "thinking", "tool_use", "text"}) || blocks[0].Text != "before" || blocks[1].Data != "opaque" || blocks[5].Text != "after" {
		t.Fatalf("unexpected replay order or data: %+v", blocks)
	}
	var signed []types.SignedThinkingBlock
	for _, b := range blocks {
		if b.Type == "thinking" {
			signed = append(signed, types.SignedThinkingBlock{Text: b.Thinking, Signature: b.Signature})
		}
	}
	want := []types.SignedThinkingBlock{{Text: "one", Signature: "first"}, {Text: "two", Signature: "second"}}
	if !slices.Equal(signed, want) {
		t.Fatalf("replayed blocks = %+v", signed)
	}
}

func TestOpenAIKeepsPrimaryChoice(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"A"}}]}

data: {"choices":[{"index":1,"delta":{"tool_calls":[{"index":0,"id":"other","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[{"index":1,"delta":{"content":"other"}},{"index":0,"delta":{"content":"B"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer server.Close()
	a := newTestAgent()
	a.deps.llmClient = openai.New("", server.URL, "local")
	r := a.modelRunner.reason("check")
	if a.run.err != nil || r.ActionInput != "AB" || len(r.ToolCalls) != 0 {
		t.Fatalf("result=%+v err=%v", r, a.run.err)
	}
}
