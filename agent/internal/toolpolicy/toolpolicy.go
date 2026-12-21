// Package toolpolicy adapts deterministic policy checks to tool calls for
// both the main-agent and sub-agent execution paths.
package toolpolicy

import (
	"context"
	"os"

	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
	"nekocode/tools/execution"
	"nekocode/tools/workspace"
)

const defaultBlockReason = "blocked by policy"

// Check evaluates one governance handle using the call's effective identity.
func Check(ctx context.Context, gov *policy.Policy, manager *workspace.Manager, call core.ToolCallItem) policy.Outcome {
	if gov == nil {
		return policy.Outcome{Decision: policy.Decision{Action: policy.Continue}}
	}
	name, args := call.Effective()
	exists, wasRead := targetStatus(ctx, manager, name, args)
	request := policy.ToolRequest{Name: name, Args: args, TargetExists: exists, TargetWasRead: wasRead}
	outcome := policy.Resolve(gov.BeforeTool(request, ctx))
	if outcome.Action != policy.Continue && outcome.Reason == "" {
		outcome.Reason = defaultBlockReason
	}
	return outcome
}

func targetStatus(ctx context.Context, manager *workspace.Manager, name string, args map[string]any) (exists, wasRead bool) {
	if name != "write" && name != "edit" {
		return false, false
	}
	path, _ := args["path"].(string)
	if path == "" {
		return false, false
	}
	resolved, err := manager.Resolve(path)
	if err != nil {
		return false, false
	}
	if _, err := os.Stat(resolved); err != nil {
		return false, false
	}
	if reads := execution.FileReadsFromContext(ctx); reads != nil && reads.HasCurrentRead(resolved) {
		return true, true
	}
	return true, false
}

// StartEvent describes the effective target. Only callers that prepared an
// authorized preview can supply it. A pre-dispatch block replaces the preview.
func StartEvent(call core.ToolCallItem, index int, preview string, blocked core.ToolCallResult) protocol.StepEvent {
	name, args := call.Effective()
	ev := protocol.StepEvent{
		Action: protocol.StepActionToolStart, ToolBatchIndex: index, CallID: call.ID, ToolName: name,
		ToolArgs: core.FormatArgs(args), ToolInput: core.JSONArgs(args), Output: preview,
	}
	if blocked.NonExecution.ID != "" {
		ev.Action, ev.Output, ev.NonExecution = protocol.StepActionToolBlocked, blocked.Error, blocked.NonExecution
	}
	return ev
}

// EmitResults pairs only dispatched calls with their starts, in model order.
// A refusal inside the executor still closes a previously started call.
func EmitResults(calls []core.ToolCallItem, results []core.ToolCallResult, dispatched []int, emit func(protocol.StepEvent)) {
	if emit == nil {
		return
	}
	for _, i := range dispatched {
		_, args := calls[i].Effective()
		r := &results[i]
		emit(protocol.StepEvent{
			Action: protocol.StepActionExecuteTool, CallID: r.ID, ToolName: r.Name,
			ToolArgs: core.FormatArgs(args), ToolInput: core.JSONArgs(args), Output: r.EventOutput(),
			IsError: r.Error != "", Evidence: r.Evidence.Clone(), NonExecution: r.NonExecution,
		})
	}
}

// Message uses only the result so a rejected handoff can omit all draft arguments.
func Message(r core.ToolCallResult) contextmgr.ToolResultMsg {
	return contextmgr.ToolResultMsg{
		ToolName: r.Name,
		Message: types.Message{
			Content: r.TextOutput().Text, ToolOutput: r.Artifact, ToolCallID: r.ID,
			IsError: r.Error != "", ReadID: r.ReadID, ToolEvidence: r.Evidence, NonExecution: r.NonExecution,
		},
	}
}

// Messages projects tool deliveries into model history for either agent.
func Messages(calls []core.ToolCallItem, results []core.ToolCallResult, allowOutputFile func(string) error) []contextmgr.ToolResultMsg {
	msgs := make([]contextmgr.ToolResultMsg, len(results))
	for i, result := range results {
		msgs[i] = Message(result)
		msgs[i].AllowOutputFile = allowOutputFile
		if result.Name == "skill" {
			_, args := calls[i].Effective()
			msgs[i].Message.SkillName, _ = args["name"].(string)
		}
	}
	return msgs
}

func Outcome(name string, args map[string]any, r core.ToolCallResult) policy.ToolResult {
	result := policy.ToolResult{Name: name, Args: core.PublicArgs(args), Output: r.Output, Error: r.Error, Process: r.Process}
	if r.NonExecution.Stage != "" {
		result.Blocked = true
		result.BlockReason = r.Error
	}
	return result
}
