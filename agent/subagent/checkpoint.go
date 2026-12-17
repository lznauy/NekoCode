package subagent

import (
	"context"
	"errors"
	"fmt"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func (r *engineRun) checkpoint(status string, result *Result) error {
	if r.cfg.SaveContext == nil {
		return nil
	}
	snap := r.ctxMgr.Snapshot()
	usage := r.state.usage(r.ctxMgr.Status())
	var output string
	if result != nil {
		output, usage.Summary = result.Content, result.Summary
	}
	if err := r.cfg.SaveContext(snap, status, output, usage); err != nil {
		return protocol.MarkEvidenceIncomplete(err)
	}
	r.ctxMgr.AcknowledgeTranscript(snap.TranscriptBase, snap.TranscriptBase+len(snap.Transcript))
	return nil
}

// A successful checkpoint commits the sampled outcome. Cancellation during
// that write belongs after the commit. Only the parent can cancel this save.
func (r *engineRun) saveTerminal(parent context.Context, result *Result, runErr error) error {
	if cancelled := parent.Err(); cancelled != nil {
		if runErr == nil {
			runErr = cancelled
		}
		if result != nil {
			result.Summary.StopReason = "cancelled"
			if result.Status == StatusCompleted {
				result.Status = StatusPartial
			}
		}
	}
	if err := r.checkpoint(result.TerminalStatus(parent, runErr), result); err != nil {
		if result != nil {
			if parent.Err() != nil {
				result.Status, result.Summary.StopReason = StatusPartial, "cancelled"
			} else {
				result.Status, result.Summary.StopReason = StatusFailed, "execution_error"
			}
		}
		return errors.Join(runErr, fmt.Errorf("save subagent: %w", err))
	}
	return runErr
}

// A persisted request may have been interrupted before tool results committed.
// Close those requests explicitly; never execute them again during recovery.
func closeInterruptedTools(mgr *ctxmgr.Manager, messages []types.Message) {
	answered := make(map[string]bool)
	for i := len(messages) - 1; i >= 0; i-- {
		msg := messages[i]
		switch {
		case msg.Role == "tool":
			answered[msg.ToolCallID] = true
		case msg.Role == "user" && !msg.IsConversationUser():
			continue // A runtime notice may appear between results of a parallel batch.
		case msg.Role == "assistant" && len(msg.ToolCalls) > 0:
			var results []ctxmgr.ToolResultMsg
			for _, call := range msg.ToolCalls {
				if !answered[call.ID] {
					results = append(results, ctxmgr.ToolResultMsg{Message: types.Message{ToolCallID: call.ID, Content: "Previous execution was interrupted. Tool outcome is unknown; inspect current state before proceeding. Do not assume this tool ran or replay it automatically.", IsError: true}, ToolName: call.Function.Name})
				}
			}
			if len(results) > 0 {
				mgr.AddToolResultsBatch(results)
			}
			return
		default:
			return
		}
	}
}
