package subagent

import (
	"fmt"
	"nekocode/bot/provider/types"
	"strings"
)

func handoffOutcomeSchema() types.Property {
	return types.Property{Type: "string", Enum: []string{"complete", "continue", "blocked", "decision"}, Description: "Scheduling, not quality. complete requires unfinished=[]. continue=more scoped work; blocked=missing prerequisite; decision=coordinator choice. Requires unfinished and next_action. Blocked/decision bypass batching."}
}
func parseHandoffOutcome(args map[string]any) (string, string, error) {
	outcome, ok := args["outcome"].(string)
	if !ok || outcome == "" {
		return "", "", fmt.Errorf("outcome must be a nonempty string")
	}
	next := ""
	if raw, ok := args["next_action"]; ok {
		var valid bool
		next, valid = raw.(string)
		if !valid || len(next) > 1024 {
			return "", "", fmt.Errorf("next_action must be a string of at most 1024 bytes")
		}
		next = strings.TrimSpace(next)
	}
	return outcome, next, nil
}
