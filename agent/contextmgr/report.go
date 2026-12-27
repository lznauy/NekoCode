package contextmgr

import (
	"nekocode/agent/contextmgr/internal/prefix"
	"nekocode/agent/contextmgr/token"
	"nekocode/provider/types"
)

const clearedMarker = "[Old tool result cleared]"

type (
	PrefixCallStats = prefix.CallStats
	PrefixTurnStats = prefix.TurnStats
	PrefixBaseline  = prefix.Baseline
)

type ContextReport struct {
	Budget              int
	SystemPrompt        int
	TodoText            int
	SkillList           int
	Memory              int
	Archive             int
	ToolDefTokens       int
	Messages            int
	HasArchive          bool
	Archived            int
	CompactCount        int
	CompactionThreshold int
	TrimCount           int
	ToolDefCount        int
	UserMessages        int
	SysInjections       int
	AssistantMsgs       int
	ToolResults         int
	CacheHitTokens      int
	CacheMissTokens     int
	CacheHitRatio       float64
	SubCount            int
	SubTokens           int
	SubCacheHit         int
	SubCacheMiss        int
	PrefixTurn          PrefixTurnStats
	// SavedTurn carries the previous process's last turn, and is only populated
	// while PrefixTurn is still empty (no request yet in this process).
	SavedTurn PrefixTurnStats
}

func (m *Manager) Report() ContextReport {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()

	r := ContextReport{}
	r.SystemPrompt = token.EstimateString(m.state.ctx.SystemPrompt) + token.EstimateString(historicalDataContract)
	r.SkillList = token.EstimateString(m.state.ctx.Skills)
	r.Memory = token.EstimateTokens([]types.Message{historicalDataMessage("memory", m.state.ctx.Memory)})
	r.Archive = token.EstimateTokens([]types.Message{historicalDataMessage("archive", m.state.ctx.Archive)})
	if m.state.nativeCompaction && m.state.ctx.CompactionBlob != "" {
		r.Archive += token.EstimateString(m.state.ctx.CompactionBlob)
	}
	if msg := userHistoryMessage(m.state.ctx.UserRequests); msg.Content != "" {
		r.Archive += token.EstimateTokens([]types.Message{msg})
	}

	for _, msg := range m.state.ctx.Messages {
		if msg.Content == clearedMarker {
			continue
		}
		switch msg.Role {
		case "user":
			if msg.IsConversationUser() {
				r.UserMessages++
			} else {
				r.SysInjections++
			}
		case "assistant":
			r.AssistantMsgs++
		case "tool":
			r.ToolResults++
		}
	}
	r.Messages = token.EstimateModelTokens(m.state.ctx.Messages, m.state.reasoning, m.state.vision)
	r.HasArchive = m.state.ctx.Archive != "" || (m.state.nativeCompaction && m.state.ctx.CompactionBlob != "") || len(m.state.ctx.UserRequests) > 0
	r.Archived = m.state.trimCount
	r.CompactCount = m.state.compactCount
	r.CompactionThreshold = m.state.compressor.Threshold(m.state.contextWindow)
	r.TrimCount = m.state.trimCount
	r.Budget = m.state.contextWindow
	r.CacheHitTokens, r.CacheMissTokens = m.state.tracker.CacheStats()
	r.CacheHitRatio = m.state.tracker.CacheHitRatio()
	sub := m.state.tracker.SubStats()
	r.SubCount = sub.Count
	r.SubTokens = sub.TotalTokens
	r.SubCacheHit = sub.CacheHitTokens
	r.SubCacheMiss = sub.CacheMissTokens
	r.PrefixTurn = m.state.prefix.TurnStats()
	if r.PrefixTurn.Requests == 0 {
		r.SavedTurn = m.state.restoredTurn.Clone()
	}
	return r
}
