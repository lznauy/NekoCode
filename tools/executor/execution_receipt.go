package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"nekocode/protocol"
	"nekocode/tools/core"
)

// observeExecution wraps only actual invocations, including privileged retries.
// The receipt belongs to this caller; tools cannot supply or replace its ID.
func observeExecution(ctx context.Context, call core.ToolCallItem, invoke func() (core.ToolOutput, error)) (output core.ToolOutput, receipt protocol.ExecutionReceipt, err error) {
	name, args := call.Effective()
	receipt = protocol.ExecutionReceipt{ID: uuid.NewString(), Execution: protocol.ExecutionFromContext(ctx), CallID: call.ID, Tool: name, StartedAt: time.Now().UnixNano()}
	if input := core.JSONArgs(args); input != nil {
		receipt.ArgumentsHash = core.EvidenceHash(input)
	}
	panicked := false
	defer func() {
		if value := recover(); value != nil {
			panicked = true
			err = fmt.Errorf("panic: %v", value)
		}
		receipt.EndedAt = time.Now().UnixNano()
		receipt.Process, receipt.Artifact = output.Process, output.Artifact
		receipt.RawComplete = output.Process.OutputComplete && !output.Artifact.Incomplete
		receipt.OutputHash = core.OutputHash(output)
		receipt.Status = executionStatus(output, err)
		receipt.ErrorKind = classifyErrorKind(output, err)
		if panicked {
			receipt.Status = "unknown"
			receipt.ErrorKind = "error"
		}
		if err != nil {
			receipt.ErrorHash = core.EvidenceHash([]byte(err.Error()))
		}
	}()
	output, err = invoke()
	return
}

func executionStatus(output core.ToolOutput, err error) string {
	var permission core.PermissionError
	switch {
	case errors.As(err, &permission):
		return "blocked"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "cancelled"
	case err != nil:
		return "error"
	}
	switch output.Process.State {
	case "":
		return "success" // nil tool error only; process/business outcome unknown.
	case "exited":
		if !output.Process.ExitCodeKnown {
			return "unknown"
		}
		if output.Process.ExitCode != 0 {
			return "error"
		}
		return "success"
	case "killed", "timeout":
		return "cancelled"
	default:
		return "unknown"
	}
}

// classifyErrorKind maps tool failures to a closed, non-private enum so
// redacted history projections never leak raw error text or paths.
func classifyErrorKind(output core.ToolOutput, err error) string {
	var permission core.PermissionError
	switch {
	case errors.As(err, &permission):
		return "permission"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "cancelled"
	case err == nil:
		if output.Process.FailedExit() {
			return "nonzero_exit"
		}
		if output.Process.State == "killed" || output.Process.State == "timeout" {
			return "cancelled"
		}
		return ""
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "not found"), strings.Contains(lower, "no such file"):
		return "not_found"
	case strings.Contains(lower, "read before"), strings.Contains(lower, "modified since"), strings.Contains(lower, "conflict"):
		return "conflict"
	case strings.Contains(lower, "requires "), strings.Contains(lower, "require "), strings.Contains(lower, "must be"),
		strings.Contains(lower, "invalid "), strings.Contains(lower, "missing "), strings.Contains(lower, "unknown "):
		return "validation"
	default:
		return "error"
	}
}
