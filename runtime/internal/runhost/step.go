package runhost

import (
	textutil "nekocode/internal/text"
	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

// StepEvent projects one worker step into the transport contract. The flag
// requests a metrics refresh after the event has been published.
func StepEvent(runID core.RunID, step protocol.StepEvent, sessionID string) (core.Event, bool) {
	if step.Action == protocol.StepActionCompaction && step.Compaction != nil {
		return core.Event{RunID: runID, Type: core.EventCompaction, Source: core.SourceRef{Kind: "bot"}, Payload: *step.Compaction}, false
	}
	var eventType core.EventType
	payload := core.ToolPayload{
		NonExecution: step.NonExecution, ToolName: step.ToolName, CallID: step.CallID, Args: step.ToolArgs,
		Input:    append([]byte(nil), step.ToolInput...),
		Decision: step.Decision,
		IsError:  step.IsError, SubAgentID: step.SubAgentID, SubAgentColor: step.SubAgentColor,
		AttemptID: step.SubAgentAttemptID, AttemptSeq: step.SubAgentAttemptSeq,
	}
	switch step.Action {
	case protocol.StepActionRunSummary:
		if step.Summary != nil {
			return core.Event{RunID: runID, Type: core.EventRunSummary, Source: core.SourceRef{Kind: "bot"}, Payload: *step.Summary}, false
		}
		return core.Event{}, false
	case protocol.StepActionSubAgentText, protocol.StepActionSubAgentReason, protocol.StepActionSubAgentMessage, protocol.StepActionSubAgentReset:
		kind := "text_delta"
		if step.Action == protocol.StepActionSubAgentReason {
			kind = "reasoning_delta"
		}
		if step.Action == protocol.StepActionSubAgentMessage {
			kind = "message"
		}
		if step.Action == protocol.StepActionSubAgentReset {
			kind = "reset"
		}
		return core.Event{RunID: runID, Type: core.EventSubAgentOutput, Source: core.SourceRef{Kind: "bot"}, Payload: protocol.SubAgentOutput{ID: step.SubAgentID, Kind: kind, Text: step.Output, Reasoning: step.SubAgentReasoning, AttemptID: step.SubAgentAttemptID, AttemptSeq: step.SubAgentAttemptSeq, MessageSeq: step.SubAgentMessageSeq}}, false

	case protocol.StepActionChat, protocol.StepActionThink:
		return core.Event{
			RunID: runID, Type: core.EventAssistantMessage, Source: core.SourceRef{Kind: "bot"},
			Payload: core.MessagePayload{Role: "assistant", Content: step.Output},
		}, false
	case protocol.StepActionToolStart:
		eventType = core.EventToolStarted
		payload.Preview = textutil.NormalizeTerminalOutput(step.Output)
	case protocol.StepActionToolBlocked:
		eventType = core.EventToolBlocked
		payload.Output = textutil.NormalizeTerminalOutput(step.Output)
	case protocol.StepActionToolPreview:
		eventType = core.EventToolPreview
		payload.Preview = textutil.NormalizeTerminalOutput(step.Output)
	case protocol.StepActionExecuteTool:
		payload.GoalProgress = step.GoalProgress
		payload.Evidence = step.Evidence
		eventType = core.EventToolCompleted
		payload.Output = textutil.NormalizeTerminalOutput(step.Output)
	case protocol.StepActionSubAgentStart:
		return core.Event{
			RunID: runID, Type: core.EventSubAgentStarted, Source: core.SourceRef{Kind: "bot"},
			Payload: core.SubAgentPayload{
				ID: step.SubAgentID, Profile: step.SubAgentProfile, SessionID: sessionID,
				Skills: append([]string(nil), step.SubAgentSkills...), Color: step.SubAgentColor,
				Status: step.SubAgentStatus, Prompt: step.SubAgentPrompt,
				AttemptID: step.SubAgentAttemptID, AttemptSeq: step.SubAgentAttemptSeq,
			},
		}, true
	case protocol.StepActionSubAgentUpdate:
		return core.Event{RunID: runID, Type: core.EventSubAgentUpdated, Source: core.SourceRef{Kind: "bot"}, Payload: core.SubAgentPayload{ID: step.SubAgentID, Status: step.SubAgentStatus, Phase: step.SubAgentPhase, AttemptID: step.SubAgentAttemptID, AttemptSeq: step.SubAgentAttemptSeq}}, false
	case protocol.StepActionSubAgentEnd:
		var summary protocol.RunSummary
		if step.Summary != nil {
			summary = *step.Summary
		}
		return core.Event{
			RunID: runID, Type: core.EventSubAgentEnded, Source: core.SourceRef{Kind: "bot"},
			Payload: core.SubAgentPayload{ID: step.SubAgentID, Status: step.SubAgentStatus, AttemptID: step.SubAgentAttemptID, AttemptSeq: step.SubAgentAttemptSeq, Summary: summary},
		}, true
	default:
		return core.Event{}, false
	}
	return core.Event{RunID: runID, Type: eventType, Source: core.SourceRef{Kind: "bot"}, Payload: payload}, true
}
