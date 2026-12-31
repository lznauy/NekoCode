package app

import (
	"context"

	"nekocode/agent"
	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/config"
	"nekocode/provider"
	"nekocode/provider/llm"
	"nekocode/provider/reasoning"
)

func modelEndpoint(m config.ModelConfig, limit int) provider.Config {
	reasoning, ok := config.ResolveReasoning(m)
	if !ok {
		fallback := m
		fallback.ReasoningEffort = ""
		reasoning, _ = config.ResolveReasoning(fallback)
	}
	return provider.Config{
		APIKey:           m.APIKey,
		BaseURL:          m.BaseURL,
		Model:            m.Model,
		Protocol:         m.Protocol,
		Reasoning:        reasoning,
		MaxTokens:        m.MaxOutputTokens(limit),
		MaxOutputCeiling: m.MaxOutputCeiling(),
	}
}

// mainOutputLimit selects the default max_tokens for working turns. Standard
// turns stay at 32768 to avoid crowding smaller windows; large-window models
// running high/xhigh/max reasoning default to 65536 (bounded by window/4 and
// catalog output limits) so extended reasoning does not starve visible output.
func mainOutputLimit(m config.ModelConfig, settings reasoning.Settings) int {
	if m.MaxTokens > 0 {
		return m.MaxOutputTokens(m.MaxTokens)
	}
	desired := 32768
	if !settings.Disabled && m.EffectiveContextWindow() >= 262144 &&
		(settings.Effort == "high" || settings.Effort == "xhigh" || settings.Effort == "max") {
		desired = 65536
	}
	return m.MaxOutputTokens(desired)
}

// compactionOutputLimit picks a default max_tokens ceiling for compaction
// summaries. Models without an explicit wire switch to disable thinking share
// max_tokens between reasoning and the <summary> body, so they need a larger
// budget than 2000; smaller windows stay bounded to preserve batch input room.
func compactionOutputLimit(m config.ModelConfig, settings reasoning.Settings) int {
	desired := 8192
	if settings.DisableEffort == "" && settings.ThinkingMode == "" {
		desired = 16384
	}
	windowCap := max(2048, m.EffectiveContextWindow()/8)
	return m.MaxOutputTokens(min(desired, windowCap))
}

func normalizedProtocol(protocol string) string {
	if protocol == "" {
		return "openai"
	}
	return protocol
}

func sameModelEndpoint(a, b config.ModelConfig) bool {
	return a.Model != "" && a.Model == b.Model && normalizedProtocol(a.Protocol) == normalizedProtocol(b.Protocol) && a.BaseURL == b.BaseURL && a.APIKey == b.APIKey
}

func workerModel(model config.ModelConfig) provider.LLM {
	cfg := modelEndpoint(model, 32768)
	cfg.MaxTokens = mainOutputLimit(model, cfg.Reasoning)
	return provider.New(cfg)
}

// A model switch and a full settings reload both replace the agent in the
// current conversation. Carry forward its completion total without a new turn.
func (b *Bot) rebuildAgentLocked() {
	previous := b.ag
	if previous != nil {
		b.sessions.ctxMgr.SetSystemPrompt(b.staticPrompt())
	}

	am := b.activeRunModel()
	b.ext.SetContextWindow(am.EffectiveContextWindow())
	steps := 0
	var tokenLimit *int
	if p := b.role.declared; p != nil {
		tokenLimit = p.MaxTokens
		steps = p.MaxSteps
	}
	model := modelEndpoint(am, 32768)
	model.MaxTokens = mainOutputLimit(am, model.Reasoning)
	model.Vision = am.EffectiveVision()
	mainClient := provider.New(model)

	fm := b.cfg.CompactionModelFor(am)
	// Summary requests are text-only even when the active model supports images.
	summary := modelEndpoint(fm, 8192)
	summary.MaxTokens = compactionOutputLimit(fm, summary.Reasoning)
	summary.Reasoning.Disabled = true
	compactionModel := provider.New(summary)
	var prefixCacheModel provider.LLM
	if sameModelEndpoint(am, fm) {
		prefixCacheModel = mainClient
	}
	_, nativeCompaction := mainClient.(llm.NativeCompactor)
	b.sessions.ctxMgr.ConfigureModel(ctxmgr.ModelContext{
		Window: am.EffectiveContextWindow(), AutoCompactPercent: b.cfg.EffectiveAutoCompactPercent(),
		CompactionModel: compactionModel, PrefixCacheModel: prefixCacheModel,
		Reasoning: model.Reasoning, Vision: model.Vision, NativeCompaction: nativeCompaction,
		CompactionWindow: fm.EffectiveContextWindow(),
	})

	b.ag = agent.New(context.Background(), agent.Config{
		MaxSteps: steps, MaxTokens: tokenLimit,
		MaxConcurrentSubagents: b.cfg.EffectiveMaxConcurrentSubagents(),
		Context:                b.sessions.ctxMgr,
		Model:                  mainClient,
		Tools:                  b.toolbox.Registry,
		Policy:                 b.policy,
		Checkpoints:            b.sessions.checkpoints,
		SessionID:              b.sessions.store.CurrentID,
		TaskReferences:         b.taskReferences,
		PersistTodos:           b.saveSession,
		BeforeToolDispatch:     b.saveSession,
		// Commands also use the executor outside Agent runs.
		Output: agent.Output{Phase: b.operations.phase},
		Interaction: agent.Interaction{
			ConfirmSource: b.operations.confirmSource,
			Ask:           b.operations.ask,
			Todos:         b.operations.todos,
		},
	})
	if previous != nil {
		_, completion := previous.TokenUsage()
		b.ag.RestoreSessionUsage(completion)
		// Startup binds once after the initial role is known. Only a
		// replacement needs to inherit the existing session's output store.
		b.bindSessionResources(false)
	}
	executor := b.ag.Executor()
	if b.role.declared != nil {
		executor.RestrictToRole(b.role.tools())
	}
	ask, todos := b.ag.ToolInteraction()
	b.toolbox.WireInteraction(ask, todos)
	executor.SetProjectStore(b.cwd)
	executor.SetPermissionPolicy(b.cfg.Permissions.Clone(), b.cwd, b.home)

	b.permissions.configure(executor, b.cwd)
	b.bindPermissionSessionLocked()

	// Inject the permission engine into the shell tool so builtin sandbox
	// rules (e.g. pnpm dev → network) are applied.
	b.toolbox.SetSandboxEngine(b.ag.SandboxEngine())

	b.wireTaskTool(am, compactionModel, b.ag)
}
