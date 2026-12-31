package contextmgr

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func TestAutoCompactIfNeeded_NoStrategy(t *testing.T) {
	m := New(Config{SystemPrompt: "test prompt"})
	m.state.compressor = nil
	if _, err := m.AutoCompactIfNeeded(context.Background()); err != nil {
		t.Errorf("AutoCompactIfNeeded error: %v", err)
	}
}

func TestAutoCompactReportsActualOverflowWhenNothingCanBeTrimmed(t *testing.T) {
	m := New(Config{SystemPrompt: strings.Repeat("system context ", 20), ContextWindow: 1})
	compacted, err := m.AutoCompactIfNeeded(context.Background())
	if compacted || err == nil || !strings.Contains(err.Error(), "context full") {
		t.Fatalf("AutoCompactIfNeeded() = %v, %v; want untrimmed context full", compacted, err)
	}
}

func TestCompactionRejectsOverBudgetCandidateBeforeCommit(t *testing.T) {
	afterCalls := 0
	m := New(Config{
		Compaction:    CompactionHooks{AfterReplace: func() { afterCalls++ }},
		SystemPrompt:  strings.Repeat("system context ", 20),
		ContextWindow: 1,
		Summarizer: func([]types.Message, string) (string, error) {
			return "<summary>Compacted context summary that remains over the deliberately tiny budget.</summary>", nil
		},
	})
	for i := 0; i < 8; i++ {
		m.Add("user", "old question")
		m.Add("assistant", "old answer")
	}

	before := m.Snapshot()
	applied, err := m.AutoCompactIfNeeded(context.Background())
	if applied || err == nil {
		t.Fatalf("over-budget candidate committed: %v, %v", applied, err)
	}
	if afterCalls != 0 {
		t.Fatalf("after hook ran without commit: %d", afterCalls)
	}
	after := m.Snapshot()
	if !reflect.DeepEqual(before, after) {
		t.Fatal("failed admission mutated context")
	}
}

func TestSummarizeDoesNotBlockOrOverwriteConcurrentHistory(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	m := New(Config{
		SystemPrompt: "system",
		Summarizer: func(msgs []types.Message, prev string) (string, error) {
			close(started)
			<-release
			return "<summary>Compacted context summary that is long enough to pass validation.</summary>", nil
		},
	})
	for i := 0; i < 8; i++ {
		m.Add("user", "old question")
		m.AddAssistant(types.Message{Content: "old answer"})
	}

	compactDone := make(chan error, 1)
	go func() {
		_, err := m.Summarize(context.Background())
		compactDone <- err
	}()
	<-started

	addDone := make(chan struct{})
	go func() {
		m.Add("user", "message added during summary")
		close(addDone)
	}()
	select {
	case <-addDone:
	case <-time.After(time.Second):
		t.Fatal("Add blocked while summarizer was running")
	}

	close(release)
	if err := <-compactDone; err == nil || !strings.Contains(err.Error(), "context changed") {
		t.Fatalf("Summarize() error = %v, want stale-summary rejection", err)
	}
	if !containsContent(m.Build(), "message added during summary") {
		t.Fatal("concurrent message was overwritten by stale summary")
	}
}

func TestManagerSummarizeUsesDefaultCompressionStrategy(t *testing.T) {
	m := New(Config{
		SystemPrompt: "system",
		Summarizer: func(msgs []types.Message, prev string) (string, error) {
			return "<summary>Compacted context summary that replaces the hidden full conversation history.</summary>", nil
		},
	})
	for i := 1; i <= 8; i++ {
		m.Add("user", "old question")
		m.Add("assistant", "old answer")
	}

	if compacted, err := m.Summarize(context.Background()); err != nil {
		t.Fatalf("Summarize() error: %v", err)
	} else if !compacted {
		t.Fatal("Summarize() did not compact")
	}

	snap := m.Snapshot()
	if len(snap.Messages) >= 16 {
		t.Fatalf("messages were not replaced: got %d", len(snap.Messages))
	}
	if len(snap.Transcript) != 16 {
		t.Fatalf("compaction changed permanent transcript: got %d messages", len(snap.Transcript))
	}
	if report := m.Report(); report.CompactCount != 1 || report.Archived == 0 || report.TrimCount != report.Archived {
		t.Fatalf("compaction counters = %+v", report)
	}

	exported := m.Build()
	joined := joinContents(exported)
	if !strings.Contains(joined, "Compacted context summary") {
		t.Fatalf("exported context missing archive: %q", joined)
	}
}

func joinContents(msgs []types.Message) string {
	var b strings.Builder
	for _, msg := range msgs {
		b.WriteString(msg.Content)
		b.WriteByte('\n')
	}
	return b.String()
}

// Regression: compact used to install its per-invocation event wrapper back
// into compressor.Summarizer. With an injected (non-model) summarizer, every
// later compaction then wrapped the previous wrapper again and replayed its
// stale CompactionStarted event, so the observer received more Started events
// than there were compactions.
func TestRepeatedCompactionEmitsOneStartedEventEach(t *testing.T) {
	var startedIDs []string
	m := New(Config{
		Compaction: CompactionHooks{Observe: func(_ context.Context, ev protocol.CompactionEvent) {
			if ev.Status == protocol.CompactionStarted {
				startedIDs = append(startedIDs, ev.ID)
			}
		}},
		SystemPrompt: "system",
		Summarizer: func(msgs []types.Message, prev string) (string, error) {
			return "<summary>Compacted context summary that replaces the hidden full conversation history.</summary>", nil
		},
	})
	for round := 0; round < 2; round++ {
		for i := 1; i <= 8; i++ {
			m.Add("user", fmt.Sprintf("round %d old question %d", round, i))
			m.Add("assistant", "old answer")
		}
		if _, err := m.Summarize(context.Background()); err != nil {
			t.Fatalf("Summarize() round %d error: %v", round, err)
		}
	}

	if len(startedIDs) != 2 {
		t.Fatalf("got %d CompactionStarted events for 2 compactions, want exactly one each: %v", len(startedIDs), startedIDs)
	}
	if startedIDs[0] == startedIDs[1] {
		t.Fatalf("both Started events carry the same compaction id %q", startedIDs[0])
	}
}

func TestCompactionInvalidatesCompactedReadReceiptsAndPreservesRecent(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			m := New(Config{SystemPrompt: "system", Summarizer: func([]types.Message, string) (string, error) {
				if fail {
					return "", fmt.Errorf("summary unavailable")
				}
				return "<summary>Compacted context summary that replaces the hidden full conversation history.</summary>", nil
			}})
			// Old read in the prefix that will be compacted away.
			m.AddAssistant(types.Message{ToolCalls: []types.ToolCall{{ID: "old-read", Function: types.FunctionCall{Name: "read"}}}})
			m.AddToolResultsBatch([]ToolResultMsg{{ToolName: "read", Message: types.Message{Content: "old preview", ToolCallID: "old-read", ReadID: "old-receipt"}}})
			for i := 0; i < 8; i++ {
				m.Add("user", "old question")
				m.Add("assistant", "old answer")
			}
			// Recent read retained verbatim after compaction.
			m.AddAssistant(types.Message{ToolCalls: []types.ToolCall{{ID: "recent-read", Function: types.FunctionCall{Name: "read"}}}})
			m.AddToolResultsBatch([]ToolResultMsg{{ToolName: "read", Message: types.Message{Content: "recent preview", ToolCallID: "recent-read", ReadID: "recent-receipt"}}})
			applied, err := m.Summarize(context.Background())
			if fail && (err == nil || applied) {
				t.Fatalf("failed summary = %v, %v", applied, err)
			}
			if !fail && (err != nil || !applied) {
				t.Fatalf("successful summary = %v, %v", applied, err)
			}
			hasOld, hasRecent := false, false
			for _, msg := range m.Snapshot().Messages {
				switch msg.ReadID {
				case "old-receipt":
					hasOld = true
				case "recent-receipt":
					hasRecent = true
				}
			}
			if hasOld != fail {
				t.Fatalf("compacted prefix receipt survived = %v, failed compaction = %v", hasOld, fail)
			}
			if !hasRecent {
				t.Fatal("verbatim retained recent read receipt was dropped")
			}
		})
	}
}

func TestCompactionChargesRunTokensBeforeRetry(t *testing.T) {
	n := 100000
	ctx := modelbudget.BeginTokens(t.Context(), &n)
	c := &scopeReplayClient{replies: []types.StreamToken{{Usage: &types.StreamUsage{PromptTokens: 100001}}, {Content: "<summary>unexpected</summary>"}}}
	m := toolHistoryForSummary(c)
	applied, err := m.AutoCompactIfNeeded(ctx)
	if applied || err == nil || len(c.requests) != 1 || modelbudget.Tokens(ctx).Used != 100001 || !errors.Is(modelbudget.Admit(ctx), modelbudget.ErrTokenLimit) {
		t.Fatalf("applied %v err=%v calls=%d usage=%+v", applied, err, len(c.requests), modelbudget.Tokens(ctx))
	}
}

func TestPostCompactionTokenNotice(t *testing.T) {
	for _, limit := range []int{100000, 200000} {
		ctx := modelbudget.BeginTokens(t.Context(), &limit)
		c := &scopeReplayClient{replies: []types.StreamToken{{Content: "<summary>READ_ONLY. Lookup failed: ERR_PARCEL_72. Evidence artifact: receipts/batch-64.json.</summary>", Usage: &types.StreamUsage{PromptTokens: 100090, CompletionTokens: 10}}}}
		m := toolHistoryForSummary(c)
		msgs, err := m.PrepareRequest(ctx, ModelRequest{})
		if limit == 100000 {
			if !errors.Is(err, modelbudget.ErrTokenLimit) {
				t.Fatalf("got %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, v := range msgs {
			if strings.Contains(v.Content, "[Token budget]") {
				found++
				if !strings.Contains(v.Content, "100100 of 200000") {
					t.Fatal(v.Content)
				}
			}
		}
		if found != 1 {
			t.Fatal(found)
		}
	}
}

func TestModelSwitchStopsSummaryRetryAndRetainsUsage(t *testing.T) {
	limit := 100000
	ctx := modelbudget.BeginTokens(t.Context(), &limit)
	client := &batchUsageClient{retryEmpty: true}
	m := New(Config{CompactionModel: client, ContextWindow: 64000})
	for _, msg := range summaryTestHistory("previous work") {
		m.Add(msg.Role, msg.Content)
	}
	before := m.Snapshot()
	m.SetLLMUsageRecorder(func(types.StreamUsage) {
		// The first response was empty. A retry would use the old model.
		m.ConfigureModel(ModelContext{Window: 16000})
	})
	applied, err := m.Summarize(ctx)
	if applied || !errors.Is(err, errCompactionChanged) || client.calls != 1 || modelbudget.Tokens(ctx).Used != 11 {
		t.Fatalf("applied=%t err=%v calls=%d tokens=%+v", applied, err, client.calls, modelbudget.Tokens(ctx))
	}
	if after := m.Snapshot(); after.Budget != 16000 || after.Archive != before.Archive || !reflect.DeepEqual(after.Messages, before.Messages) {
		t.Fatal("stale retry replaced history or reverted the new model")
	}
}
