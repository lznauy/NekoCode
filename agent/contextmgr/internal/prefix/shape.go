package prefix

import (
	"crypto/sha256"
	"encoding/json"
	"slices"

	"nekocode/provider/types"
)

type Shape struct {
	skills        [32]byte
	skillMessages int
	skillsKnown   bool
	system        [32]byte
	tools         [32]byte
	history       [][32]byte
	historyDigest [32]byte
	historyCount  int
}

func BuildShape(messages []types.Message, systemEnd, historyEnd int, tools []byte) Shape {
	return BuildShapeForReplay(messages, systemEnd, historyEnd, tools, false)
}

// BuildShapeForReplay computes the cache-relevant request fingerprint. When
// ignoreTurnReasoning is true (used under ReplayToolCalls), turn-scoped
// reasoning_content is excluded from the per-message history digest so
// dropping earlier turns' reasoning on the next user turn does not falsely
// attribute an append-only turn transition as a history rewrite.
func BuildShapeForReplay(messages []types.Message, systemEnd, historyEnd int, tools []byte, ignoreTurnReasoning bool) Shape {
	if tools == nil {
		tools = []byte("[]")
	}
	// Volatile workflow/reference messages count toward skill delivery, while
	// only the persisted history participates in the append-only check.
	skills, count := skillDeliveryDigest(messages[systemEnd:])
	history := digestMessages(messages[systemEnd:historyEnd], ignoreTurnReasoning)
	return Shape{
		skills: skills, skillMessages: count, skillsKnown: true,
		system:        digestJSON(canonicalMessages(messages[:systemEnd], false)),
		tools:         sha256.Sum256(tools),
		history:       history,
		historyDigest: historyDigestOf(history),
		historyCount:  len(history),
	}
}

func changedPrefixParts(previous, current Shape) []string {
	var parts []string
	if previous.skillsKnown && current.skillsKnown && previous.skills != current.skills {
		parts = append(parts, "skills")
	}
	if previous.system != current.system {
		parts = append(parts, "system")
	}
	if previous.tools != current.tools {
		parts = append(parts, "tools")
	}
	if !historyIsAppendOnly(previous, current) {
		parts = append(parts, "history")
	}
	return parts
}

func historyIsAppendOnly(previous, current Shape) bool {
	if len(previous.history) > 0 {
		return len(previous.history) <= len(current.history) && slices.Equal(previous.history, current.history[:len(previous.history)])
	}
	if previous.historyCount > 0 {
		return len(current.history) >= previous.historyCount &&
			historyDigestOf(current.history[:previous.historyCount]) == previous.historyDigest
	}
	return true
}

func historyDigestOf(digests [][32]byte) [32]byte {
	joined := make([]byte, 0, len(digests)*32)
	for _, h := range digests {
		joined = append(joined, h[:]...)
	}
	return sha256.Sum256(joined)
}

func digestMessages(messages []types.Message, ignoreTurnReasoning bool) [][32]byte {
	digests := make([][32]byte, len(messages))
	for i, message := range messages {
		digests[i] = digestJSON(prefixMessage(message, ignoreTurnReasoning))
	}
	return digests
}

func canonicalMessages(messages []types.Message, ignoreTurnReasoning bool) []types.Message {
	out := make([]types.Message, len(messages))
	for i, message := range messages {
		out[i] = prefixMessage(message, ignoreTurnReasoning)
	}
	return out
}

// Select fields that can affect provider input. Local recovery metadata and
// skill delivery have independent lifecycles and must not imply a rewrite.
func prefixMessage(m types.Message, ignoreTurnReasoning bool) types.Message {
	reasoningContent := m.ReasoningContent
	if ignoreTurnReasoning {
		reasoningContent = ""
	}
	return types.Message{
		Role: m.Role, Content: m.Content, Name: m.Name,
		ReasoningContent: reasoningContent, ReplayBlocks: m.ReplayBlocks, SignedThinking: m.SignedThinking, ReasoningSignature: m.ReasoningSignature,
		ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID, IsError: m.IsError,
		Images: m.Images,
	}
}

func digestJSON(value any) [32]byte {
	data, _ := json.Marshal(value)
	return sha256.Sum256(data)
}
