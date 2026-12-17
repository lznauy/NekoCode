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
