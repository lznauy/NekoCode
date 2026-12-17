package history

import (
	"encoding/json"
	"slices"
	"strings"

	"nekocode/client/tui/components/message"
	"nekocode/client/tui/internal/transcript"
	controlruntime "nekocode/runtime"
)

type completedTurn struct {
	retainedBytes int
	omitted       bool
	input         string
	after         int // last known raw sequence before the run
	before        int // first confirmed sequence of a later turn, exclusive
	assistant     message.ChatMessage
}

// Temporary output is a bounded fallback for providers that do not commit a turn.
// The normal transcript remains the source of durable, paginated history.
const maxTransientTurns = 32
const maxTransientBytes = 2 << 20

func (m *Model) Retain(assistant message.ChatMessage) {
	m.refreshTurn = nil
	if !m.Paging {
		return
	}
	// A lightweight marker prevents this turn donating usage to an older
	// answer when its oversized output cannot be retained.
	m.refreshTurn = &completedTurn{omitted: true}
	encoded, err := json.Marshal(assistant)
	if err != nil {
		return
	}
	size := len(encoded) + len(m.Input) + 512
	if size > maxTransientBytes {
		return
	}
	turn := &completedTurn{input: m.Input, after: m.turnHistoryAfter, assistant: assistant, retainedBytes: size}
	turns := append(m.transientTurns, turn)
	total, start := 0, len(turns)
	for start > 0 && len(turns)-start < maxTransientTurns {
		size := turns[start-1].retainedBytes
		if total+size > maxTransientBytes {
			break
		}
		total += size
		start--
	}
	// Copy to release references to evicted answers and tool output.
	m.transientTurns = append([]*completedTurn(nil), turns[start:]...)
	m.refreshTurn = turn
}

// Providers can return a visible failure without committing the turn. Merge
// those UI-only turns at their raw boundary, and retire only confirmed records.
func withCompletedTurns(page controlruntime.SessionHistoryWindow, turns []*completedTurn, current *completedTurn, telemetry *controlruntime.MetricsSnapshot) ([]message.ChatMessage, []*completedTurn) {
	history := transcript.Restore(page.Messages)
	if (current == nil || !current.omitted) && !slices.Contains(turns, current) {
		history = transcript.WithTurnTelemetry(history, telemetry)
	}
	if len(turns) == 0 {
		return history, nil
	}

	// Later turns claim matching records first, so a repeated prompt cannot
	// make an earlier, failed turn disappear. Worker snapshots share pointers.
	type insertion struct {
		input  string
		answer *message.ChatMessage
	}
	byPosition := make(map[int][]insertion)
	var remaining []*completedTurn
	used := make([]bool, len(history))
	nextInput := 0
	for _, turn := range slices.Backward(turns) {
		limit := turn.before
		if nextInput > turn.after && (limit == 0 || nextInput < limit) {
			limit = nextInput
		}
		input, answer := -1, -1
		if page.End > turn.after {
			input, answer = turn.match(history, used, limit)
		}
		if input >= 0 {
			used[input] = true
			nextInput = history[input].Sequence
		}
		if answer >= 0 {
			used[answer] = true
			if turn == current {
				history[answer].Telemetry = telemetry
			}
			continue
		}
		if limit != turn.before {
			bounded := *turn
			bounded.before = limit
			turn = &bounded
		}
		remaining = append(remaining, turn)
		if pos := turn.position(page, history, input); pos >= 0 {
			add := insertion{answer: &turn.assistant}
			if input < 0 {
				add.input = turn.input
			}
			byPosition[pos] = append(byPosition[pos], add)
		}
	}
	slices.Reverse(remaining)
	if len(byPosition) == 0 {
		return history, remaining
	}
	out := make([]message.ChatMessage, 0, len(history)+len(remaining)*2)
	for i := 0; i <= len(history); i++ {
		for _, add := range slices.Backward(byPosition[i]) {
			if add.input != "" {
				out = append(out, message.ChatMessage{Role: "user", Content: add.input})
			}
			out = append(out, *add.answer)
		}
		if i < len(history) {
			out = append(out, history[i])
		}
	}
	return out, remaining
}

// A normal reply must follow its input and precede the next visible user.
// Coordinator replies can have a hidden input and are matched by sequence.
func (turn *completedTurn) match(history []message.ChatMessage, used []bool, limit int) (input, answer int) {
	inRange := func(seq int) bool { return seq > turn.after && (limit == 0 || seq < limit) }
	input, answer = -1, -1
	if turn.input != "" {
		for i := len(history) - 1; i >= 0; i-- {
			msg := &history[i]
			if msg.Role == "user" && !used[i] && inRange(msg.Sequence) && msg.Content == turn.input {
				input = i
				break
			}
		}
		if input < 0 {
			return input, answer
		}
	}
	content := strings.TrimSpace(turn.assistant.RenderedContent)
	if content == "" {
		content = strings.TrimSpace(turn.assistant.Content)
	}
	for i := input + 1; i < len(history); i++ {
		msg := &history[i]
		if input >= 0 && msg.Role == "user" {
			break
		}
		if msg.Role == "assistant" && !used[i] && inRange(msg.Sequence) && strings.Contains(msg.Content, content) {
			answer = i
		}
	}
	return input, answer
}

func (turn *completedTurn) position(page controlruntime.SessionHistoryWindow, history []message.ChatMessage, input int) int {
	anchor := turn.after
	if input >= 0 {
		anchor = history[input].Sequence
	}
	if anchor > page.End || (page.Before > 1 && anchor < page.Before) {
		return -1
	}
	if input >= 0 {
		for i := input + 1; i < len(history); i++ {
			if history[i].Role == "user" {
				return i
			}
		}
	} else if anchor < page.End {
		for i, msg := range page.Messages {
			if msg.Sequence > anchor {
				return i
			}
		}
		// A UI-only telemetry row has no raw sequence and follows the page.
		return len(page.Messages)
	}
	return len(history)
}
