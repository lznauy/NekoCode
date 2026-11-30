package delegation

import (
	"context"

	agentcore "nekocode/bot/agent"
	"nekocode/bot/agent/subagent"
	"nekocode/bot/extension/tool/runtime/taskbridge"
	"nekocode/bot/prompt"
	"nekocode/protocol"
)

func RunConfig(
	ctx context.Context,
	spec taskbridge.TaskSpec,
	profile subagent.Profile,
	skillContents []string,
	contextWindow, autoCompactPercent int,
	ag *agentcore.Agent,
	sessionID string,
	environment prompt.EnvironmentProvider,
	attemptID string,
	attemptSeq int,
) subagent.RunConfig {
	cfg := subagent.RunConfig{
		AttemptID:            attemptID,
		Prompt:               spec.Prompt,
		Profile:              profile,
		SkillContents:        skillContents,
		ContextWindow:        contextWindow,
		AutoCompactPercent:   autoCompactPercent,
		ConfirmFn:            ag.ConfirmFn(),
		FullAccess:           ag.Executor().FullAccess,
		ConfigurePermissions: ag.Executor().ConfigureChildPermissions,
		ToolState:            ag.ToolExecutionState(),
		AddTokens: func(_ int, completion int) {
			ag.AddCompletionTokens(completion)
		},
		RecordLLMUsage: ag.RecordLLMUsage,
		SessionID:      sessionID,
		Policy:         ag.Governance(),
		Environment:    environment,
	}
	if confirm := cfg.ConfirmFn; confirm != nil {
		cfg.ConfirmFn = func(request protocol.ConfirmRequest) protocol.ConfirmReply {
			request.SubAgentID = taskbridge.TaskIDFromCtx(ctx)
			return confirm(request)
		}
	}
	if subCB, ok := taskbridge.TaskCallbackFromCtx(ctx); ok {
		emit := func(ev protocol.StepEvent) {
			ev.SubAgentAttemptID, ev.SubAgentAttemptSeq = attemptID, attemptSeq
			subCB(ev)
		}
		cfg.OnOutput = func(output subagent.OutputEvent) {
			emit(protocol.StepEvent{Action: output.Action, Output: output.Text, SubAgentReasoning: output.Reasoning, SubAgentMessageSeq: output.MessageSeq})
		}

		cfg.OnToolCall = func(ev subagent.ToolCallEvent) {
			emit(protocol.StepEvent{
				Action:   ev.Action,
				CallID:   ev.CallID,
				ToolName: ev.ToolName,
				ToolArgs: ev.ToolArgs, ToolInput: ev.ToolInput, Evidence: ev.Evidence, NonExecution: ev.NonExecution,
				Output:   ev.Output,
				Decision: ev.Decision,
				IsError:  ev.IsError,
			})
		}
		cfg.OnPhase = func(phase string) {
			emit(protocol.StepEvent{Action: protocol.StepActionSubAgentUpdate, SubAgentStatus: "running", SubAgentPhase: phase})
		}
	}
	return cfg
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
