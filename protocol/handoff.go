package protocol

import (
	"fmt"
	"strings"
)

// ValidateHandoff checks the worker's complete or actionable partial report.
func ValidateHandoff(outcome, next string, unfinished []string) error {
	_, err := ValidateHandoffFields(outcome, next, unfinished)
	return err
}

// ValidateHandoffFields also identifies which fields the worker may correct.
func ValidateHandoffFields(outcome, next string, unfinished []string) ([]string, error) {
	if len(next) > 1024 {
		return []string{"next_action"}, fmt.Errorf("next_action exceeds 1024 bytes")
	}
	switch outcome {
	case "complete":
		if len(unfinished) != 0 {
			return []string{"outcome", "next_action", "unfinished"}, fmt.Errorf("complete handoff cannot contain unfinished work")
		}
	case "continue", "blocked", "decision":
		var missing []string
		if strings.TrimSpace(next) == "" {
			missing = append(missing, "next_action")
		}
		if len(unfinished) == 0 {
			missing = append(missing, "unfinished")
		}
		if len(missing) != 0 {
			return missing, fmt.Errorf("non-complete handoff requires next_action and unfinished work")
		}
		for _, item := range unfinished {
			if strings.TrimSpace(item) == "" {
				return []string{"unfinished"}, fmt.Errorf("unfinished work must contain only non-empty items")
			}
		}
	default:
		return []string{"outcome"}, fmt.Errorf("outcome must be complete, continue, blocked or decision")
	}
	return nil, nil
}
