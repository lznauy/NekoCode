package contextmgr

import (
	"nekocode/provider/types"
	"nekocode/tools/core"
)

func skillAdmission(name, source, content string, sequence int) types.SkillDelivery {
	state := types.SkillReady
	if content == "" {
		state = types.SkillIncomplete
	}
	return types.SkillDelivery{Schema: 1, Name: name, Source: source, State: state, ContentHash: types.SkillContentHash(content), OriginSequence: sequence}
}

func (r *ToolResultMsg) skillDelivery(msg *types.Message, original string, seq int) types.SkillDelivery {
	delivery := skillAdmission(msg.SkillName, "tool", original, seq)
	switch {
	case msg.IsError:
		delivery.State, delivery.ContentHash = types.SkillFailed, ""
	case r.Message.ToolOutput.Path != "" || r.Message.ToolOutput.Incomplete || r.Message.Content == "":
		delivery.State = types.SkillIncomplete
	case msg.Source == core.DeferredOutputSource:
		delivery.State = types.SkillDeferred
		if msg.DeferredContent != original {
			delivery.State = types.SkillIncomplete
		}
	}
	return delivery
}

// AddSkillWorkflow preserves explicit identity without parsing workflow text.
func (m *Manager) AddSkillWorkflow(name, content, source string) int {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	message := types.Message{Role: "user", Content: content, Source: types.MessageSourceSkillWorkflow, SkillName: name,
		SkillDelivery: skillAdmission(name, source, content, m.state.transcriptBase+len(m.state.transcript)+1)}
	m.addMessageLocked(message)
	return message.SkillDelivery.OriginSequence
}

// RemoveSkillWorkflow removes the active workflow even if compaction moved it.
// The admission and the original workflow stay in the durable transcript.
func (m *Manager) RemoveSkillWorkflow(sequence int) {
	if sequence <= 0 {
		return
	}
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	for i, message := range m.state.ctx.Messages {
		if message.Source == types.MessageSourceSkillWorkflow && message.SkillDelivery.OriginSequence == sequence {
			m.removeMessagesLocked(i, i)
			return
		}
	}
}

// RecordSkillWorkflows records request-scoped delegated workflows after request
// admission. Bodies stay with the request; this appends only local metadata.
func (m *Manager) RecordSkillWorkflows(names, contents []string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	for i, content := range contents {
		name := ""
		if i < len(names) {
			name = names[i]
		}
		delivery := skillAdmission(name, "delegated", content, m.state.transcriptBase+len(m.state.transcript)+1)
		m.appendSkillAdmissionLocked(delivery)
	}
}

func (m *Manager) appendSkillAdmissionLocked(delivery types.SkillDelivery) {
	m.state.transcript = append(m.state.transcript, types.Message{Role: "user", Actor: m.state.actor, Source: types.MessageSourceRuntimeEvent, SkillDelivery: delivery})
	// Transcript metadata is deliberately absent from active model context.
	m.state.revision++
}
