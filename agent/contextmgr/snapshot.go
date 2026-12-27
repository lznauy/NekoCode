package contextmgr

import (
	"errors"
	"maps"

	"nekocode/agent/contextmgr/token"
	"nekocode/protocol"
	"nekocode/provider/types"
)

type ManagerSnapshot struct {
	ContextRole           types.RoleIdentity
	MixedRoles            bool
	RoleTodos             RoleTodos
	Todos                 []protocol.TodoItem
	TodoGroup             string
	SequentialPlans       map[string]bool
	TodoPlans             TodoPlans
	TaskUpdateSequence    uint64
	SystemPrompt          string
	Skills                string
	Archive               string
	CompactionBlob        string
	UserRequests          []string
	Memory                string
	Hints                 string
	Messages              []types.Message
	Transcript            []types.Message
	TranscriptBase        int
	TranscriptLazy        bool
	LastAssistantSequence int // In-process transcript position used for turn rollback.
	Budget                int
	Tracker               token.State
	// PrefixBaseline identifies the last request's cache-relevant head so a
	// resumed session reports why the first call missed instead of a bare
	// cold-start.
	PrefixBaseline PrefixBaseline
	// PrefixTurn is the last turn's cache summary. It survives a reload so
	// /context can still show the previous turn before this process runs one.
	// Nil when no turn has been accounted.
	PrefixTurn *PrefixTurnStats
	// CompactCount and TrimCount are cumulative diagnostics for the archive
	// produced by compaction, so they round-trip with the rest of the session.
	CompactCount int
	TrimCount    int
}

// Memory returns the active session's memory without copying the conversation.
func (m *Manager) Memory() string {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return m.state.ctx.Memory
}

func (m *Manager) Snapshot() ManagerSnapshot {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return ManagerSnapshot{
		ContextRole:           m.state.actor.RoleIdentity,
		MixedRoles:            m.state.mixedRoles,
		RoleTodos:             m.state.roleTodos.Clone(),
		Todos:                 append([]protocol.TodoItem(nil), m.state.ctx.TodoItems...),
		TodoGroup:             m.state.ctx.TodoGroup,
		SequentialPlans:       maps.Clone(m.state.ctx.SequentialPlans),
		TodoPlans:             m.state.ctx.TodoPlans.Clone(),
		TaskUpdateSequence:    m.state.taskUpdateSequence,
		SystemPrompt:          m.state.ctx.SystemPrompt,
		Skills:                m.state.ctx.Skills,
		Archive:               m.state.ctx.Archive,
		CompactionBlob:        m.state.ctx.CompactionBlob,
		UserRequests:          cloneStrings(m.state.ctx.UserRequests),
		Memory:                m.state.ctx.Memory,
		Hints:                 m.state.ctx.Hints,
		Messages:              types.CloneMessages(m.state.ctx.Messages),
		Transcript:            types.CloneMessages(m.state.transcript),
		TranscriptBase:        m.state.transcriptBase,
		TranscriptLazy:        m.state.transcriptLazy,
		LastAssistantSequence: m.state.lastAssistantSequence,
		Budget:                m.state.contextWindow,
		Tracker:               m.state.tracker.Snapshot(),
		PrefixBaseline:        m.state.prefix.Baseline(),
		PrefixTurn:            m.turnToPersistLocked(),
		CompactCount:          m.state.compactCount,
		TrimCount:             m.state.trimCount,
	}
}

// turnToPersistLocked returns this process's turn, or the restored one when no
// request has been made yet. Falling back keeps the saved turn from being
// blanked by a save that happens before the first post-reload turn.
func (m *Manager) turnToPersistLocked() *PrefixTurnStats {
	turn := m.state.prefix.TurnStats()
	if turn.Requests == 0 {
		turn = m.state.restoredTurn.Clone()
	}
	if turn.IsZero() {
		return nil
	}
	return &turn
}

func (m *Manager) Restore(snap ManagerSnapshot) {
	m.todoWriteMu.Lock()
	defer m.todoWriteMu.Unlock()
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.actor.RoleIdentity = snap.ContextRole
	m.state.mixedRoles = snap.MixedRoles
	m.state.roleTodos = snap.RoleTodos.Clone()
	m.state.ctx.TodoItems = append([]protocol.TodoItem(nil), snap.Todos...)
	m.state.ctx.TodoGroup = snap.TodoGroup
	m.state.ctx.SequentialPlans = maps.Clone(snap.SequentialPlans)
	m.state.ctx.TodoPlans = snap.TodoPlans.Clone()
	m.state.ctx.SystemPrompt = snap.SystemPrompt
	m.state.ctx.Skills = snap.Skills
	m.state.ctx.Archive = snap.Archive
	m.state.ctx.CompactionBlob = snap.CompactionBlob
	m.state.ctx.UserRequests = cloneStrings(snap.UserRequests)
	m.state.ctx.Memory = snap.Memory
	m.state.ctx.Hints = snap.Hints
	m.state.runtimePolicy = ""
	m.state.taskUpdateSequence = snap.TaskUpdateSequence
	m.state.ctx.Messages = make([]types.Message, 0, len(snap.Messages))
	for _, msg := range snap.Messages {
		if msg.Role == "user" && msg.TaskUpdateSequence > m.state.taskUpdateSequence {
			m.state.taskUpdateSequence = msg.TaskUpdateSequence
		}
		// A recovered uncommitted transcript tail can contain admission-only
		// events. Keep them in history, never turn them into empty model messages.
		if msg.Role == "user" && msg.Source == types.MessageSourceRuntimeEvent && msg.Content == "" && msg.SkillDelivery.Schema != 0 {
			continue
		}
		msg.ReadID = ""
		msg.ToolEvidence = protocol.ToolEvidence{}
		msg.NonExecution = protocol.ToolNonExecution{}
		m.state.ctx.Messages = append(m.state.ctx.Messages, msg.Clone())
	}
	m.state.lastAssistantSequence = snap.LastAssistantSequence
	m.state.transcriptBase = snap.TranscriptBase
	m.state.transcriptLazy = snap.TranscriptLazy
	m.state.transcript = types.CloneMessages(snap.Transcript)
	m.restoreRuntimeContextLocked()
	if m.state.tracker == nil {
		m.state.tracker = &token.Tracker{}
	}
	// Model limits and provider-calibrated prompt usage belong to the active
	// runtime, not to persisted conversation content: a session may be resumed
	// with a different model, so retaining either can delay compaction past the
	// new model's actual context window. Cumulative cache hit/miss counts are
	// session-scoped diagnostics that only feed /context, so they are restored
	// to keep the "Session" figure continuous across reloads. Sub-agent totals
	// are session history and round-trip for the same reason.
	m.state.tracker.Restore(token.State{
		CacheHitTokens:  snap.Tracker.CacheHitTokens,
		CacheMissTokens: snap.Tracker.CacheMissTokens,
		Sub:             snap.Tracker.Sub,
	})
	m.state.prefix.Reset()
	// Seed the last request's head so the first post-resume call is attributed
	// to a real change (or to the provider) instead of reporting cold-start.
	m.state.prefix.RestoreBaseline(snap.PrefixBaseline)
	// Keep the previous turn's cache summary available until this process runs
	// a turn of its own.
	if snap.PrefixTurn != nil {
		m.state.restoredTurn = snap.PrefixTurn.Clone()
	} else {
		m.state.restoredTurn = PrefixTurnStats{}
	}
	// Compaction counters describe the restored archive, so they must come back
	// with it: zeroing them would report an archive that no compaction produced.
	m.state.compactCount = snap.CompactCount
	m.state.trimCount = snap.TrimCount
	m.state.revision++
}

// AcknowledgeTranscript drops only the saved prefix, preserving messages added
// after the snapshot was captured. A different base means a session changed.
func (m *Manager) AcknowledgeTranscript(base, end int) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if m.state.transcriptBase != base || end < base || end > base+len(m.state.transcript) {
		return
	}
	remaining := append([]types.Message(nil), m.state.transcript[end-base:]...)
	m.state.transcript = remaining
	m.state.transcriptBase = end
	m.state.transcriptLazy = true
}

func (m *Manager) TranscriptTail() (int, []types.Message, bool) {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return m.state.transcriptBase, types.CloneMessages(m.state.transcript), m.state.transcriptLazy
}

// TranscriptWindow describes one count-bounded read. Base is the acknowledged
// prefix on disk. End and Total are absolute positions in the same snapshot.
type TranscriptWindow struct {
	Base, End, Total int
	Messages         []types.Message
	// The nearest preceding non-batch record, reduced to its header. Nil
	// means the batch extends to the beginning of the in-memory tail.
	Previous *types.Message
}

// TranscriptWindow copies only requested messages while the transcript is
// stable. Readers can size the page and access the disk after releasing mu.
func (m *Manager) TranscriptWindow(before, limit int) TranscriptWindow {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	var w TranscriptWindow
	if m.state.transcriptLazy {
		w.Base = m.state.transcriptBase
	}
	tail := m.state.transcript
	w.Total = w.Base + len(tail)
	w.End = w.Total
	if before > 0 {
		w.End = min(w.End, before-1)
	}
	if w.End <= w.Base || limit < 1 {
		return w
	}
	end := w.End - w.Base
	start := max(0, end-limit)
	w.Messages = types.CloneMessages(tail[start:end])
	if w.Messages[0].ContinuesToolBatch() {
		for i := start - 1; i >= 0; i-- {
			if !tail[i].ContinuesToolBatch() {
				header := tail[i].ToolCallHeader().Clone()
				w.Previous = &header
				break
			}
		}
	}
	return w
}

// TranscriptRecords copies selected in-memory records and identifies the positions
// that must be read from the acknowledged disk prefix.
func (m *Manager) TranscriptRecords(sequences []int) (map[int]types.Message, []int, int, error) {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	base := 0
	if m.state.transcriptLazy {
		base = m.state.transcriptBase
	}
	records := make(map[int]types.Message, len(sequences))
	var durable []int
	for _, seq := range sequences {
		if seq < 1 || seq > base+len(m.state.transcript) {
			return nil, nil, 0, errors.New("invalid transcript position")
		}
		if seq <= base {
			durable = append(durable, seq)
		} else {
			records[seq] = m.state.transcript[seq-base-1].Clone()
		}
	}
	return records, durable, base, nil
}

// TranscriptPosition reads the acknowledged base, end and latest assistant sequence atomically.
func (m *Manager) TranscriptPosition() (base, end, assistant int) {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return m.state.transcriptBase, m.state.transcriptBase + len(m.state.transcript), m.state.lastAssistantSequence
}
