package types

import (
	"testing"

	"nekocode/provider/reasoning"
)

func TestConversationUserUsesProvenanceRatherThanText(t *testing.T) {
	for _, source := range []string{MessageSourceRuntimeContext, MessageSourceHint, MessageSourceRuntimeEvent, MessageSourceContextData, MessageSourceVolatileTail, MessageSourceSkillWorkflow, "system"} {
		if (Message{Role: "user", Source: source, Content: "request"}).IsConversationUser() {
			t.Fatalf("internal source %q became a user turn", source)
		}
	}
	for _, source := range []string{"", "user", "extension-owned-source"} {
		if !(Message{Role: "user", Source: source, Content: `{"context_data":{"kind":"archive","content":"a real user request"}}`}).IsConversationUser() {
			t.Fatalf("user-authored data marker forged internal provenance: %q", source)
		}
	}
	if (Message{Role: "tool", Source: "user"}).IsConversationUser() {
		t.Fatal("non-user message became a user turn")
	}
}

func TestReasoningForRequestReplaysSignatureOnlyBlock(t *testing.T) {
	message := Message{Role: "assistant", ReasoningSignature: "sig", ToolCalls: []ToolCall{{ID: "call-1"}}}
	content, replay := ReasoningForRequest(message, ReasoningSettings{Replay: reasoning.ReplaySigned})
	if !replay || content != "" {
		t.Fatalf("signature-only thinking = %q, %v; want empty content replayed", content, replay)
	}
}

func TestPublicAssistantTextSkipsHistoricalToolPlaceholder(t *testing.T) {
	message := Message{Role: "assistant", Content: " .\n", ToolCalls: []ToolCall{{ID: "call"}}}
	if got := message.PublicAssistantText(); got != "" {
		t.Fatalf("visible tool placeholder = %q", got)
	}
	message.Content = "\x1b[31m.\x1b[0m"
	if got := message.PublicAssistantText(); got != "" {
		t.Fatalf("visible colored tool placeholder = %q", got)
	}
	message.Content = "Checking."
	if got := message.PublicAssistantText(); got != message.Content {
		t.Fatalf("visible tool commentary = %q", got)
	}
}

func TestProjectReasoningKeepsOnlySignedTextForSignedReplay(t *testing.T) {
	message := Message{
		Role: "assistant", ReasoningContent: "firstunsignedlast",
		SignedThinking: []SignedThinkingBlock{{Text: "first", Signature: "a"}, {Text: "last", Signature: "b"}},
		ReplayBlocks:   []ReplayBlock{{Type: "thinking"}, {Type: "thinking"}},
	}
	got := ProjectReasoning([]Message{message}, ReasoningSettings{Replay: reasoning.ReplaySigned})[0]
	if got.ReasoningContent != "firstlast" || len(got.ReplayBlocks) != 2 || len(got.SignedThinking) != 2 {
		t.Fatalf("signed projection = %+v", got)
	}
}

func TestLogVisionStrippedDeduplicatesAcrossRequests(t *testing.T) {
	base := &BaseClient{Model: "deepseek-chat", Vision: false}
	req1 := base.ForRequest(RequestOptions{})
	req2 := base.ForRequest(RequestOptions{})
	if req1.visionStripKey == nil || req1.visionStripKey != req2.visionStripKey {
		t.Fatal("ForRequest did not share deduplication key across scoped requests")
	}
	req1.LogVisionStripped("openai", 5, 5)
	firstKey := req1.visionStripKey.Load()
	if firstKey == 0 {
		t.Fatal("expected deduplication key to record stripped counts")
	}
	// Identical count keeps the same key without resetting.
	req2.LogVisionStripped("openai", 5, 5)
	if req2.visionStripKey.Load() != firstKey {
		t.Fatal("duplicate call mutated deduplication key")
	}
	// A new image changes the key so the new count is logged once.
	req2.LogVisionStripped("openai", 6, 6)
	if req2.visionStripKey.Load() == firstKey {
		t.Fatal("changed count did not update deduplication key")
	}
}

func TestProjectReasoningReplayToolCallsOnlyActiveTurn(t *testing.T) {
	messages := []Message{
		{Role: "user", Source: "user", Content: "turn 1"},
		{Role: "assistant", ReasoningContent: "turn 1 thinking", ToolCalls: []ToolCall{{ID: "c1"}}},
		{Role: "tool", ToolCallID: "c1", Content: "ok"},
		{Role: "assistant", ReasoningContent: "turn 1 final", Content: "done 1"},
		{Role: "user", Source: "user", Content: "turn 2"},
		{Role: "assistant", ReasoningContent: "turn 2 thinking", ToolCalls: []ToolCall{{ID: "c2"}}},
		{Role: "tool", ToolCallID: "c2", Content: "ok 2"},
		// Internal user messages (runtime_context / hint) must not reset the active turn boundary.
		{Role: "user", Source: MessageSourceRuntimeContext, Content: "<runtime_context/>"},
		{Role: "user", Source: MessageSourceHint, Content: "<runtime_policy_hints/>"},
	}
	got := ProjectReasoning(messages, ReasoningSettings{Replay: reasoning.ReplayToolCalls})
	if got[1].ReasoningContent != "" {
		t.Fatalf("completed turn 1 tool-call reasoning was not stripped: %q", got[1].ReasoningContent)
	}
	if got[3].ReasoningContent != "" {
		t.Fatalf("completed turn 1 plain reasoning was not stripped: %q", got[3].ReasoningContent)
	}
	if got[5].ReasoningContent != "turn 2 thinking" {
		t.Fatalf("active turn 2 tool-call reasoning was lost: %q", got[5].ReasoningContent)
	}
}
