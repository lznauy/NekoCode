package contextmgr

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"nekocode/agent/decision"
	logger "nekocode/internal/logging"
	textutil "nekocode/internal/text"
	"nekocode/provider/types"
)

// pruneStaleToolResults consults the optional ToolPruner for every tool
// result — and substantial plain assistant message — that compaction would
// summarize, replacing low-relevance content with a one-line placeholder.
// Tool-call records stay intact so provider message pairing remains valid.
// Recent messages (per the compactor's own retention boundary) are never
// pruned. Any unavailable judgment keeps the original content.
func (m *Manager) pruneStaleToolResults(ctx context.Context, history []types.Message, keepStart int) []types.Message {
	m.usageMu.RLock()
	pruner := m.toolPruner
	m.usageMu.RUnlock()
	prefix := history[:keepStart]
	if pruner == nil || keepStart == 0 {
		return prefix
	}
	// Resolve names in the same exchange as each result; providers may
	// reuse an ID in later turns.
	toolNames, _ := settledWorkingSetResults(prefix)
	resultIdx := make([]int, 0, 16)
	var candidates []decision.Candidate
	for i := range prefix {
		msg := &prefix[i]
		var tool string
		switch {
		case msg.Role == "tool":
			tool = toolNames[i]
			if tool == "" || strings.TrimSpace(msg.Content) == "" {
				continue
			}
		case msg.Role == "assistant" && len(msg.ToolCalls) == 0:
			// Plain assistant narration carries no pairing constraint, so it
			// can be placeholdered like a tool result when it lost relevance.
			tool = assistantCandidate
		default:
			continue
		}
		head := textutil.TruncateByRune(msg.Content, 240)
		if msg.Role == "assistant" && utf8.RuneCountInString(head) < minAssistantPruneRunes {
			continue
		}
		candidates = append(candidates, decision.Candidate{Tool: tool, Head: head})
		resultIdx = append(resultIdx, i)
	}
	if len(candidates) == 0 {
		return prefix
	}

	pruned, ok := pruner.PruneTools(ctx, goalFromHistory(history), candidates)
	if !ok || len(pruned) != len(candidates) {
		return prefix
	}
	out := prefix
	prunedCount := 0
	for j, i := range resultIdx {
		if !pruned[j] {
			continue
		}
		if prunedCount == 0 {
			out = append([]types.Message(nil), prefix...)
		}
		label := "tool result"
		if candidates[j].Tool == assistantCandidate {
			label = "assistant message"
		}
		out[i].Content = fmt.Sprintf("[pruned stale %s: %s]", label, candidates[j].Head)
		prunedCount++
	}
	if prunedCount > 0 {
		logger.Log("compaction: relevance pruner replaced %d of %d old messages", prunedCount, len(candidates))
	}
	return out
}

// goalFromHistory builds the decision goal: the most recent real user turn
// plus the heads of the most recent tool results, so the pruner judges old
// content against what the task has actually been touching — not just the
// literal request text.
func goalFromHistory(history []types.Message) string {
	var goal string
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].IsConversationUser() && strings.TrimSpace(history[i].Content) != "" {
			goal = truncateRunes(history[i].Content, 1000)
			break
		}
	}
	var heads []string
	for i := len(history) - 1; i >= 0 && len(heads) < 3; i-- {
		msg := &history[i]
		if msg.ToolCallID == "" || strings.TrimSpace(msg.Content) == "" {
			continue
		}
		heads = append(heads, "- "+truncateRunes(msg.Content, 120))
	}
	if len(heads) > 0 {
		goal += "\n\nRecent tool results:\n" + strings.Join(heads, "\n")
	}
	return goal
}

func truncateRunes(s string, n int) string {
	return strings.TrimSpace(textutil.TruncateByRune(strings.TrimSpace(s), n))
}
