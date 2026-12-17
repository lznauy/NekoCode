package app

import (
	"fmt"
	"strings"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/provider/types"
)

func TestHistoryPageDurablePendingToolBoundaries(t *testing.T) {
	history := []types.Message{
		{Role: "user", Content: "1"},
		{Role: "assistant", Content: "2", ReasoningContent: "thinking", ToolCalls: []types.ToolCall{{ID: "a", Function: types.FunctionCall{Name: "shell", Arguments: "{}"}}}},
		{Role: "tool", Content: "3", ToolCallID: "a"},
		{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: "notice"},
		{Role: "tool", Content: "4", ToolCallID: "a"},
		{Role: "assistant", Content: "5", ReasoningContent: "thinking", ToolCalls: []types.ToolCall{{ID: "b", Function: types.FunctionCall{Name: "shell", Arguments: "{}"}}}},
		{Role: "tool", Content: "6", ToolCallID: "b"},
		{Role: "assistant", Content: "7"},
	}
	for split := 0; split <= len(history); split++ {
		t.Run(fmt.Sprintf("split%d", split), func(t *testing.T) {
			b := newPersistTestBot(t)
			if split > 0 {
				b.sessions.ctxMgr.Restore(contextmgr.ManagerSnapshot{Messages: history[:split], Transcript: history[:split]})
				if err := b.saveSession(); err != nil {
					t.Fatal(err)
				}
			}
			b.sessions.ctxMgr.Restore(contextmgr.ManagerSnapshot{Messages: history, Transcript: history[split:], TranscriptBase: split, TranscriptLazy: true})
			sequences := []int{8, 2, 5, 2}
			records, err := b.HistoryRecords(b.CurrentSessionID(), sequences)
			if err != nil {
				t.Fatal(err)
			}
			for _, seq := range sequences {
				if msg, ok := records[seq]; !ok || msg.Role != history[seq-1].Role || msg.Content != history[seq-1].Content {
					t.Fatalf("split %d sequence %d: %+v", split, seq, msg)
				}
			}
			if _, err := b.HistoryRecords(b.CurrentSessionID(), []int{1, len(history) + 1}); err == nil {
				t.Fatal("accepted out-of-range transcript position")
			}
			for end := 1; end <= len(history); end++ {
				for limit := 1; limit <= 4; limit++ {
					p, err := b.HistoryPage(end+1, limit, 1<<20)
					if err != nil {
						t.Fatalf("end%d limit%d: %v", end, limit, err)
					}
					first := max(1, end-limit+1)
					if p.Before != first || p.End != end {
						t.Fatalf("end%d limit%d wrong cursor: %+v", end, limit, p)
					}
					raw := p.Messages
					expectedCallID := history[first-1].ToolCallID
					if history[first-1].Source == types.MessageSourceRuntimeEvent {
						expectedCallID = "a"
					}
					if expectedCallID != "" {
						if len(raw) == 0 || raw[0].Role != "assistant" || len(raw[0].ToolCalls) != 1 || raw[0].ToolCalls[0].ID != expectedCallID {
							t.Fatalf("end%d limit%d missing owner: %+v", end, limit, p)
						}
						if raw[0].ReasoningContent != "" {
							t.Fatalf("end%d limit%d repeated owner reasoning", end, limit)
						}
						raw = raw[1:]
					}
					if len(raw) != end-first+1 {
						t.Fatalf("end%d limit%d wrong count: %+v", end, limit, p)
					}
					for i, m := range raw {
						if m.Content != history[first+i-1].Content || m.ReasoningContent != history[first+i-1].ReasoningContent {
							t.Fatalf("end%d limit%d wrong content: %+v", end, limit, p)
						}
					}
				}
			}
		})
	}
}

func TestHistoryPageHonorsBudgetAcrossDurableTail(t *testing.T) {
	b := newPersistTestBot(t)
	msgs := []types.Message{{Role: "assistant", Content: strings.Repeat("x", 2<<20)}, {Role: "user", Content: "thanks"}}
	b.sessions.ctxMgr.Restore(contextmgr.ManagerSnapshot{Messages: msgs[:1], Transcript: msgs[:1]})
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	b.sessions.ctxMgr.Restore(contextmgr.ManagerSnapshot{Messages: msgs, Transcript: msgs[1:], TranscriptBase: 1, TranscriptLazy: true})
	p, err := b.HistoryPage(0, 10, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Messages) != 1 || !p.HasMore {
		t.Fatalf("budget=1MiB, returned %d messages, old record alone=%d bytes, before=%d, hasMore=%v", len(p.Messages), len(msgs[0].Content), p.Before, p.HasMore)
	}
	next, err := b.HistoryPage(p.Before, 10, 1<<20)
	if err != nil || len(next.Messages) != 1 || next.Messages[0].Content != msgs[0].Content || next.HasMore {
		t.Fatalf("oversized record did not advance on its own page: before=%d, err=%v", next.Before, err)
	}
}

func TestHistoryPageBudgetDoesNotSkipMiddleOfToolBatch(t *testing.T) {
	b := newPersistTestBot(t)
	rows := []types.Message{
		{Role: "assistant", ReasoningContent: "hidden", ToolCalls: []types.ToolCall{{ID: "call", Function: types.FunctionCall{Name: "read", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "call", Content: "first"},
		{Role: "tool", ToolCallID: "call", Content: strings.Repeat("large", 8192)},
		{Role: "tool", ToolCallID: "call", Content: "last"},
	}
	b.sessions.ctxMgr.Restore(contextmgr.ManagerSnapshot{Messages: rows[:2], Transcript: rows[:2]})
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	b.sessions.ctxMgr.Restore(contextmgr.ManagerSnapshot{Messages: rows, Transcript: rows[2:], TranscriptBase: 2, TranscriptLazy: true})
	cursor := 0
	for seq := len(rows); seq >= 2; seq-- {
		limit := 10
		if seq == 2 {
			limit = 1
		}
		p, err := b.HistoryPage(cursor, limit, 4096)
		if err != nil {
			t.Fatal(err)
		}
		if p.Before != seq || p.End != seq || len(p.Messages) != 2 || p.Messages[1].Content != rows[seq-1].Content ||
			p.Messages[0].ReasoningContent != "" || len(p.Messages[0].ToolCalls) != 1 || p.Messages[0].ToolCalls[0].ID != "call" {
			t.Fatalf("sequence=%d range=%d..%d rows=%d", seq, p.Before, p.End, len(p.Messages))
		}
		cursor = p.Before
	}
}
