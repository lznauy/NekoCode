package delegation

import (
	"context"
	"errors"
	"time"

	agentcore "nekocode/agent"
	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/agent/subagent"
	"nekocode/protocol"
	"nekocode/session"
	"nekocode/tools/taskbridge"
)

// ForegroundConfig inherits the parent agent's execution and usage hooks.
func ForegroundConfig(ag *agentcore.Agent, id string) subagent.RunConfig {
	cfg := subagent.RunConfig{
		SubagentID:           id,
		ForegroundInterval:   subagent.DefaultForegroundInterval,
		ConfigurePermissions: ag.Executor().ChildPermissions(),
		ToolState:            ag.ToolExecutionState(),
		AddTokens:            func(_ int, completion int) { ag.AddCompletionTokens(completion) },
		RecordLLMUsage:       ag.RecordLLMUsage,
		Policy:               ag.Governance(),
	}
	if confirm := ag.ConfirmFn(); confirm != nil {
		cfg.ConfirmFn = func(request protocol.ConfirmRequest) protocol.ConfirmReply {
			request.SubAgentID = id
			return confirm(request)
		}
	}
	return cfg
}

// BindEvents stamps every event with the same durable attempt identity.
// Only the original task prompt belongs in the public start event.
func BindEvents(cfg *subagent.RunConfig, seq int, prompt string, send taskbridge.TaskCallbackFn) taskbridge.TaskCallbackFn {
	id, profile, attempt, skills, isolation := cfg.SubagentID, cfg.Profile.Name, cfg.AttemptID, cfg.SkillNames, cfg.Isolation
	emit := func(ev protocol.StepEvent) {
		ev.SubAgentID, ev.SubAgentProfile = id, profile
		ev.SubAgentAttemptID, ev.SubAgentAttemptSeq = attempt, seq
		if ev.SubAgentIsolation == "" {
			ev.SubAgentIsolation = isolation
		}
		send(ev)
	}
	cfg.OnStarted = func() {
		emit(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentSkills: skills, SubAgentPrompt: prompt, SubAgentStatus: "running"})
	}
	cfg.OnOutput = func(o subagent.OutputEvent) {
		emit(protocol.StepEvent{Action: o.Action, Output: o.Text, SubAgentReasoning: o.Reasoning, SubAgentMessageSeq: o.MessageSeq})
	}
	cfg.OnPhase = func(phase string) {
		emit(protocol.StepEvent{Action: protocol.StepActionSubAgentUpdate, SubAgentStatus: "running", SubAgentPhase: phase})
	}
	cfg.OnToolCall = emit
	return emit
}

func TaskResult(result *subagent.Result) *taskbridge.TaskResult {
	if result == nil {
		return nil
	}
	status := taskbridge.TaskStatusCompleted
	switch result.Status {
	case subagent.StatusFailed:
		status = taskbridge.TaskStatusFailed
	case subagent.StatusPartial:
		status = taskbridge.TaskStatusPartial
	}
	return &taskbridge.TaskResult{
		Summary: result.Summary,
		Status:  status,
		Content: subagent.FormatResult(result),
	}
}

// BeginForeground restores only an authorized session. Bind callbacks to the
// newly committed attempt and keep workspace instructions out of its public prompt.
func BeginForeground(ctx context.Context, child *session.SubagentSession, cfg *subagent.RunConfig, spec taskbridge.TaskSpec) error {
	if spec.ResumeID != "" {
		snapshot := child.Snapshot().ContextSnapshot()
		cfg.ResumeContext = &snapshot
	}
	if err := child.Begin(cfg.Profile.Name, spec.Prompt, cfg.SkillNames, spec.Title); err != nil {
		return err
	}
	seq, err := BindAttempt(cfg, child, nil)
	if err != nil {
		return err
	}
	cfg.Prompt = spec.Prompt
	if cb, ok := taskbridge.TaskCallbackFromCtx(ctx); ok {
		BindEvents(cfg, seq, spec.Prompt, cb)
	}
	return nil
}

// BindAttempt runs after Begin has committed the attempt. Background usage
// is published only after the same checkpoint is durable.
func BindAttempt(cfg *subagent.RunConfig, child *session.SubagentSession, sink protocol.BackgroundUsageSink) (int, error) {
	id, seq := child.CurrentAttemptIdentity()
	if id == "" {
		return 0, errors.New("subagent attempt was not initialized")
	}
	cfg.AttemptID = id
	cfg.References = child.ReferenceSource()
	cfg.SaveContext = func(snapshot ctxmgr.ManagerSnapshot, status, output string, usage subagent.AttemptUsage) error {
		if err := child.Checkpoint(snapshot, status, output, usage); err != nil {
			return err
		}
		if sink != nil {
			return sink.Usage(protocol.BackgroundUsage{TotalTokens: usage.TotalTokens, CacheHitTokens: usage.CacheHitTokens, CacheMissTokens: usage.CacheMissTokens, ToolUseCount: usage.ToolUseCount, DurationMs: usage.DurationMs})
		}
		return nil
	}

	return seq, nil
}

// RunForeground pairs policy observations only for workers that actually
// started. Preserve the event callback installed by BindEvents.
func RunForeground(ctx context.Context, engine *subagent.Engine, cfg subagent.RunConfig) (*subagent.Result, error) {
	id := cfg.SubagentID
	started := false
	originalStarted := cfg.OnStarted
	cfg.OnStarted = func() {
		started = true
		cfg.Policy.Observe(ctx, policy.SubagentStart, policy.Facts{ActorID: id, Tool: policy.ToolFacts{Args: map[string]any{"profile": cfg.Profile.Name, "attempt_id": cfg.AttemptID}}})
		if originalStarted != nil {
			originalStarted()
		}
	}
	result, err := engine.Run(ctx, cfg)
	if started {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		status := result.TerminalStatus(ctx, err)
		cfg.Policy.Observe(cleanup, policy.SubagentStop, policy.Facts{ActorID: id, Tool: policy.ToolFacts{Args: map[string]any{"profile": cfg.Profile.Name, "attempt_id": cfg.AttemptID, "status": status}}})
		cancel()
	}
	return result, err
}
