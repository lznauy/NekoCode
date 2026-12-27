package contextmgr

import (
	"nekocode/agent/contextmgr/token"
	"nekocode/internal/calllog"
	logger "nekocode/internal/logging"
	"nekocode/provider/types"
)

func (m *Manager) Len() int {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return len(m.state.ctx.Messages)
}

type Status struct {
	Messages        int
	Tokens          int
	Budget          int
	HasArchive      bool
	CacheHit        int
	CacheMiss       int
	HasTasks        bool
	TasksDone       bool
	TasksActionable bool
	CompactCount    int
}

// Status returns one coherent snapshot of context occupancy and session usage.
func (m *Manager) Status() Status {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	hit, miss := m.state.tracker.CacheStats()
	return Status{
		Messages: len(m.state.ctx.Messages), Tokens: m.estimatedTokens(),
		Budget: m.state.contextWindow, HasArchive: m.state.ctx.Archive != "",
		CacheHit: hit, CacheMiss: miss,
		HasTasks: m.state.ctx.HasTasks(), TasksDone: m.state.ctx.AllTasksDone(), TasksActionable: m.state.ctx.HasActionableTasks(),
		CompactCount: m.state.compactCount,
	}
}

// BeginModelTurn starts cache diagnostics for one user conversation. It keeps
// the prior request shape so the next request can still detect prefix changes.
func (m *Manager) BeginModelTurn() {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.prefix.BeginTurn()
}

// RecordModelUsage applies one complete provider usage event to token and
// prefix diagnostics. The stream layer emits this once per LLM request.
func (m *Manager) RecordModelUsage(usage types.StreamUsage) {
	m.recordModelUsage(usage, true)
}

// RecordCorrectionUsage accounts for the short request without recalibrating the saved history.
func (m *Manager) RecordCorrectionUsage(usage types.StreamUsage) {
	m.recordModelUsage(usage, false)
}

func (m *Manager) recordModelUsage(usage types.StreamUsage, calibrate bool) {
	if !usage.HasTokens() {
		return
	}
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if calibrate && usage.PromptTokens > 0 {
		m.state.tracker.RecordPrompt(usage.PromptTokens)
	}
	if usage.CacheUsageReported {
		m.state.tracker.RecordCache(usage.CacheHitTokens, usage.CacheMissTokens)
		diagnosis := m.state.prefix.RecordCache(usage.CacheHitTokens, usage.CacheMissTokens)
		if usage.CacheMissTokens > 0 {
			logger.Log("prefix cache miss: tokens=%d changed=%v", usage.CacheMissTokens, diagnosis.Parts)
		}
	}
}

// PrefixDiagnostics exposes the current request's prefix fingerprint and
// change classification for the per-call evidence log.
func (m *Manager) PrefixDiagnostics() calllog.PrefixDiag {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	return m.state.prefix.Diagnostics()
}

func (m *Manager) RecordSubagent(tokens, hit, miss int) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.tracker.RecordSubagent(tokens, hit, miss)
}

func (m *Manager) totalTokenEstimate() int {
	return token.EstimateTokens(m.state.ctx.BuildLayer0()) +
		token.EstimateTokens(m.state.ctx.buildData(m.state.nativeCompaction)) +
		token.EstimateModelTokens(m.state.ctx.Messages, m.state.reasoning, m.state.vision)
}

func (m *Manager) estimatedTokens() int {
	estimated := m.totalTokenEstimate()
	if calibrated := m.state.tracker.PromptEstimate(); calibrated > estimated {
		return calibrated
	}
	return estimated
}
