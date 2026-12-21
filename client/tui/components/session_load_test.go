package components

import (
	"strings"
	"testing"

	"nekocode/client/tui/components/message"
	"nekocode/client/tui/styles"
)

func TestReplaceHistoryWindowPreservesHistoryAndClearsProcessing(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewMessages(100, 30, &sty)
	m.AddMessage(message.ChatMessage{Role: "user", Content: "old"})
	m.SetProcessing(true)
	m.Follow = false
	history := []message.ChatMessage{{Role: "user", Content: "question"}, {Role: "assistant", Content: "answer", Reasoning: "reason"}, {Role: "system", Content: "notice"}}
	m.ReplaceHistoryWindow(history, 0, len(history), len(history), false, false)
	if m.Len() != len(history) || m.Processing || m.processingItem != nil || !m.Follow || !m.AtBottom() {
		t.Fatal("history/processing/scroll state incorrect")
	}
	rendered := m.Render()
	if strings.Contains(rendered, "old") || !strings.Contains(rendered, "question") || !strings.Contains(rendered, "answer") || !strings.Contains(rendered, "notice") {
		t.Fatalf("restored content: %s", rendered)
	}
	m.ReplaceHistoryWindow(nil, 0, 0, 0, false, false)
	if m.Len() != 0 || !m.AtBottom() {
		t.Fatal("empty restore retained history")
	}
}
