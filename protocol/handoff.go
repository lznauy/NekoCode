package protocol

import (
	"fmt"
	"strings"
)

// ValidateHandoff checks the worker's complete or actionable partial report.
func ValidateHandoff(outcome, next string, unfinished []string) error {
	if len(next) > 1024 {
		return fmt.Errorf("next_action exceeds 1024 bytes")
	}
	switch outcome {
	case "complete":
		if len(unfinished) != 0 {
			return fmt.Errorf("complete handoff cannot contain unfinished work")
		}
	case "continue", "blocked", "decision":
		if strings.TrimSpace(next) == "" || len(unfinished) == 0 {
			return fmt.Errorf("non-complete handoff requires next_action and unfinished work")
		}
	default:
		return fmt.Errorf("outcome must be complete, continue, blocked or decision")
	}
	return nil
}
