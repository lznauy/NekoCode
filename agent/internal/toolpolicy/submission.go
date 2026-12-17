package toolpolicy

import (
	"errors"
	"strings"

	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/taskbridge"
)

// Only match rejections known to precede admission. A different prompt
// cannot fix a rejected field or claim a completion notice.
func submissionFailure(r *core.ToolCallResult) failureKey {
	if r.Error == "" {
		return failureKey{}
	}
	var invalid *taskbridge.InvalidSubmission
	if errors.As(r.Cause, &invalid) {
		return failureKey{tool: r.Name, problem: core.EvidenceHash([]byte(invalid.Error()))}
	}
	var pending *protocol.PendingDelivery
	if errors.As(r.Cause, &pending) && pending.TaskID != "" && r.ID != "" && len(r.Evidence.Executions) == 1 {
		x := r.Evidence.Executions[0]
		if x.Status == "error" && x.ErrorHash != "" {
			return failureKey{tool: r.Name, waitingTask: pending.TaskID}
		}
	}
	return failureKey{}
}

func submissionHint() *policy.Hint {
	return &policy.Hint{Type: "invalid_submission", Content: `Repeated task_submit rejection. No worker started. Correct the rejected fields before retrying or report the blocker.`}
}

// ResolveTaskPrompts runs before history, permission checks and dispatch.
// Implicit forwarding is limited to a standalone initial inspection.
// Explicit forwarding matches only a complete first line.
func ResolveTaskPrompts(calls []core.ToolCallItem, request string, fresh bool) {
	for _, call := range calls {
		if call.Name != "task_submit" {
			continue
		}
		args := call.Args
		raw, provided := args["prompt"]
		_, resume := args["resume_id"]
		if !provided && fresh && len(calls) == 1 && request != "" && args["tool_scope"] == "inspect" && !resume {
			for _, key := range []string{"after", "inputs", "fork_from"} {
				if _, ok := args[key]; ok {
					return
				}
			}
			args["prompt"] = request
			return
		}
		prompt, _ := raw.(string)
		first, _, _ := strings.Cut(prompt, "\n")
		if strings.TrimSpace(first) != "$request" {
			continue
		}
		if resume || request == "" {
			delete(args, "prompt")
		} else {
			args["prompt"] = strings.Replace(prompt, "$request", request, 1)
		}
	}
}
