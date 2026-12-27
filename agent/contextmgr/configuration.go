package contextmgr

import (
	"nekocode/agent/contextmgr/internal/compaction"
	"nekocode/provider/llm"
	"nekocode/provider/types"
)

func (m *Manager) SetSystemPrompt(systemPrompt string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.ctx.SystemPrompt = systemPrompt
}

// SetRoleWorkflow installs request-only instructions for the current actor.
func (m *Manager) SetRoleWorkflow(workflow string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.roleWorkflow = workflow
}

func (m *Manager) SetSkillList(skillList string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.ctx.Skills = skillList
}

func (m *Manager) SetHints(hints string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.ctx.Hints = hints
}

// SetRuntimePolicy updates controller-owned policy for subsequent requests.
// The policy is emitted as part of a tagged user message, never by rewriting
// the stable system prompt.
func (m *Manager) SetRuntimePolicy(policy string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.state.runtimePolicy = policy
}

// ModelContext contains the context settings that change together when the
// active model changes.
type ModelContext struct {
	Window             int
	AutoCompactPercent int
	CompactionModel    llm.Client
	// PrefixCacheModel optionally supplies the active conversation model when
	// compaction targets the same endpoint. Compaction can then fork the warm
	// main-conversation prefix (and tool definitions) to hit the provider's
	// prompt cache, falling back to isolated CompactionModel on any refusal,
	// tool request, or window overflow.
	PrefixCacheModel llm.Client
	Reasoning        types.ReasoningSettings
	// Vision reports whether the active model receives native image input.
	// Token estimation only charges image tokens when the request will
	// actually carry them, so switching models re-prices history correctly.
	Vision bool
	// NativeCompaction reports whether the active model accepts opaque
	// server-side compaction items (e.g. OpenAI Responses API).
	NativeCompaction bool
	// CompactionWindow is the summarizer model's context window. It feeds
	// the pre-flight check that refuses summary requests the summarizer
	// cannot possibly read (e.g. a large-context session switched to a
	// small-window model). 0 disables the check.
	CompactionWindow int
}

// ConfigureModel updates model-dependent context settings atomically.
func (m *Manager) ConfigureModel(cfg ModelContext) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if cfg.Window > 0 {
		m.state.contextWindow = cfg.Window
	}
	// An in-flight summary was budgeted for the previous model.
	m.state.revision++
	m.state.tracker.ResetModel()
	m.state.reasoning = cfg.Reasoning
	m.state.vision = cfg.Vision
	m.state.prefixCacheModel = cfg.PrefixCacheModel
	m.state.nativeCompaction = cfg.NativeCompaction || isNativeCompactor(cfg.PrefixCacheModel)
	m.state.lastTools = nil
	m.state.prefix.Reset()
	if m.state.compressor != nil {
		m.state.compressor = compaction.New(nil, cfg.AutoCompactPercent)
		m.state.compressor.ModelWindow = cfg.CompactionWindow
		m.state.compressor.Model = cfg.CompactionModel
	}
}

func (m *Manager) resetRuntimeContextLocked() {
	m.state.runtimeProjection.reset()
	m.state.hintProjection.reset()
}

func (m *Manager) restoreRuntimeContextLocked() {
	m.resetRuntimeContextLocked()
	for i := len(m.state.ctx.Messages) - 1; i >= 0; i-- {
		msg := m.state.ctx.Messages[i]
		if msg.Source == types.MessageSourceRuntimeContext {
			m.state.runtimeProjection.changed(msg.Content)
			return
		}
	}
}
