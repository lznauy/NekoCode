package anthropic

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/provider/reasoning"
	"nekocode/provider/types"
)

func TestUnauthenticatedEndpointOmitsCredentials(t *testing.T) {
	headers := New("", "", "test-model").headers()
	for _, name := range []string{"Authorization", "x-api-key"} {
		if _, exists := headers[name]; exists {
			t.Fatalf("empty API key produced %s", name)
		}
	}
	if headers["anthropic-version"] == "" {
		t.Fatal("protocol version header missing")
	}
	headers = New("secret", "", "test-model").headers()
	if headers["Authorization"] != "Bearer secret" || headers["x-api-key"] != "secret" {
		t.Fatal("configured authentication changed")
	}
}

func TestToMessagesConsolidatesSystemContext(t *testing.T) {
	c := New("", "", "test")
	got, system := c.toMessages([]types.Message{
		{Role: "system", Content: "stable"},
		{Role: "user", Content: "request"},
		{Role: "system", Content: "runtime", Source: types.MessageSourceVolatileTail},
		{Role: "assistant", Content: "answer"},
		{Role: "system", Content: "current hint", Source: types.MessageSourceVolatileTail},
	}, types.ReasoningSettings{})
	if system != "stable" {
		t.Fatalf("volatile tail was hoisted into system context: %q", system)
	}
	if len(got) != 4 || got[0].Role != "user" || got[1].Role != "user" || got[2].Role != "assistant" || got[3].Role != "user" {
		t.Fatalf("volatile tail position changed: %+v", got)
	}
}

func TestNormalizeUsageIncludesCacheReadAndCreationTokens(t *testing.T) {
	created, read := 50, 14_500
	got := normalizeUsage(wireUsage{
		InputTokens: 25, OutputTokens: 12,
		CacheCreationInputTokens: &created, CacheReadInputTokens: &read,
	})
	if !got.CacheUsageReported || got.PromptTokens != 14_575 || got.CacheHitTokens != 14_500 || got.CacheMissTokens != 75 || got.CompletionTokens != 12 {
		t.Fatalf("normalized usage = %+v", got)
	}
}

func TestNormalizeUsagePreservesMissingCacheDetails(t *testing.T) {
	var usage wireUsage
	if err := json.Unmarshal([]byte(`{"input_tokens":100,"output_tokens":12}`), &usage); err != nil {
		t.Fatal(err)
	}
	got := normalizeUsage(usage)
	if got.CacheUsageReported || got.CacheHitTokens != 0 || got.CacheMissTokens != 0 {
		t.Fatalf("missing cache fields were treated as reported: %+v", got)
	}
}

func TestBuildRequestUsesProviderDefaultTemperatureUnlessConfigured(t *testing.T) {
	c := New("", "", "test-model")
	data, err := json.Marshal(c.buildRequest(nil, nil, false))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"temperature"`) {
		t.Fatalf("default request forced temperature: %s", data)
	}
	c.Temperature = 0.7
	data, err = json.Marshal(c.buildRequest(nil, nil, false))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"temperature":0.7`) {
		t.Fatalf("configured temperature missing: %s", data)
	}
}

func TestBuildRequestIncludesConfiguredReasoningEffort(t *testing.T) {
	c := New("", "", "test-model")
	c.SetReasoningSettings(types.ReasoningSettings{Requested: "medium", Effort: "medium", ThinkingMode: "adaptive"})
	data, err := json.Marshal(c.buildRequest(nil, nil, false))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"output_config":{"effort":"medium"}`) {
		t.Fatalf("configured effort missing: %s", data)
	}
	if !strings.Contains(string(data), `"thinking":{"type":"adaptive"}`) {
		t.Fatalf("configured effort did not enable adaptive thinking: %s", data)
	}
}

func TestBuildRequestUsesModelThinkingMode(t *testing.T) {
	c := New("", "", "deepseek-v4-flash")
	c.SetReasoningSettings(types.ReasoningSettings{Effort: "high", ThinkingMode: "enabled"})
	data, err := json.Marshal(c.buildRequest(nil, nil, false))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"thinking":{"type":"enabled"}`) {
		t.Fatalf("model thinking mode missing: %s", data)
	}
}

func TestToMessagesReplaysOnlySignedReasoning(t *testing.T) {
	c := New("", "", "test")
	settings := types.ReasoningSettings{Replay: reasoning.ReplaySigned}
	got, _ := c.toMessages([]types.Message{
		{Role: "assistant", Content: "plain", ReasoningContent: "unsigned"},
		{Role: "assistant", ReasoningContent: "signed", ReasoningSignature: "sig", ToolCalls: []types.ToolCall{{
			ID: "call-1", Function: types.FunctionCall{Name: "read", Arguments: `{}`},
		}}},
	}, settings)
	if _, structured := got[0].Content.([]contentBlock); structured {
		t.Fatal("plain assistant reasoning must not become a thinking block")
	}
	blocks, ok := got[1].Content.([]contentBlock)
	if !ok || len(blocks) != 2 || blocks[0].Type != "thinking" || blocks[0].Thinking == nil || *blocks[0].Thinking != "signed" || blocks[0].Signature != "sig" {
		t.Fatalf("signed thinking was not replayed before tool_use: %+v", got[1])
	}
}

func TestToMessagesPreservesSignatureOnlyThinkingBlock(t *testing.T) {
	c := New("", "", "test")
	got, _ := c.toMessages([]types.Message{{
		Role: "assistant", ReasoningSignature: "sig", ToolCalls: []types.ToolCall{{
			ID: "call-1", Function: types.FunctionCall{Name: "read", Arguments: `{}`},
		}},
	}}, types.ReasoningSettings{Replay: reasoning.ReplaySigned})
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"thinking":""`) || !strings.Contains(string(data), `"signature":"sig"`) {
		t.Fatalf("signature-only thinking block was not preserved: %s", data)
	}
}

func TestToResponsePreservesThinkingSignature(t *testing.T) {
	thinking := "inspect first"
	got := toResponse(&response{Content: []contentBlock{
		{Type: "thinking", Thinking: &thinking, Signature: "sig"},
		{Type: "text", Text: "done"},
	}})
	message := got.Choices[0].Message
	if message.ReasoningContent != "inspect first" || message.ReasoningSignature != "sig" || message.Content != "done" {
		t.Fatalf("response reasoning round trip = %+v", message)
	}
}

func TestBuildRequestDisableOverridesConfiguredEffort(t *testing.T) {
	c := New("", "", "test-model")
	c.SetReasoningSettings(types.ReasoningSettings{Requested: "high", Effort: "high"})
	c.SetDisableThinking(true)
	data, err := json.Marshal(c.buildRequest(nil, nil, false))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"output_config"`) {
		t.Fatalf("disabled reasoning retained output_config: %s", data)
	}
	if strings.Contains(string(data), `"thinking"`) {
		t.Fatalf("model without thinking mode emitted thinking when disabled: %s", data)
	}
}

func TestBuildRequestDisableEmitsDisabledThinkingWhenSupported(t *testing.T) {
	c := New("", "", "deepseek-v4-flash")
	c.SetReasoningSettings(types.ReasoningSettings{Requested: "none", Effort: "none", Disabled: true, ThinkingMode: "enabled"})
	data, err := json.Marshal(c.buildRequest(nil, nil, false))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"output_config"`) {
		t.Fatalf("disabled reasoning retained output_config: %s", data)
	}
	if !strings.Contains(string(data), `"thinking":{"type":"disabled"}`) {
		t.Fatalf("disabled reasoning did not emit thinking disabled: %s", data)
	}
}

func TestBuildRequestEmitsClampedBudgetTokensWhenEnabled(t *testing.T) {
	c := New("", "", "claude-3-7-sonnet")
	c.SetMaxTokens(8192)
	c.SetReasoningSettings(types.ReasoningSettings{Effort: "high", ThinkingMode: "enabled", BudgetTokens: 16384})
	data, err := json.Marshal(c.buildRequest(nil, nil, false))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"thinking":{"type":"enabled","budget_tokens":8191}`) {
		t.Fatalf("expected clamped budget_tokens=8191, got: %s", data)
	}
}

func TestEndpointJoinsBaseURL(t *testing.T) {
	c := New("", "https://api.example.com/anthropic/v1/", "test-model")
	if got := c.endpoint("/messages"); got != "https://api.example.com/anthropic/v1/messages" {
		t.Fatalf("endpoint = %q", got)
	}
}

func TestEndpointAddsMissingVersion(t *testing.T) {
	c := New("", "https://api.longcat.chat/anthropic", "test-model")
	if got := c.endpoint("messages"); got != "https://api.longcat.chat/anthropic/v1/messages" {
		t.Fatalf("endpoint = %q", got)
	}
}

func TestHeadersSupportAnthropicAndBearerAuth(t *testing.T) {
	c := New("test-key", "", "test-model")
	headers := c.headers()
	if headers["x-api-key"] != "test-key" {
		t.Fatalf("x-api-key = %q", headers["x-api-key"])
	}
	if headers["Authorization"] != "Bearer test-key" {
		t.Fatalf("Authorization = %q", headers["Authorization"])
	}
}

func TestToolResultOmitsLocalSkillMetadata(t *testing.T) {
	c := New("", "", "test")
	messages, _ := c.toMessages([]types.Message{{Role: "tool", Content: "instructions", ToolCallID: "skill-call", SkillName: "local-skill", NonExecution: protocol.ToolNonExecution{Schema: 1, ID: "receipt-secret-sentinel"}, ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: "receipt-secret-sentinel"}}}, SkillDelivery: types.SkillDelivery{Schema: 1, Name: "admission-secret-sentinel", Source: "tool", State: types.SkillReady}}}, types.ReasoningSettings{})
	data, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "receipt-secret-sentinel") || strings.Contains(string(data), "tool_evidence") || strings.Contains(string(data), "skill_name") || strings.Contains(string(data), "local-skill") || strings.Contains(string(data), "skill_delivery") || strings.Contains(string(data), "admission-secret-sentinel") {
		t.Fatalf("wire result leaked local skill metadata: %s", data)
	}
	if !strings.Contains(string(data), "instructions") {
		t.Fatal("wire result lost delivered instructions")
	}
}

func TestToolResultWireMarksOnlyErrors(t *testing.T) {
	client := New("", "", "test")
	for _, failed := range []bool{true, false} {
		messages, _ := client.toMessages([]types.Message{{Role: "tool", ToolCallID: "r", Content: "diagnostic", IsError: failed}}, types.ReasoningSettings{})
		wire, err := json.Marshal(messages)
		if err != nil || strings.Contains(string(wire), `"is_error":true`) != failed {
			t.Fatalf("failed=%t wire=%s err=%v", failed, wire, err)
		}
	}
}

func TestStreamContentBlocks(t *testing.T) {
	const startTool = `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"read","input":{}}}`
	const endBlock = `{"type":"content_block_stop","index":0}`
	const endMessage = `{"type":"message_stop"}`
	for _, tc := range []struct {
		name       string
		events     []string
		wantText   string
		incomplete bool
	}{
		{"text from start and delta", []string{
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Hello"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" world"}}`, endBlock, endMessage}, "Hello world", false},
		{"open text at message stop", []string{
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Partial"}}`, endMessage}, "", true},
		{"open text at done marker", []string{
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Partial"}}`, "[DONE]"}, "", true},
		{"arguments for unopened index", []string{startTool,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{}"}}`, endBlock, endMessage}, "", true},
		{"arguments after tool closes", []string{startTool, endBlock,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`, endMessage}, "", true},
		{"object argument fragment", []string{startTool,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":{"path":"sample.txt"}}}`, endBlock, endMessage}, "", true},
		{"null argument fragment", []string{startTool,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":null}}`, endBlock, endMessage}, "", true},
		{"text inside thinking", []string{
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hidden"}}`, endBlock, endMessage}, "", true},
		{"tool after end turn", []string{
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, startTool, endBlock, endMessage}, "", true},
		{"usage after end turn", []string{
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
			`{"type":"message_delta","usage":{"output_tokens":7}}`, endMessage}, "", false},
		{"empty tool arguments", []string{startTool, endBlock, endMessage}, "", false},
		{"reused closed index", []string{startTool, endBlock, startTool, endBlock, endMessage}, "", true},
		{"duplicate close", []string{startTool, endBlock, endBlock, endMessage}, "", true},
		{"unmatched close", []string{endBlock, endMessage}, "", true},
		{"partial batch", []string{startTool, endBlock,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"b","name":"glob","input":{}}}`, endMessage}, "", true},
		{"open tool at done marker", []string{startTool, "[DONE]"}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for _, event := range tc.events {
					_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
				}
			}))
			defer server.Close()
			tokens, errs := New("", server.URL, "test").ChatStream(t.Context(), nil, nil)
			var text, args string
			var usage int
			for token := range tokens {
				text += token.Content
				if token.Usage != nil {
					usage = token.Usage.CompletionTokens
				}
				if token.ToolCallDelta != nil {
					args += token.ToolCallDelta.Arguments
				}
			}
			err := <-errs
			if tc.name == "usage after end turn" && usage != 7 {
				t.Fatalf("completion usage = %d", usage)
			}
			if tc.name == "text inside thinking" && text != "" {
				t.Fatalf("wrong-block text streamed: %q", text)
			}
			if tc.name == "tool after end turn" && args != "" {
				t.Fatalf("late arguments streamed: %q", args)
			}
			if tc.incomplete {
				if !errors.Is(err, protocol.ErrIncompleteResponse) {
					t.Fatalf("expected incomplete response, got %v", err)
				}
			} else if err != nil || text != tc.wantText || (tc.events[0] == startTool && args != "{}") {
				t.Fatalf("text=%q args=%q err=%v", text, args, err)
			}
		})
	}
}

func TestNonStreamingOrderedReplay(t *testing.T) {
	const raw = `{"content":[{"type":"text","text":"before"},{"type":"redacted_thinking","data":"opaque"},{"type":"thinking","thinking":"sample","signature":"sig"},{"type":"text","text":"after"},{"type":"tool_use","id":"r","name":"read","input":{}}]}`
	var original response
	if err := json.Unmarshal([]byte(raw), &original); err != nil {
		t.Fatal(err)
	}
	msg := toResponse(&original).Choices[0].Message
	got, _ := New("", "", "local").toMessages([]types.Message{msg}, types.ReasoningSettings{Replay: reasoning.ReplaySigned})
	wire, err := json.Marshal(got[0].Content)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(original.Content)
	if err != nil {
		t.Fatal(err)
	}
	if string(wire) != string(want) {
		t.Fatalf("replay=%s want=%s", wire, want)
	}
}

func TestStreamReplayUsesArrivalOrderAndInitialContent(t *testing.T) {
	var last types.StreamToken
	state := streamState{
		blocks: make(map[int]*activeBlock),
		send:   func(token types.StreamToken) error { last = token; return nil },
	}
	for _, event := range []string{
		`{"type":"content_block_start","index":4,"content_block":{"type":"thinking","thinking":"start"}}`,
		`{"type":"content_block_delta","index":4,"delta":{"type":"thinking_delta","thinking":" end"}}`,
		`{"type":"content_block_delta","index":4,"delta":{"type":"signature_delta","signature":"sig"}}`,
		`{"type":"content_block_stop","index":4}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"猫"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"!"}}`,
		`{"type":"content_block_stop","index":0}`,
	} {
		if err := state.event(event); err != nil {
			t.Fatalf("%s: %v", event, err)
		}
	}
	if err := state.finish(); err != nil {
		t.Fatal(err)
	}
	if got := last.SignedThinking; len(got) != 1 || got[0].Text != "start end" || got[0].Signature != "sig" {
		t.Fatalf("signed thinking = %+v", got)
	}
	if got := last.ReplayBlocks; len(got) != 2 || got[0].Type != "thinking" || got[1].Type != "text" || got[1].TextBytes != len("猫!") {
		t.Fatalf("replay blocks = %+v", got)
	}
}
