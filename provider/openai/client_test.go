package openai

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/internal/config"
	"nekocode/protocol"
	"nekocode/provider/reasoning"
	"nekocode/provider/types"
)

func TestRequestBudgetAfterSwitchFromAnthropic(t *testing.T) {
	model := config.ModelConfig{Model: "claude-sonnet-4-6", Protocol: "anthropic"}
	native, ok := config.ResolveReasoning(model)
	if !ok {
		t.Fatal("invalid Anthropic model configuration")
	}
	mgr := contextmgr.New(contextmgr.Config{ContextWindow: 8192, Reasoning: native})
	signature := strings.Repeat("s", 40000)
	mgr.AddAssistant(types.Message{
		Content: "ok", ReasoningContent: "visible", ReasoningSignature: signature,
		SignedThinking: []types.SignedThinkingBlock{{Text: "visible", Signature: signature}},
		ReplayBlocks:   []types.ReplayBlock{{Type: "redacted_thinking", Data: strings.Repeat("A", 40000)}, {Type: "thinking"}, {Type: "text", TextBytes: 2}},
	})
	request := contextmgr.ModelRequest{HandoffOnly: true, OutputTokens: 256}
	if _, err := mgr.PrepareRequest(t.Context(), request); err == nil {
		t.Fatal("native Anthropic request omitted signed blocks from its budget")
	}
	for _, protocol := range []string{"openai", ""} {
		model.Protocol = protocol
		gateway, ok := config.ResolveReasoning(model)
		if !ok {
			t.Fatal("invalid gateway configuration")
		}
		mgr.ConfigureModel(contextmgr.ModelContext{Window: 8192, Reasoning: gateway})
		messages, err := mgr.PrepareRequest(t.Context(), request)
		if err != nil {
			t.Fatalf("protocol %q: %v", protocol, err)
		}
		wire := New("", "", model.Model).toAPIMessages(messages, gateway)
		last := wire[len(wire)-1]
		if last.Content != "ok" || last.ReasoningContent == nil || *last.ReasoningContent != "visible" {
			t.Fatalf("unexpected assistant message on gateway: %+v", last)
		}
	}
	mgr.ConfigureModel(contextmgr.ModelContext{Window: 8192, Reasoning: native})
	if _, err := mgr.PrepareRequest(t.Context(), request); err == nil {
		t.Fatal("switching back lost the original Anthropic blocks")
	}
}

func TestUnauthenticatedEndpointOmitsAuthorization(t *testing.T) {
	if _, exists := New("", "", "test-model").headers()["Authorization"]; exists {
		t.Fatal("empty API key produced an authentication header")
	}
	if got := New("secret", "", "test-model").headers()["Authorization"]; got != "Bearer secret" {
		t.Fatalf("configured authentication changed: %q", got)
	}
}

func TestBuildBodyOmitsInternalToolErrorFlag(t *testing.T) {
	c := New("", "", "test-model")
	body := c.buildBody([]types.Message{
		{Role: "tool", Content: "command failed", ToolCallID: "tc1", IsError: true, SkillName: "local-skill", NonExecution: protocol.ToolNonExecution{Schema: 1, ID: "receipt-secret-sentinel"}, ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: "receipt-secret-sentinel"}}}, SkillDelivery: types.SkillDelivery{Schema: 1, Name: "admission-secret-sentinel", Source: "tool", State: types.SkillReady}},
	}, nil, false)
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if strings.Contains(s, "receipt-secret-sentinel") || strings.Contains(s, "tool_evidence") || strings.Contains(s, "is_error") || strings.Contains(s, "skill_name") || strings.Contains(s, "skill_delivery") || strings.Contains(s, "admission-secret-sentinel") {
		t.Fatalf("request body leaks internal tool metadata: %s", s)
	}
	if !strings.Contains(s, `"tool_call_id":"tc1"`) {
		t.Fatalf("request body missing tool_call_id: %s", s)
	}
}

func TestBuildBodyUsesProviderDefaultTemperatureUnlessConfigured(t *testing.T) {
	c := New("", "", "test-model")
	body := c.buildBody(nil, nil, false)
	if _, exists := body["temperature"]; exists {
		t.Fatalf("default request forced temperature: %+v", body)
	}
	c.Temperature = 0.3
	if got := c.buildBody(nil, nil, false)["temperature"]; got != 0.3 {
		t.Fatalf("configured temperature = %#v, want 0.3", got)
	}
}

func TestBuildBodyIncludesConfiguredReasoningEffort(t *testing.T) {
	c := New("", "", "test-model")
	c.SetReasoningSettings(types.ReasoningSettings{Requested: "high", Effort: "high", ThinkingMode: "enabled"})
	body := c.buildBody(nil, nil, false)
	if got := body["reasoning_effort"]; got != "high" {
		t.Fatalf("reasoning_effort = %#v, want high", got)
	}
	if got := body["thinking"]; got == nil {
		t.Fatal("configured reasoning effort did not enable thinking")
	}
}

func TestBuildBodyDoesNotGuessThinkingModeFromProtocol(t *testing.T) {
	c := New("", "", "gpt-5")
	c.SetReasoningSettings(types.ReasoningSettings{Requested: "high", Effort: "high"})
	body := c.buildBody(nil, nil, false)
	if body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %#v", body["reasoning_effort"])
	}
	if _, ok := body["thinking"]; ok {
		t.Fatalf("model without a thinking toggle emitted one: %+v", body)
	}
}

func TestBuildBodyLeavesAutoReasoningToProvider(t *testing.T) {
	body := New("", "", "test-model").buildBody(nil, nil, false)
	if _, ok := body["reasoning_effort"]; ok {
		t.Fatalf("auto reasoning emitted reasoning_effort: %+v", body)
	}
	if _, ok := body["thinking"]; ok {
		t.Fatalf("auto reasoning emitted thinking override: %+v", body)
	}
}

func TestBuildBodyUsesDeepSeekThinkingToolContract(t *testing.T) {
	c := New("", "", "deepseek-v4-flash")
	c.SetReasoningSettings(types.ReasoningSettings{
		Effort: "high", ThinkingMode: "enabled", Replay: reasoning.ReplayToolCalls,
	})
	body := c.buildBody([]types.Message{{
		Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call-1"}},
	}}, []types.ToolDef{{Type: "function"}}, false)
	if _, exists := body["tool_choice"]; exists {
		t.Fatalf("DeepSeek thinking request emitted unsupported tool_choice: %+v", body)
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"content":""`) {
		t.Fatalf("tool-call assistant content must be non-null: %s", data)
	}
}

// Volatile layers must keep their tail positions: the provider's prefix
// cache matches byte-for-byte from the front, so hoisting a per-turn hint
// ahead of the history would cold-start the cache on every turn.
func TestToAPIMessagesPreservesOrderAndPositions(t *testing.T) {
	c := New("", "", "test")
	got := c.toAPIMessages([]types.Message{
		{Role: "system", Content: "stable"},
		{Role: "user", Content: "request"},
		{Role: "system", Content: "runtime"},
		{Role: "assistant", Content: "answer"},
		{Role: "system", Content: "current hint"},
	}, types.ReasoningSettings{})
	if len(got) != 5 {
		t.Fatalf("messages = %d, want all 5 in original order: %+v", len(got), got)
	}
	want := []struct{ role, content string }{
		{"system", "stable"},
		{"user", "request"},
		{"system", "runtime"},
		{"assistant", "answer"},
		{"system", "current hint"},
	}
	for i, w := range want {
		if got[i].Role != w.role || got[i].Content != w.content {
			t.Fatalf("message %d = %+v, want %s %q", i, got[i], w.role, w.content)
		}
	}
}

func TestToAPIMessagesReplaysOnlyRequiredReasoning(t *testing.T) {
	c := New("", "", "test")
	settings := types.ReasoningSettings{Replay: reasoning.ReplayToolCalls}
	got := c.toAPIMessages([]types.Message{
		{Role: "assistant", Content: "answer", ReasoningContent: "private reasoning"},
		{Role: "assistant", ReasoningContent: "tool reasoning", ToolCalls: []types.ToolCall{{ID: "call-1"}}},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call-2"}}},
	}, settings)
	if got[0].ReasoningContent != nil {
		t.Fatal("plain assistant reasoning must stay out of the provider request")
	}
	if got[1].ReasoningContent == nil || *got[1].ReasoningContent != "tool reasoning" {
		t.Fatalf("tool-call reasoning was not replayed: %+v", got[1])
	}
	if got[2].ReasoningContent == nil || *got[2].ReasoningContent != "" {
		t.Fatalf("required empty reasoning_content field missing: %+v", got[2])
	}

	got = c.toAPIMessages([]types.Message{{
		Role: "assistant", ReasoningContent: "provider reasoning", ToolCalls: []types.ToolCall{{ID: "call-1"}},
	}}, types.ReasoningSettings{})
	if got[0].ReasoningContent != nil {
		t.Fatal("providers without a replay contract must not receive reasoning_content")
	}
}

func TestEndpointJoinsBaseURL(t *testing.T) {
	c := New("", "https://api.example.com/openai/v1/", "test-model")
	if got := c.endpoint("/chat/completions"); got != "https://api.example.com/openai/v1/chat/completions" {
		t.Fatalf("endpoint = %q", got)
	}
}

func TestEndpointAddsMissingVersion(t *testing.T) {
	c := New("", "https://api.longcat.chat/openai", "test-model")
	if got := c.endpoint("chat/completions"); got != "https://api.longcat.chat/openai/v1/chat/completions" {
		t.Fatalf("endpoint = %q", got)
	}
}

// Compaction runs GLM with thinking disabled; the request must actually
// carry the switch, or the 2000-token summary budget is burned on reasoning
// and the summarizer returns empty (the "no response" compaction failures).
func TestBuildBodyDisablesThinkingWhenModelDeclaresIt(t *testing.T) {
	c := New("", "", "glm-5.3")
	c.SetReasoningSettings(types.ReasoningSettings{Disabled: true, ThinkingMode: "enabled"})
	data, err := json.Marshal(c.buildBody(nil, nil, false))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"thinking":{"type":"disabled"}`) {
		t.Fatalf("disabled thinking switch missing for GLM: %s", data)
	}
}

func TestCompletionOptionsForNativeAndCompatibleEndpoints(t *testing.T) {
	for _, tc := range []struct {
		endpoint string
		native   bool
	}{
		{"https://API.OPENAI.COM/v1", true},
		{"https://api.openai.com:443/v1/chat/completions", true},
		{"https://example.org/openai/v1", false},
		{"https://api.openai.com.example.org/v1", false},
	} {
		for _, stream := range []bool{false, true} {
			client := New("", tc.endpoint, "o4-mini")
			client.SetMaxTokens(512)
			body := client.buildBody(nil, nil, stream)
			limit, legacy := body["max_completion_tokens"], body["max_tokens"]
			if tc.native && (limit != 512 || legacy != nil) || !tc.native && (legacy != 512 || limit != nil) {
				t.Errorf("%s: completion limit = %v, legacy limit = %v", tc.endpoint, limit, legacy)
			}
			options, ok := body["stream_options"].(map[string]bool)
			if ok != (tc.native && stream) || ok && !options["include_usage"] {
				t.Errorf("%s, stream=%t: stream_options = %v", tc.endpoint, stream, body["stream_options"])
			}
		}
	}
}

func TestOpenAIReasoningAliasFieldInStreamAndChat(t *testing.T) {
	// Stream delta with "reasoning" instead of "reasoning_content" (OpenRouter / LiteLLM style).
	var state streamState
	ch := make(chan types.StreamToken, 2)
	if err := state.consume(t.Context(), `{"choices":[{"index":0,"delta":{"reasoning":"step-by-step","content":"done"}}]}`, ch); err != nil {
		t.Fatal(err)
	}
	tok := <-ch
	if tok.ReasoningContent != "step-by-step" || tok.Content != "done" {
		t.Fatalf("stream reasoning fallback failed: %+v", tok)
	}

	// Non-streaming Chat response with "reasoning" field.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","reasoning":"chain of thought","content":"answer"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	resp, err := New("", srv.URL, "test").Chat(t.Context(), []types.Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Choices) != 1 || resp.Choices[0].Message.ReasoningContent != "chain of thought" || resp.Choices[0].Message.Content != "answer" {
		t.Fatalf("chat reasoning fallback failed: %+v", resp.Choices)
	}
}

func TestBuildBodyUsesEnableThinkingForQwen(t *testing.T) {
	c := New("", "", "qwen3-coder")
	c.SetReasoningSettings(types.ReasoningSettings{Requested: "none", Effort: "none", Disabled: true, ThinkingMode: "enable_thinking"})
	body := c.buildBody(nil, nil, false)
	if body["enable_thinking"] != false {
		t.Fatalf("disabled qwen did not emit enable_thinking=false: %+v", body)
	}
	if _, exists := body["thinking"]; exists {
		t.Fatalf("qwen emitted thinking block instead of enable_thinking: %+v", body)
	}
	if _, exists := body["reasoning_effort"]; exists {
		t.Fatalf("qwen disabled emitted reasoning_effort: %+v", body)
	}

	c.SetReasoningSettings(types.ReasoningSettings{Requested: "high", Effort: "high", ThinkingMode: "enable_thinking"})
	body = c.buildBody(nil, nil, false)
	if body["enable_thinking"] != true || body["reasoning_effort"] != "high" {
		t.Fatalf("enabled qwen body = %+v", body)
	}
}
