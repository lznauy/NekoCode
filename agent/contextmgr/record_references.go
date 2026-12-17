package contextmgr

import (
	"iter"
	"slices"

	"nekocode/protocol"
	"nekocode/provider/types"
)

func isRecordReference(msg types.Message) bool {
	return msg.Role == "user" && msg.Source == types.MessageSourceContextData && msg.ToolOutput.SavedRecord
}

func usableRecord(msg types.Message) bool {
	a := msg.ToolOutput
	return a.SavedRecord && !a.Incomplete && !msg.IsError && msg.DeferredContent == "" &&
		(isRecordReference(msg) || msg.Role == "tool" && msg.Source == "")
}

// The same role and integrity conditions govern compaction and replay.
func (m *Manager) validRecord(msg types.Message) bool {
	return !m.state.mixedRoles && m.state.outputStore != nil && usableRecord(msg) && m.state.outputStore.CheckArtifact(msg.ToolOutput) == nil
}

func (m *Manager) withRecordReferences(recent []types.Message, remaining int) []types.Message {
	refs := renderRecordReferences(m.savedRecords(recent, false), remaining)
	if len(refs) == 0 {
		return recent
	}
	return append(refs, recent...)
}

// Callers hold the manager lock. Use the same role, identity and integrity
// checks for prompt inclusion and source freshness checks.
func (m *Manager) savedRecords(recent []types.Message, requireSources bool) iter.Seq[protocol.ToolOutputArtifact] {
	return func(yield func(protocol.ToolOutputArtifact) bool) {
		if m.state.outputStore == nil || m.state.mixedRoles {
			return
		}
		seen := map[string]bool{}
		for _, msg := range recent {
			if usableRecord(msg) {
				seen[msg.ToolOutput.Path] = true
			}
		}
		for _, msg := range slices.Backward(m.state.ctx.Messages) {
			a := msg.ToolOutput
			if seen[a.Path] || requireSources && !a.HasReadSources || !m.validRecord(msg) {
				continue
			}
			seen[a.Path] = true
			if !yield(a) {
				return
			}
		}
	}
}

// RecordsForRecheck includes active receipts and records retained across compaction.
func (m *Manager) RecordsForRecheck() []protocol.ToolOutputArtifact {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	var records []protocol.ToolOutputArtifact
	for a := range m.savedRecords(nil, true) {
		records = append(records, a)
		if len(records) == protocol.MaxRecordReferences {
			break
		}
	}
	return records
}
