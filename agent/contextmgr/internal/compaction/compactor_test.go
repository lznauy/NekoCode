package compaction

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"nekocode/provider/types"
)

func TestSummarizeReplacesHistoryWithArchiveAndRecentMessages(t *testing.T) {
	var history []types.Message
	for i := 1; i <= 8; i++ {
		history = append(history,
			types.Message{Role: "user", Content: "question " + string(rune('0'+i))},
			types.Message{Role: "assistant", Content: "answer " + string(rune('0'+i))},
		)
	}
	budget := 64000
	s := New(func(msgs []types.Message, prev string) (string, error) {
		if len(msgs) == 0 {
			t.Fatal("expected messages to summarize")
		}
		return "<summary>This is a compacted project summary with enough detail to pass the quality floor.</summary>", nil
	}, 0)

	archive, recent, trimmed, err := s.Summarize(history, "", budget, nil)
	if err != nil {
		t.Fatalf("Summarize() error: %v", err)
	}
	if len(recent) >= 16 {
		t.Fatalf("messages were not replaced: got %d", len(recent))
	}
	if !strings.Contains(archive, "compacted project summary") {
		t.Fatalf("archive not updated: %q", archive)
	}
	if recent[0].Content != "question 6" {
		t.Fatalf("first kept message = %q, want question 6", recent[0].Content)
	}
	if trimmed != 10 {
		t.Fatalf("trimmed = %d, want 10", trimmed)
	}
}

func TestRecentStartIgnoresInternalRuntimeUserMessages(t *testing.T) {
	var history []types.Message
	for i := 1; i <= 8; i++ {
		history = append(history,
			types.Message{Role: "user", Content: fmt.Sprintf("question %d", i)},
			types.Message{Role: "user", Content: "runtime", Source: types.MessageSourceRuntimeContext},
			types.Message{Role: "user", Content: "data", Source: types.MessageSourceContextData},
			types.Message{Role: "assistant", Content: fmt.Sprintf("answer %d", i)},
		)
	}
	start := userTurnBoundary(history, 3)
	if got := history[start].Content; got != "question 6" {
		t.Fatalf("runtime snapshots counted as user turns: boundary=%d content=%q", start, got)
	}
}

func TestRuntimeEventIsSummaryEvidenceNotAUserTurn(t *testing.T) {
	history := []types.Message{
		{Role: "user", Content: "question 1"},
		{Role: "assistant", Content: "answer 1"},
		{Role: "user", Content: "question 2"},
		{Role: "user", Content: "rewind", Source: types.MessageSourceRuntimeEvent},
		{Role: "assistant", Content: "answer 2"},
		{Role: "user", Content: "question 3"},
	}
	if start := userTurnBoundary(history, 3); start != 0 {
		t.Fatalf("runtime event counted as a user turn: boundary=%d", start)
	}
	filtered := withoutInternalContext(history)
	if !slices.ContainsFunc(filtered, func(msg types.Message) bool {
		return msg.Source == types.MessageSourceRuntimeEvent
	}) {
		t.Fatal("runtime event was removed from summary evidence")
	}
}

func TestCompactionIncludesAttributedRoleHistory(t *testing.T) {
	msg := types.Message{Role: "user", Source: types.MessageSourceRoleHistory, Content: "attributed dialogue"}
	if got := withoutInternalContext([]types.Message{msg}); len(got) != 1 || got[0].Content != msg.Content {
		t.Fatal("compaction discarded attributed dialogue")
	}
}

func TestCompactionDoesNotArchiveRuntimeSnapshots(t *testing.T) {
	messages := []types.Message{
		{Role: "user", Content: "old request"},
		{Role: "user", Content: "old runtime", Source: types.MessageSourceRuntimeContext},
		{Role: "user", Content: "old data", Source: types.MessageSourceContextData},
		{Role: "assistant", Content: "old answer"},
	}
	filtered := withoutInternalContext(messages)
	if len(filtered) != 2 || filtered[0].Content != "old request" || filtered[1].Content != "old answer" {
		t.Fatalf("summarizable history retained runtime state: %+v", filtered)
	}
}

func TestCompactionKeepsOnlyLatestRuntimeSnapshotInActiveEpoch(t *testing.T) {
	messages := []types.Message{
		{Role: "user", Content: "request"},
		{Role: "user", Content: "runtime one", Source: types.MessageSourceRuntimeContext},
		{Role: "assistant", Content: "working"},
		{Role: "user", Content: "runtime two", Source: types.MessageSourceRuntimeContext},
	}
	recent := retainLatestRuntimeContext(messages)
	if len(recent) != 3 || recent[len(recent)-1].Content != "runtime two" {
		t.Fatalf("runtime snapshots were not collapsed to latest: %+v", recent)
	}
}

func TestCompactionDropsTransientHintsWithoutRuntimeSnapshot(t *testing.T) {
	messages := []types.Message{
		{Role: "user", Content: "request"},
		{Role: "user", Content: "hint", Source: types.MessageSourceHint},
		{Role: "assistant", Content: "working"},
	}
	recent := retainLatestRuntimeContext(messages)
	if len(recent) != 2 || recent[0].Content != "request" || recent[1].Content != "working" {
		t.Fatalf("transient hint survived compaction cleanup: %+v", recent)
	}
}

func TestCompactionThresholdScalesWithContextWindow(t *testing.T) {
	compactor := New(nil, 0)
	if got := compactor.Threshold(64_000); got != 51_200 {
		t.Fatalf("64k compaction threshold = %d, want 51200", got)
	}
	if got := compactor.Threshold(1_000_000); got != 800_000 {
		t.Fatalf("1m compaction threshold = %d, want 800000", got)
	}

	compactor = New(nil, 65)
	if got := compactor.Threshold(1_000_000); got != 650_000 {
		t.Fatalf("custom compaction threshold = %d, want 650000", got)
	}
}

func TestSummarizeRefusesInputBeyondSummarizerWindow(t *testing.T) {
	var history []types.Message
	// 40 user/assistant turns with long bodies: far beyond a 16K window.
	for i := 1; i <= 40; i++ {
		history = append(history,
			types.Message{Role: "user", Content: fmt.Sprintf("question %d %s", i, strings.Repeat("x", 2000))},
			types.Message{Role: "assistant", Content: fmt.Sprintf("answer %d %s", i, strings.Repeat("y", 2000))},
		)
	}
	s := New(func([]types.Message, string) (string, error) {
		t.Fatal("summarizer must not be called when the input cannot fit its window")
		return "", nil
	}, 0)
	s.ModelWindow = 16384

	_, _, _, err := s.Summarize(history, strings.Repeat("archive ", 16000), 64000, nil)
	if err == nil {
		t.Fatal("oversized summary input was not refused")
	}
	if !strings.Contains(err.Error(), "16384") {
		t.Fatalf("error lacks window or guidance: %v", err)
	}
}

func TestSummarizeAllowsInputWithinSummarizerWindow(t *testing.T) {
	var history []types.Message
	for i := 1; i <= 8; i++ {
		history = append(history,
			types.Message{Role: "user", Content: "question " + string(rune('0'+i))},
			types.Message{Role: "assistant", Content: "answer " + string(rune('0'+i))},
		)
	}
	s := New(func([]types.Message, string) (string, error) {
		return "<summary>A summary long enough to clear the quality floor check.</summary>", nil
	}, 0)
	s.ModelWindow = 64000

	_, recent, _, err := s.Summarize(history, "", 64000, nil)
	if err != nil {
		t.Fatalf("in-window summary failed: %v", err)
	}
	if len(recent) == 0 {
		t.Fatal("no recent messages kept")
	}
}

func TestSummarizeKeepsArchiveWhenPrefixContainsOnlyRuntimeData(t *testing.T) {
	history := []types.Message{{Role: "user", Source: types.MessageSourceRuntimeContext, Content: "old environment"}}
	for _, text := range []string{"first", "second", "third"} {
		history = append(history, types.Message{Role: "user", Content: text})
	}
	calls := 0
	c := New(func([]types.Message, string) (string, error) {
		calls++
		return "<summary>replacement</summary>", nil
	}, 80)
	archive, recent, trimmed, err := c.Summarize(history, "original archive", 64000, nil)
	if err != nil || archive != "original archive" || calls != 0 || trimmed != 1 || len(recent) != 3 {
		t.Fatalf("archive=%q calls=%d trimmed=%d recent=%d err=%v", archive, calls, trimmed, len(recent), err)
	}
}

func TestAutoCompactionThresholdForLargeWindow(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	// Half of any positive window is representable.
	if got := New(nil, 50).Threshold(maxInt); got != maxInt/2 {
		t.Errorf("threshold=%d, want %d", got, maxInt/2)
	}
}

func TestCompactsLongHistoryWithFewUserTurns(t *testing.T) {
	for _, turns := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(turns), func(t *testing.T) {
			called := false
			s := New(func([]types.Message, string) (string, error) {
				called = true
				return "<summary>The user's original task and the completed investigation are preserved here.</summary>", nil
			}, 80)
			var history []types.Message
			for i := 0; i < turns; i++ {
				history = append(history, types.Message{Role: "user", Content: "task"})
				for j := 0; j < 8; j++ {
					id := fmt.Sprintf("call-%d-%d", i, j)
					history = append(history,
						types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: id}}},
						types.Message{Role: "tool", ToolCallID: id, Content: strings.Repeat("evidence ", 500)},
						types.Message{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: "notification"})
				}
			}
			archive, recent, trimmed, err := s.Summarize(history, "", 6000, nil)
			if err != nil || !called || trimmed <= 0 || archive == "" {
				t.Fatalf("called=%v trimmed=%d err=%v", called, trimmed, err)
			}
			calls := map[string]bool{}
			for _, msg := range recent {
				for _, call := range msg.ToolCalls {
					calls[call.ID] = true
				}
				if msg.Role == "tool" && !calls[msg.ToolCallID] {
					t.Fatalf("orphaned result %s", msg.ToolCallID)
				}
			}
		})
	}
}

func TestShortTurnCompactionPreservesParallelToolExchange(t *testing.T) {
	history := []types.Message{
		{Role: "user", Content: "original task"},
		{Role: "assistant", Content: strings.Repeat("older work ", 3000)},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "a"}, {ID: "b"}}},
		{Role: "tool", ToolCallID: "a", Content: "first result"},
		{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: "interrupt"},
		{Role: "tool", ToolCallID: "b", Content: "second result"},
	}
	s := New(nil, 80)
	start := s.RecentStart(history, 6000)
	if start != 2 {
		t.Fatalf("boundary=%d, want complete parallel exchange at 2", start)
	}
	// Unanswered tool calls must also remain in active history.
	start = s.RecentStart(history[:5], 6000)
	if start != 2 {
		t.Fatalf("pending exchange boundary=%d, want 2", start)
	}
}

func TestShortHistoryRetainsUserTurns(t *testing.T) {
	s := New(nil, 80)
	history := []types.Message{{Role: "user", Content: "task"}, {Role: "assistant", Content: "working"}, {Role: "user", Source: types.MessageSourceRuntimeEvent, Content: "notification"}}
	if start := s.RecentStart(history, 6000); start != 0 {
		t.Fatalf("short history boundary=%d", start)
	}
}
