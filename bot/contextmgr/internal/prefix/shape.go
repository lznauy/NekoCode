package prefix

import (
	"crypto/sha256"
	"encoding/json"
	"slices"

	"nekocode/bot/provider/types"
)

type Shape struct {
	skills        [32]byte
	skillMessages int
	skillsKnown   bool
	system        [32]byte
	tools         [32]byte
	history       [][32]byte
}

func BuildShape(messages []types.Message, systemEnd, historyEnd int, tools []types.ToolDef) Shape {
	// Volatile workflow/reference messages count toward skill delivery, while
	// only the persisted history participates in the append-only check.
	skills, count := skillDeliveryDigest(messages[systemEnd:])
	return Shape{
		skills: skills, skillMessages: count, skillsKnown: true,
		system:  digestJSON(canonicalMessages(messages[:systemEnd])),
		tools:   digestJSON(nonNilTools(tools)),
		history: digestMessages(messages[systemEnd:historyEnd]),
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
	if !historyIsAppendOnly(previous.history, current.history) {
		parts = append(parts, "history")
	}
	return parts
}

func historyIsAppendOnly(previous, current [][32]byte) bool {
	return len(previous) <= len(current) && slices.Equal(previous, current[:len(previous)])
}

func digestMessages(messages []types.Message) [][32]byte {
	digests := make([][32]byte, len(messages))
	for i, message := range messages {
		digests[i] = digestJSON(prefixMessage(message))
	}
	return digests
}

func canonicalMessages(messages []types.Message) []types.Message {
	out := make([]types.Message, len(messages))
	for i, message := range messages {
		out[i] = prefixMessage(message)
	}
	return out
}

// Select fields that can affect provider input. Local recovery metadata and
// skill delivery have independent lifecycles and must not imply a rewrite.
func prefixMessage(m types.Message) types.Message {
	return types.Message{
		Role: m.Role, Content: m.Content, Name: m.Name,
		ReasoningContent: m.ReasoningContent, ReplayBlocks: m.ReplayBlocks, SignedThinking: m.SignedThinking, ReasoningSignature: m.ReasoningSignature,
		ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID, IsError: m.IsError,
		Images: m.Images,
	}
}

func nonNilTools(tools []types.ToolDef) []types.ToolDef {
	if tools == nil {
		return []types.ToolDef{}
	}
	return tools
}

func digestJSON(value any) [32]byte {
	data, _ := json.Marshal(value)
	return sha256.Sum256(data)
}
