package transcript

import (
	"strconv"
	"strings"

	"nekocode/client/tui/components/block"
	"nekocode/protocol"
)

// A shell command can exit unsuccessfully even when the tool itself returned
// normally. Only the last execution matters after an approved retry.
func ShellFailure(output string, isError bool, executions []protocol.ExecutionReceipt, skipped protocol.ToolNonExecution) block.ShellFailure {
	if len(executions) > 0 {
		last := executions[len(executions)-1]
		switch {
		case last.Process.FailedExit():
			return block.ShellNonzero
		case last.Status == "blocked":
			return block.ShellDenied
		case isError || last.Status == "error" || last.Status == "cancelled":
			return block.ShellOther
		default:
			return block.ShellOK
		}
	}
	if skipped.Outcome == "blocked" && skipped.Stage == "permission" {
		return block.ShellDenied
	}
	if isError {
		// Previous display records only retained the host's error text.
		if skipped.Stage == "" && (strings.HasPrefix(output, "denied by rule shell(") || strings.HasPrefix(output, "denied by rule shell:") || strings.HasPrefix(output, "permission denied by user;")) {
			return block.ShellDenied
		}
		return block.ShellOther
	}
	// Older records lack receipts. Only recognize the leading status pair.
	if strings.HasPrefix(output, "task: ") {
		_, output, _ = strings.Cut(output, "\n")
	}
	state, rest, _ := strings.Cut(output, "\n")
	line, _, _ := strings.Cut(rest, "\n")
	if raw, ok := strings.CutPrefix(line, "exit_code: "); ok {
		if code, err := strconv.Atoi(raw); err == nil && code != 0 {
			switch state {
			case "status: failed":
				return block.ShellNonzero
			case "status: killed", "status: timeout":
				return block.ShellOther
			}
		}
	}
	return block.ShellOK
}
