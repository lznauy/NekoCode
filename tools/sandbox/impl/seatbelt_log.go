package impl

import (
	"fmt"
	"strconv"
	"strings"
)

const maxRecordedSandboxViolations = 8

// parseSeatbeltViolations extracts deduplicated kernel Seatbelt denial
// summaries from `log show --style compact` output. When runID is non-empty,
// only log lines carrying that run's unique SBPL `(with message "<runID>")`
// marker are accepted, eliminating cross-talk between concurrent sandboxes
// while still capturing denials from forked descendant processes.
func parseSeatbeltViolations(logOutput, runID string, pid int) []string {
	if strings.TrimSpace(logOutput) == "" {
		return nil
	}
	pidToken := ""
	if pid > 0 {
		pidToken = fmt.Sprintf("(%d)", pid)
	}
	seen := make(map[string]struct{})
	var exact []string
	var all []string
	for line := range strings.SplitSeq(logOutput, "\n") {
		if runID != "" && !strings.Contains(line, runID) {
			continue
		}
		idx := strings.Index(line, "Sandbox:")
		if idx < 0 {
			continue
		}
		msg := strings.TrimSpace(line[idx+len("Sandbox:"):])
		if !strings.Contains(msg, " deny") {
			continue
		}
		summary := compactSeatbeltViolation(msg, runID)
		if summary == "" {
			continue
		}
		if _, dup := seen[summary]; dup {
			continue
		}
		seen[summary] = struct{}{}
		if runID != "" {
			if len(all) < maxRecordedSandboxViolations {
				all = append(all, summary)
			}
			continue
		}
		if pidToken != "" && strings.Contains(msg, pidToken) {
			if len(exact) < maxRecordedSandboxViolations {
				exact = append(exact, summary)
			}
		}
		if len(all) < maxRecordedSandboxViolations {
			all = append(all, summary)
		}
	}
	if runID == "" && len(exact) > 0 {
		return exact
	}
	return all
}

// compactSeatbeltViolation trims the leading process(pid) prefix and trailing
// runID tag so duplicate denials across forked child PIDs collapse into a
// concise, readable summary such as `deny(1) file-write-create /repo/.git/hooks/evil`.
func compactSeatbeltViolation(msg, runID string) string {
	denyIdx := strings.Index(msg, "deny")
	if denyIdx < 0 {
		return ""
	}
	summary := strings.TrimSpace(msg[denyIdx:])
	if runID != "" {
		summary = strings.TrimSpace(strings.TrimSuffix(summary, runID))
	}
	return summary
}

func seatbeltLogWindowSeconds(elapsedSeconds int) string {
	if elapsedSeconds < 2 {
		elapsedSeconds = 2
	}
	if elapsedSeconds > 60 {
		elapsedSeconds = 60
	}
	return strconv.Itoa(elapsedSeconds) + "s"
}
