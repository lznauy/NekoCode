package responses

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/provider/reasoning"
	"nekocode/provider/types"
)

func TestChatRequestShapeAndResponseParsing(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{
			"id": "resp_123",
			"status": "completed",
			"output": [
				{"type": "reasoning", "id": "rs_1", "summary": [{"type": "summary_text", "text": "thinking step"}]},
				{"type": "message", "id": "msg_1", "role": "assistant", "content": [{"type": "output_text", "text": "done"}]},
				{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "read", "arguments": "{\"path\":\"a.go\"}"}
			],
			"usage": {
				"input_tokens": 120,
				"output_tokens": 45,
				"total_tokens": 165,
				"input_tokens_details": {"cached_tokens": 80},
				"output_tokens_details": {"reasoning_tokens": 15}
			}
		}`)
	}))
	defer server.Close()

	client := New("sk-test", server.URL, "gpt-5.4")
	client.SetMaxTokens(4096)
	client.SetReasoningSettings(reasoning.Settings{Effort: "high", DisableEffort: "none"})
	resp, err := client.Chat(context.Background(), []types.Message{
		{Role: "system", Content: "sys rule"},
		{Role: "user", Source: types.MessageSourceCompaction, Content: "enc_blob_1"},
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "checking", ToolCalls: []types.ToolCall{{ID: "call_0", Type: "function", Function: types.FunctionCall{Name: "glob", Arguments: `{"pattern":"*.go"}`}}}},
		{Role: "tool", ToolCallID: "call_0", Content: "a.go"},
	}, []types.ToolDef{{
		Type: "function",
		Function: types.FunctionDef{
			Name:        "read",
			Description: "read file",
			Parameters:  types.Parameters{Type: "object", Properties: map[string]types.Property{"path": {Type: "string"}}},
		},
	}})
	if err != nil {
		t.Fatalf("Chat error: %v", err)
	}
	if gotPath != "/v1/responses" || gotAuth != "Bearer sk-test" {
		t.Fatalf("request path=%q auth=%q", gotPath, gotAuth)
	}
	if gotBody["instructions"] != "sys rule" || gotBody["store"] != false || gotBody["max_output_tokens"] != float64(4096) {
		t.Fatalf("unexpected body fields: %#v", gotBody)
	}
	if r, ok := gotBody["reasoning"].(map[string]any); !ok || r["effort"] != "high" {
		t.Fatalf("reasoning = %#v, want effort=high", gotBody["reasoning"])
	}
	tools, ok := gotBody["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %#v", gotBody["tools"])
	}
	tool0 := tools[0].(map[string]any)
	if tool0["type"] != "function" || tool0["name"] != "read" {
		t.Fatalf("unexpected tool shape: %#v", tool0)
	}
	input := gotBody["input"].([]any)
	if len(input) != 5 {
		t.Fatalf("input len = %d, want 5: %#v", len(input), input)
	}
	if input[0].(map[string]any)["type"] != "compaction" || input[0].(map[string]any)["encrypted_content"] != "enc_blob_1" {
		t.Fatalf("compaction item = %#v", input[0])
	}
	if input[3].(map[string]any)["type"] != "function_call" || input[4].(map[string]any)["type"] != "function_call_output" {
		t.Fatalf("tool items = %#v / %#v", input[3], input[4])
	}
	if len(resp.Choices) != 1 {
		t.Fatalf("choices = %d", len(resp.Choices))
	}
	ch := resp.Choices[0]
	if ch.FinishReason != "tool_calls" || ch.Message.Content != "done" || ch.Message.ReasoningContent != "thinking step" {
		t.Fatalf("choice = %+v", ch)
	}
	if len(ch.Message.ToolCalls) != 1 || ch.Message.ToolCalls[0].ID != "call_1" || ch.Message.ToolCalls[0].Function.Name != "read" {
		t.Fatalf("tool calls = %+v", ch.Message.ToolCalls)
	}
	if resp.Usage.PromptTokens != 120 || resp.Usage.CompletionTokens != 45 || resp.Usage.CacheHitTokens != 80 || resp.Usage.CacheMissTokens != 40 || resp.Usage.ReasoningTokens != 15 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
}

func TestChatStreamTextReasoningAndParallelTools(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"type":"response.reasoning_summary_text.delta","delta":"plan "}`,
			`{"type":"response.output_text.delta","delta":"hello "}`,
			`{"type":"response.output_text.delta","delta":"world"}`,
			`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"read"}}`,
			`{"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_a","delta":"{\"path\":"}`,
			`{"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_a","delta":"\"x.go\"}"}`,
			`{"type":"response.output_item.added","output_index":2,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"glob"}}`,
			`{"type":"response.function_call_arguments.done","output_index":2,"item_id":"fc_b","arguments":"{\"pattern\":\"*\"}"}`,
			`{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":50,"output_tokens":20,"input_tokens_details":{"cached_tokens":30},"output_tokens_details":{"reasoning_tokens":5}}}}`,
		}
		for _, ev := range events {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	defer server.Close()

	client := New("sk-test", server.URL, "gpt-5.4")
	tokens, errs := client.ChatStream(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, nil)
	var text, reason string
	var finish string
	var usage types.StreamUsage
	calls := map[int]*types.ToolCall{}
	for tok := range tokens {
		text += tok.Content
		reason += tok.ReasoningContent
		if tok.FinishReason != "" {
			finish = tok.FinishReason
		}
		if tok.Usage != nil {
			usage.Merge(tok.Usage)
		}
		if tc := tok.ToolCallDelta; tc != nil {
			entry := calls[tc.Index]
			if entry == nil {
				entry = &types.ToolCall{Index: tc.Index}
				calls[tc.Index] = entry
			}
			if tc.ID != "" {
				entry.ID = tc.ID
			}
			if tc.Name != "" {
				entry.Function.Name = tc.Name
			}
			entry.Function.Arguments += tc.Arguments
		}
	}
	if err := <-errs; err != nil {
		t.Fatalf("ChatStream error: %v", err)
	}
	if text != "hello world" || reason != "plan " || finish != "tool_calls" {
		t.Fatalf("text=%q reason=%q finish=%q", text, reason, finish)
	}
	if len(calls) != 2 || calls[0].ID != "call_a" || calls[0].Function.Arguments != `{"path":"x.go"}` || calls[1].ID != "call_b" || calls[1].Function.Arguments != `{"pattern":"*"}` {
		t.Fatalf("calls = %#v", calls)
	}
	if usage.PromptTokens != 50 || usage.CompletionTokens != 20 || usage.CacheHitTokens != 30 || usage.ReasoningTokens != 5 {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestChatStreamIncompleteAndFailed(t *testing.T) {
	t.Run("incomplete", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n")
		}))
		defer server.Close()
		client := New("sk-test", server.URL, "gpt-5.4")
		tokens, errs := client.ChatStream(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, nil)
		finish := ""
		for tok := range tokens {
			if tok.FinishReason != "" {
				finish = tok.FinishReason
			}
		}
		if err := <-errs; err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if finish != "length" {
			t.Fatalf("finish = %q, want length", finish)
		}
	})
	t.Run("failed", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"slow down\"}}}\n\n")
		}))
		defer server.Close()
		client := New("sk-test", server.URL, "gpt-5.4")
		tokens, errs := client.ChatStream(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, nil)
		for range tokens {
		}
		err := <-errs
		if err == nil || !strings.Contains(err.Error(), "429") {
			t.Fatalf("err = %v, want 429 error", err)
		}
	})
	t.Run("top-level sse error maps status code", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"error\",\"code\":\"rate_limit_exceeded\",\"message\":\"too many requests\"}\n\n")
		}))
		defer server.Close()
		client := New("sk-test", server.URL, "gpt-5.4")
		tokens, errs := client.ChatStream(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, nil)
		for range tokens {
		}
		err := <-errs
		if err == nil || !strings.Contains(err.Error(), "429") {
			t.Fatalf("err = %v, want 429 error", err)
		}
	})
	t.Run("output_text.done fallback without deltas", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.done\",\"text\":\"done only\"}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
		}))
		defer server.Close()
		client := New("sk-test", server.URL, "gpt-5.4")
		tokens, errs := client.ChatStream(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, nil)
		var text string
		for tok := range tokens {
			text += tok.Content
		}
		if err := <-errs; err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if text != "done only" {
			t.Fatalf("text = %q, want done only", text)
		}
	})
}

func TestVisionInputPartsAndStripping(t *testing.T) {
	imgPath := filepath.Join(t.TempDir(), "dot.png")
	// Minimal PNG header bytes.
	if err := os.WriteFile(imgPath, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, 0o600); err != nil {
		t.Fatal(err)
	}
	msg := types.Message{Role: "user", Content: "describe", Images: []types.MessageImage{{Path: imgPath, MIME: "image/png"}}}

	c := New("", "https://api.openai.com/v1", "gpt-5.4")
	c.SetVision(false)
	_, input := c.toInput([]types.Message{msg})
	if content, ok := input[0].(map[string]any)["content"].(string); !ok || content != "describe" {
		t.Fatalf("non-vision content = %#v", input[0])
	}

	c.SetVision(true)
	_, input = c.toInput([]types.Message{msg})
	parts, ok := input[0].(map[string]any)["content"].([]map[string]any)
	if !ok || len(parts) != 2 || parts[0]["type"] != "input_text" || parts[1]["type"] != "input_image" {
		t.Fatalf("vision parts = %#v", input[0])
	}
	if !strings.HasPrefix(parts[1]["image_url"].(string), "data:image/png;base64,") {
		t.Fatalf("image_url = %v", parts[1]["image_url"])
	}
}

func TestCompactEndpointRoundTrip(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode compact request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{
			"id": "resp_cmp_1",
			"object": "response.compaction",
			"output": [
				{"id": "msg_1", "type": "message", "role": "user", "content": [{"type": "input_text", "text": "build app"}]},
				{"id": "cmp_1", "type": "compaction", "encrypted_content": "gAAAAABencrypted_payload"}
			],
			"usage": {"input_tokens": 500, "output_tokens": 120, "total_tokens": 620}
		}`)
	}))
	defer server.Close()

	client := New("sk-test", server.URL, "gpt-5.4")
	blob, usage, err := client.Compact(context.Background(), []types.Message{
		{Role: "system", Content: "rules"},
		{Role: "user", Content: "build app"},
		{Role: "assistant", Content: "working on it"},
	})
	if err != nil {
		t.Fatalf("Compact error: %v", err)
	}
	if gotPath != "/v1/responses/compact" || gotBody["instructions"] != "rules" {
		t.Fatalf("path=%q body=%#v", gotPath, gotBody)
	}
	if blob != "gAAAAABencrypted_payload" {
		t.Fatalf("blob = %q", blob)
	}
	if usage.PromptTokens != 500 || usage.CompletionTokens != 120 {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestCompactEndpointURLJoining(t *testing.T) {
	for _, tc := range []struct{ base, want string }{
		{"https://api.openai.com/v1", "https://api.openai.com/v1/responses/compact"},
		{"https://api.deepseek.com", "https://api.deepseek.com/v1/responses/compact"},
		{"https://gateway.example.com/v2/responses", "https://gateway.example.com/v2/responses/compact"},
		{"https://gateway.example.com/v2/responses/", "https://gateway.example.com/v2/responses/compact"},
		{"https://gateway.example.com/v2/responses/compact", "https://gateway.example.com/v2/responses/compact"},
	} {
		c := New("", tc.base, "gpt-5.4")
		if got := c.compactEndpoint(); got != tc.want {
			t.Errorf("compactEndpoint(%q) = %q, want %q", tc.base, got, tc.want)
		}
	}
}
