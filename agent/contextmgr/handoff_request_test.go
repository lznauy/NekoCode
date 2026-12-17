package contextmgr

import (
	"errors"
	modelbudget "nekocode/agent/budget"
	"nekocode/provider/types"
	"slices"
	"strings"
	"testing"
)

func TestHandoffCompactsOnlyOnOverflowAndRejectsOversizedPrompt(t *testing.T) {
	calls := 0
	m := New(Config{ContextWindow: 10000, AutoCompactPercent: 1, Summarizer: func([]types.Message, string) (string, error) { calls++; return "<summary>summary</summary>", nil }})
	for range 4 {
		m.Add("user", strings.Repeat("question ", 100))
		m.Add("assistant", strings.Repeat("evidence ", 100))
	}

	messages, err := m.PrepareRequest(t.Context(), ModelRequest{HandoffOnly: true, OutputTokens: 100})
	if err != nil || len(messages) == 0 || calls != 0 {
		t.Fatalf("handoff unexpectedly compacted: calls=%d err=%v", calls, err)
	}
	m.Add("user", strings.Repeat("oversized ", 10000))
	_, err = m.PrepareRequest(t.Context(), ModelRequest{HandoffOnly: true, OutputTokens: 100})
	var budget *RequestBudgetError
	saved := m.Snapshot()
	if !errors.As(err, &budget) || calls == 0 || len(saved.Messages) == 0 || !strings.Contains(saved.Messages[len(saved.Messages)-1].Content, "oversized") {
		t.Fatal("oversized handoff was admitted or history lost")
	}
}

func TestSharedBudgetNoticeIncludedInContextAdmission(t *testing.T) {
	m := New(Config{ContextWindow: 2000})
	budget, _ := modelbudget.NewWithLimits(100, false, 500)
	budget.ObserveTokens(300, true)
	budget.ObserveTokens(250, false)
	messages, err := m.PrepareRequest(modelbudget.WithBudget(t.Context(), budget), ModelRequest{HandoffOnly: true, OutputTokens: 100})
	if err != nil || !strings.Contains(messages[len(messages)-1].Content, "External token cutoff: 500") || !strings.Contains(messages[len(messages)-1].Content, "execution: 300 (lower bound") {
		t.Fatalf("missing budget notice: %v", err)
	}
	if len(m.Snapshot().Messages) != 0 {
		t.Fatal("live budget counters polluted durable history")
	}
}

func TestExhaustedWorkBudgetPreservesCoordinatorSynthesis(t *testing.T) {
	budget, _ := modelbudget.New(100)
	work := modelbudget.WithBudget(t.Context(), budget)
	for modelbudget.Admit(work) == nil {
	}
	ctx := modelbudget.WithRole(work, modelbudget.Coordinator, "")
	client := &usageTestClient{response: &types.Response{Choices: []types.Choice{{Message: types.Message{Content: "saved evidence summary"}}}}}
	m := New(Config{ContextWindow: 10000, CompactionModel: client}) // Default automatic threshold: 80%.
	for range 18 {
		m.Add("user", strings.Repeat("question ", 100))
		m.Add("assistant", strings.Repeat("evidence ", 100))
	}
	if m.Status().Tokens < 8000 {
		t.Fatal("fixture did not reach the default compaction threshold")
	}
	before := budget.Snapshot()
	messages, err := m.PrepareRequest(ctx, ModelRequest{OutputTokens: 100})
	if err != nil || len(messages) == 0 {
		t.Fatalf("fitting final synthesis was blocked: %v", err)
	}
	if budget.Snapshot() != before {
		t.Fatal("request preparation consumed a reserve")
	}
	if !errors.Is(modelbudget.Admit(work), modelbudget.ErrExhausted) {
		t.Fatal("ordinary work consumed the coordinator reserve")
	}
	if err := modelbudget.Admit(ctx); err != nil {
		t.Fatalf("coordinator could not use its reserve: %v", err)
	}
	m.Add("user", strings.Repeat("oversized ", 10000))
	_, err = m.PrepareRequest(ctx, ModelRequest{OutputTokens: 100})
	var window *RequestBudgetError
	if !errors.As(err, &window) || window.Total() <= window.Window {
		t.Fatalf("oversized synthesis was admitted: %v", err)
	}
	if budget.Snapshot().CoordinatorRemaining != before.CoordinatorRemaining-1 {
		t.Fatal("failed compaction spent coordinator reserve")
	}
}

func TestFullHandoffCompactionRespectsWorkReserve(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		b, _ := modelbudget.New(100)
		work := modelbudget.WithBudget(t.Context(), b)
		if exhausted {
			for modelbudget.Admit(work) == nil {
			}
		}
		ctx := modelbudget.WithRole(work, modelbudget.Handoff, "worker")
		before := b.Snapshot()
		calls := 0
		m := New(Config{ContextWindow: 16000, Summarizer: func([]types.Message, string) (string, error) {
			calls++
			return "<summary>older observed evidence</summary>", nil
		}})
		for range 16 {
			m.Add("user", strings.Repeat("old observation ", 400))
			m.Add("assistant", "checked")
		}
		m.Add("user", "current task")
		messages, _, err := m.PrepareHandoffRequest(ctx, ModelRequest{OutputTokens: 4096})
		if exhausted {
			if err == nil || calls != 0 || b.Snapshot() != before {
				t.Fatalf("exhausted budget spent on compaction: calls=%d err=%v", calls, err)
			}
			continue
		}
		if err != nil || calls == 0 || len(messages) == 0 || !slices.ContainsFunc(messages, func(m types.Message) bool { return m.Content == "current task" }) || m.Snapshot().Archive != "older observed evidence" {
			t.Fatalf("handoff compaction: calls=%d err=%v archive=%q", calls, err, m.Snapshot().Archive)
		}
	}
}
