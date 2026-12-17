package history

import (
	"strings"
	"testing"

	"nekocode/client/tui/components/message"
	controlruntime "nekocode/runtime"
)

func TestTransientTurnsEvictOldestAndSkipOversizedOutput(t *testing.T) {
	m := &Model{Paging: true}
	for i := 0; i < 40; i++ {
		m.turnHistoryAfter = i
		m.Retain(message.ChatMessage{Role: "assistant", Content: "short"})
	}
	if len(m.transientTurns) != maxTransientTurns || m.transientTurns[0].after != 8 {
		t.Fatal("oldest temporary turns were not evicted")
	}
	m.Retain(message.ChatMessage{Role: "assistant", Content: strings.Repeat("x", maxTransientBytes)})
	if (m.refreshTurn == nil || !m.refreshTurn.omitted) || len(m.transientTurns) != maxTransientTurns {
		t.Fatal("oversized output retained or erased bounded history")
	}
	m.Retain(message.ChatMessage{Role: "assistant", Content: "latest"})
	if m.transientTurns[len(m.transientTurns)-1].assistant.Content != "latest" {
		t.Fatal("latest temporary output was lost")
	}
}

func TestOversizedUncommittedTurnDoesNotDonateTelemetry(t *testing.T) {
	m := &Model{Paging: true}
	m.Retain(message.ChatMessage{Role: "assistant", Content: strings.Repeat("x", maxTransientBytes)})
	telemetry := &controlruntime.MetricsSnapshot{TurnTotal: 1234}
	history, _ := withCompletedTurns(controlruntime.SessionHistoryWindow{Before: 1, End: 1, Messages: []controlruntime.DisplayMessage{{Role: "assistant", Content: "old answer", Sequence: 1}}}, m.transientTurns, m.refreshTurn, telemetry)
	if len(history) != 1 || history[0].Telemetry != nil {
		t.Fatal("oversized uncommitted turn donated usage to old answer")
	}
}

func TestUnpersistedRepeatedTurnIsNotMistakenForOldTurn(t *testing.T) {
	turn := &completedTurn{input: "same question", after: 2, assistant: message.ChatMessage{Role: "assistant", Content: "same answer"}}
	history := []controlruntime.DisplayMessage{{Sequence: 1, Role: "user", Content: "same question"}, {Sequence: 2, Role: "assistant", Content: "same answer"}}
	got, _ := withCompletedTurns(controlruntime.SessionHistoryWindow{Messages: history, Before: 1, End: 2}, []*completedTurn{turn}, turn, nil)
	if len(got) != 4 {
		t.Fatalf("repeated unpersisted turn was deduplicated: %d messages", len(got))
	}
	persisted := []controlruntime.DisplayMessage{{Sequence: 1, Role: "user", Content: "same question"}, {Sequence: 2, Role: "assistant", Content: "same answer"}, {Sequence: 3, Role: "user", Content: "same question"}, {Sequence: 4, Role: "assistant", Content: "same answer"}}
	if got, _ := withCompletedTurns(controlruntime.SessionHistoryWindow{Messages: persisted, Before: 1, End: 4}, []*completedTurn{turn}, turn, nil); len(got) != 4 {
		t.Fatalf("persisted repeated turn duplicated: %d messages", len(got))
	}
}

func TestTransientTurnsKeepOrderAcrossGroupedHistoryWindow(t *testing.T) {
	failed := &completedTurn{input: "failed question", after: 209, assistant: message.ChatMessage{Role: "assistant", Content: "quota error"}}
	success := &completedTurn{input: "next question", after: 209, assistant: message.ChatMessage{Role: "assistant", Content: "next answer"}}
	page := controlruntime.SessionHistoryWindow{Before: 111, End: 214, Messages: []controlruntime.DisplayMessage{{Role: "assistant", Content: "older grouped tools", Sequence: 209}, {Role: "user", Content: "next question", Sequence: 210}, {Role: "assistant", Content: "next answer", Sequence: 214}}}
	history, pending := withCompletedTurns(page, []*completedTurn{failed, success}, success, nil)
	if len(history) != 5 || history[1].Content != "failed question" || history[2].Content != "quota error" || history[3].Content != "next question" {
		t.Fatalf("transient turn inserted at the wrong raw boundary: %+v", history)
	}
	if len(pending) != 1 || pending[0].input != failed.input || pending[0].after != failed.after || pending[0].before != 210 {
		t.Fatal("confirmed completion was not retired or failed turn was dropped")
	}
	older := controlruntime.SessionHistoryWindow{Before: 1, End: 100, Messages: []controlruntime.DisplayMessage{{Role: "assistant", Content: "old page", Sequence: 100}}}
	history, pending = withCompletedTurns(older, pending, nil, nil)
	if len(history) != 1 || len(pending) != 1 {
		t.Fatal("off-page transient turn leaked into older history or was forgotten")
	}
}

func TestTransientTurnDoesNotReuseFollowingConfirmedAnswer(t *testing.T) {
	for _, answer := range []string{"quota error", "successful answer"} {
		t.Run(answer, func(t *testing.T) {
			failed := &completedTurn{input: "repeat question", after: 2, assistant: message.ChatMessage{Role: "assistant", Content: "quota error"}}
			success := &completedTurn{input: "repeat question", after: 2, assistant: message.ChatMessage{Role: "assistant", Content: answer}}
			page := controlruntime.SessionHistoryWindow{Before: 1, End: 4, Messages: []controlruntime.DisplayMessage{{Role: "user", Content: "old question", Sequence: 1}, {Role: "assistant", Content: "old answer", Sequence: 2}, {Role: "user", Content: "repeat question", Sequence: 3}, {Role: "assistant", Content: answer, Sequence: 4}}}
			history, pending := withCompletedTurns(page, []*completedTurn{failed, success}, success, nil)
			for n := 0; n < 3; n++ {
				if len(history) != 6 || len(pending) != 1 {
					t.Fatalf("merge %d lost a distinct repeated turn", n)
				}
				if history[2].Content != "repeat question" || history[3].Content != "quota error" || history[4].Content != "repeat question" || history[5].Content != answer {
					t.Fatalf("merge %d reordered repeated turns", n)
				}
				history, pending = withCompletedTurns(page, pending, success, nil)
			}
		})
	}
}

func TestTransientAnswerAtStartOfPageKeepsPersistedInput(t *testing.T) {
	turn := &completedTurn{input: "failed question", after: 2, before: 4, assistant: message.ChatMessage{Role: "assistant", Content: "quota error"}}
	page := controlruntime.SessionHistoryWindow{Before: 3, End: 4, Messages: []controlruntime.DisplayMessage{{Role: "user", Content: "failed question", Sequence: 3}, {Role: "user", Content: "next question", Sequence: 4}}}
	history, pending := withCompletedTurns(page, []*completedTurn{turn}, turn, nil)
	if len(history) != 3 || history[0].Content != "failed question" || history[1].Content != "quota error" || history[2].Content != "next question" || len(pending) != 1 {
		t.Fatalf("page-start input lost its transient answer: %+v", history)
	}
}
