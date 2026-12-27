package contextmgr

import (
	"fmt"
	"slices"
	"strings"

	"nekocode/agent/contextmgr/token"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

const (
	maxUserHistoryTokens      = 16384
	maxSingleUserRequestBytes = 4096
	userHistoryHeader         = "[Verbatim User Requests — chronological; newer requests supersede older ones]"
)

func userHistoryBudget(window, remaining int) int {
	if remaining <= 0 {
		return 0
	}
	effective := token.EffectiveWindow(window)
	return min(maxUserHistoryTokens, effective/8, remaining/3)
}

// mergePreservedUserRequests appends public user messages trimmed during
// compaction onto previously preserved verbatim user requests, retaining the
// newest chronological entries that fit within budget.
func mergePreservedUserRequests(existing []string, history, recent []types.Message, window, remaining int) []string {
	budget := userHistoryBudget(window, remaining)
	if budget <= 0 {
		return nil
	}
	allUsers := collectPublicUserTexts(history)
	keptUsers := len(collectPublicUserTexts(recent))
	trimmedCount := max(0, len(allUsers)-keptUsers)
	combined := make([]string, 0, len(existing)+trimmedCount)
	appendUnique := func(text string) {
		text = core.LimitOutput(text, maxSingleUserRequestBytes)
		if len(combined) > 0 && combined[len(combined)-1] == text {
			return
		}
		combined = append(combined, text)
	}
	for _, text := range existing {
		if text = strings.TrimSpace(text); text != "" {
			appendUnique(text)
		}
	}
	for _, text := range allUsers[:trimmedCount] {
		appendUnique(text)
	}
	if len(combined) == 0 {
		return nil
	}
	// Keep newest entries first so requirement changes always supersede older ones.
	var kept []string
	for i := len(combined) - 1; i >= 0; i-- {
		candidate := append([]string{combined[i]}, kept...)
		msg := userHistoryMessage(candidate)
		if token.EstimateTokens([]types.Message{msg})+8 > budget {
			continue
		}
		kept = candidate
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

func collectPublicUserTexts(msgs []types.Message) []string {
	var out []string
	for _, m := range msgs {
		if !m.IsPublicUserInput() {
			continue
		}
		if text := strings.TrimSpace(m.Content); text != "" {
			out = append(out, text)
		}
	}
	return out
}

func userHistoryMessage(requests []string) types.Message {
	if len(requests) == 0 {
		return types.Message{}
	}
	var b strings.Builder
	b.WriteString(userHistoryHeader)
	for i, req := range requests {
		fmt.Fprintf(&b, "\n%d. %s", i+1, req)
	}
	return types.Message{
		Role:    "user",
		Source:  types.MessageSourceUserHistory,
		Content: b.String(),
	}
}

func cloneStrings(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return slices.Clone(s)
}
