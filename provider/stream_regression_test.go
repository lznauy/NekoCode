package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	utilhttp "nekocode/internal/httpx"
	"nekocode/internal/modelretry"
	"nekocode/provider/anthropic"
	"nekocode/provider/openai"
	"nekocode/provider/types"
)

func TestChatStreamReturnsEncodingErrorBeforeSendingRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "missing request body", http.StatusBadRequest)
	}))
	defer server.Close()

	t.Run("anthropic unparseable historical tool arguments", func(t *testing.T) {
		client := anthropic.New("k", server.URL, "model")
		messages := []types.Message{
			{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call", Type: "function", Function: types.FunctionCall{Name: "read", Arguments: "{"}}}},
			{Role: "tool", ToolCallID: "call", Content: "interrupted"},
		}
		tokens, errs := client.ChatStream(t.Context(), messages, nil)
		for range tokens {
		}
		var invalid *json.MarshalerError
		if err := <-errs; !errors.As(err, &invalid) {
			t.Errorf("stream returned %v, want JSON marshaling error", err)
		}
	})
	t.Run("openai unencodable temperature", func(t *testing.T) {
		client := openai.New("k", server.URL, "model")
		client.Temperature = math.NaN()
		tokens, errs := client.ChatStream(t.Context(), []types.Message{{Role: "user", Content: "Hello"}}, nil)
		for range tokens {
		}
		var invalid *json.UnsupportedValueError
		if err := <-errs; !errors.As(err, &invalid) {
			t.Errorf("stream returned %v, want unsupported JSON value", err)
		}
	})
	if n := requests.Load(); n != 0 {
		t.Errorf("sent %d unencodable requests", n)
	}
}

func TestStreamCompletionAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, payload string
		wantErr, retry          bool
		status                  int
		usage                   bool
		content                 string
	}{
		{name: "openai multiline", payload: "{\"choices\":\ndata: [{\"delta\":{\"content\":\"hello\"}}]}\n\ndata: [DONE]", content: "hello"},
		{name: "anthropic multiline", protocol: "anthropic", payload: "{\"type\":\"content_block_delta\",\ndata: \"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\ndata: {\"type\":\"message_stop\"}", content: "hello"},
		{name: "openai error", payload: `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"busy"}}`, wantErr: true, retry: true, status: 429},
		{name: "anthropic error", protocol: "anthropic", payload: `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`, wantErr: true, retry: true, status: 529},
		{name: "openai auth error", payload: `{"error":{"type":"authentication_error","message":"invalid"}}`, wantErr: true, status: 401},
		{name: "openai error with malformed choices", payload: `{"choices":false,"error":{"type":"rate_limit_error"}}`, wantErr: true, retry: true, status: 429},
		{name: "anthropic error with malformed index", protocol: "anthropic", payload: `{"index":false,"error":{"type":"authentication_error"}}`, wantErr: true, status: 401},
		{name: "openai truncated", payload: `{"choices":[{"delta":{"content":"partial"}}]}`, wantErr: true, retry: true},
		{name: "anthropic truncated", protocol: "anthropic", payload: `{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}`, wantErr: true, retry: true},
		{name: "tool truncated", payload: `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call","function":{"name":"x","arguments":"{"}}]}}]}`, wantErr: true, retry: true},
		{name: "openai finish usage", payload: "{\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"completion_tokens\":7}}", usage: true},
		{name: "openai done", payload: "[DONE]"},
		{name: "anthropic stop", protocol: "anthropic", payload: `{"type":"message_stop"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "data: "+tc.payload+"\n\n") }))
			defer s.Close()
			var tokens <-chan types.StreamToken
			var errs <-chan error
			if tc.protocol == "anthropic" {
				tokens, errs = anthropic.New("k", s.URL, "m").ChatStream(context.Background(), nil, nil)
			} else {
				tokens, errs = openai.New("k", s.URL, "m").ChatStream(context.Background(), nil, nil)
			}
			usage := false
			var content string
			for token := range tokens {
				content += token.Content
				if token.Usage != nil && token.Usage.CompletionTokens == 7 {
					usage = true
				}
			}
			err := <-errs
			if (err != nil) != tc.wantErr {
				t.Fatalf("error=%v, wantErr=%v", err, tc.wantErr)
			}
			if tc.wantErr && modelretry.IsRetryable(err) != tc.retry {
				t.Errorf("retryable=%v error=%v", modelretry.IsRetryable(err), err)
			}
			if tc.status != 0 {
				var he *utilhttp.HTTPError
				if !errors.As(err, &he) || he.StatusCode != tc.status {
					t.Errorf("typed error=%v, want status %d", err, tc.status)
				}
			}
			if tc.content != "" && content != tc.content {
				t.Errorf("content = %q, want %q", content, tc.content)
			}
			if tc.usage && !usage {
				t.Error("lost final usage")
			}
		})
	}
}

func TestChatReturnsProviderErrorFromSuccessfulHTTPResponse(t *testing.T) {
	for _, config := range []struct {
		protocol, body string
		status         int
	}{
		{"openai", `{"error":{"code":"rate_limit_exceeded","message":"retry later"}}`, 429},
		{"anthropic", `{"type":"error","error":{"type":"overloaded_error","message":"retry later"}}`, 529},
	} {
		t.Run(config.protocol, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, config.body)
			}))
			defer server.Close()
			client := New(Config{Protocol: config.protocol, BaseURL: server.URL, Model: "example"})
			reply, err := client.Chat(t.Context(), []types.Message{{Role: "user", Content: "Hello"}}, nil)
			var providerErr *utilhttp.HTTPError
			if reply != nil || !errors.As(err, &providerErr) || providerErr.StatusCode != config.status || providerErr.Body != config.body {
				t.Fatalf("chat reply = %+v, error = %v", reply, err)
			}
		})
	}
}

func TestStreamCancellationUnblocksProducer(t *testing.T) {
	for _, protocol := range []string{"openai", "anthropic"} {
		for _, consumeMeta := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/meta=%v", protocol, consumeMeta), func(t *testing.T) {
				s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					payload := `{"choices":[{"delta":{"content":"text"}}]}`
					if protocol == "anthropic" {
						payload = `{"type":"content_block_delta","delta":{"type":"text_delta","text":"text"}}`
					}
					_, _ = io.WriteString(w, "data: "+payload+"\n\n")
				}))
				defer s.Close()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var tokens <-chan types.StreamToken
				var errs <-chan error
				if protocol == "anthropic" {
					tokens, errs = anthropic.New("k", s.URL, "m").ChatStream(ctx, nil, nil)
				} else {
					tokens, errs = openai.New("k", s.URL, "m").ChatStream(ctx, nil, nil)
				}
				if consumeMeta {
					<-tokens
				}
				cancel()
				select {
				case err := <-errs:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("error=%v", err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("producer stranded after cancellation")
				}
				for range tokens {
				}
			})
		}
	}
}

func TestAnthropicToolBlocksAndFinishReason(t *testing.T) {
	events := []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"task_list","input":{}}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"b","name":"read","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"file\"}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":7}}`,
		`{"type":"message_stop"}`,
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, event := range events {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	defer s.Close()
	tokens, errs := anthropic.New("k", s.URL, "m").ChatStream(t.Context(), nil, nil)
	args := map[string]string{}
	var reason string
	var usage int
	for token := range tokens {
		if delta := token.ToolCallDelta; delta != nil {
			args[delta.ID] += delta.Arguments
		}
		if token.FinishReason != "" {
			reason = token.FinishReason
		}
		if token.Usage != nil {
			usage = token.Usage.CompletionTokens
		}
	}
	if err := <-errs; err != nil || args["a"] != "{}" || args["b"] != `{"path":"file"}` || reason != "max_tokens" || usage != 7 {
		t.Fatalf("args=%v reason=%q usage=%d err=%v", args, reason, usage, err)
	}
}
