package contextmgr

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nekocode/protocol"
	"nekocode/provider/types"
)

type controlledSummaryClient struct {
	usageTestClient
	tokens chan types.StreamToken
	errs   chan error
}

func (c *controlledSummaryClient) ChatStream(context.Context, []types.Message, []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	return c.tokens, c.errs
}
func (c *controlledSummaryClient) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	panic("compaction must stream")
}

func TestCompactionEmitsBeforeStreamFinishes(t *testing.T) {
	for _, mode := range []string{"manual", "auto", "cancel", "error"} {
		t.Run(mode, func(t *testing.T) {
			client := &controlledSummaryClient{tokens: make(chan types.StreamToken), errs: make(chan error, 1)}
			events := make(chan protocol.CompactionEvent, 20)
			var m *Manager
			replacements := 0
			m = New(Config{CompactionModel: client, ContextWindow: 2000, AutoCompactPercent: 1, Compaction: CompactionHooks{
				Observe: func(ctx context.Context, event protocol.CompactionEvent) {
					_ = m.Status()
					if ctx.Err() != nil {
						t.Error("event received cancelled context")
					}
					events <- event
				},
				AfterReplace: func() { replacements++ },
			}})
			for range 8 {
				m.Add("user", "old question")
				m.Add("assistant", "old answer")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				var err error
				if mode == "auto" {
					_, err = m.AutoCompactIfNeeded(ctx)
				} else {
					_, err = m.Summarize(ctx)
				}
				done <- err
			}()
			next := func() protocol.CompactionEvent {
				t.Helper()
				select {
				case e := <-events:
					return e
				case <-time.After(time.Second):
					t.Fatal("missing compaction event")
					return protocol.CompactionEvent{}
				}
			}
			start := next()
			if start.Status != "started" || start.ID == "" || start.BeforeMessages != 16 {
				t.Fatalf("start: %+v", start)
			}
			text := "<summary>Preserve the completed edits and continue with the remaining verification."
			client.tokens <- types.StreamToken{Content: text}
			delta := next()
			if delta.Delta != text || delta.ID != start.ID || delta.Status != "delta" {
				t.Fatalf("delta: %+v", delta)
			}
			select {
			case err := <-done:
				t.Fatalf("finished before stream closed: %v", err)
			default:
			}
			if mode == "cancel" {
				cancel()
				go func() {
					client.tokens <- types.StreamToken{Content: "discard cancelled output"}
					close(client.tokens)
					close(client.errs)
				}()
			} else {
				if mode == "error" {
					client.errs <- errors.New("stream failed")
				} else {
					client.tokens <- types.StreamToken{Content: "</summary>"}
					_ = next()
				}
				close(client.tokens)
				close(client.errs)
			}
			terminal := next()
			select {
			case err := <-done:
				if len(events) != 0 || terminal.ID != start.ID || terminal.Delta != "" {
					t.Fatalf("unexpected terminal event %+v, extra events=%d", terminal, len(events))
				}
				if mode == "cancel" || mode == "error" {
					if replacements != 0 || err == nil || terminal.Status != "failed" || m.Status().Messages != 16 || terminal.Summary != text {
						t.Fatalf("failure: %+v, %v", terminal, err)
					}
				} else if replacements != 1 || err != nil || terminal.Status != "completed" || terminal.AfterMessages >= 16 || strings.Contains(terminal.Summary, "<summary>") {
					t.Fatalf("complete: %+v, %v", terminal, err)
				}
			case <-time.After(time.Second):
				t.Fatal("compaction did not settle")
			}
		})
	}
}

func TestNoCompactionDoesNotEmitDetails(t *testing.T) {
	m := New(Config{CompactionModel: &usageTestClient{}, Compaction: CompactionHooks{
		Observe:      func(context.Context, protocol.CompactionEvent) { t.Fatal("no-op emitted compaction") },
		AfterReplace: func() { t.Fatal("no-op invalidated indexes") },
	}})
	m.Add("user", "short conversation")
	if applied, err := m.Summarize(t.Context()); applied || err != nil {
		t.Fatalf("%v %v", applied, err)
	}
}

func TestBackupFailurePreventsCompactionCall(t *testing.T) {
	client := &batchUsageClient{}
	backups := 0
	m := New(Config{CompactionModel: client, Compaction: CompactionHooks{
		Backup:       func(string) error { backups++; return errors.New("disk full") },
		Observe:      func(context.Context, protocol.CompactionEvent) { t.Fatal("backup failure emitted summary event") },
		AfterReplace: func() { t.Fatal("backup failure invalidated indexes") },
	}})
	for range 8 {
		m.Add("user", "old question")
		m.Add("assistant", "old answer")
	}
	if applied, err := m.Summarize(t.Context()); applied || err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Summarize = %v, %v", applied, err)
	}
	if backups != 1 || client.calls != 0 || m.Status().Messages != 16 {
		t.Fatalf("backups=%d calls=%d history=%d", backups, client.calls, m.Status().Messages)
	}
}

func TestSummaryStreamMergesSplitUsage(t *testing.T) {
	client := &controlledSummaryClient{tokens: make(chan types.StreamToken, 3), errs: make(chan error)}
	client.tokens <- types.StreamToken{Usage: &types.StreamUsage{PromptTokens: 100, CacheHitTokens: 80, CacheMissTokens: 20, CacheUsageReported: true}}
	client.tokens <- types.StreamToken{Content: "summary"}
	client.tokens <- types.StreamToken{Usage: &types.StreamUsage{CompletionTokens: 20}}
	close(client.tokens)
	close(client.errs)
	m := New(Config{CompactionModel: client})
	var usage types.StreamUsage
	m.SetLLMUsageRecorder(func(u types.StreamUsage) { usage = u })
	snap, _ := m.compactionInput(true)
	if _, err := m.streamingSummarizer(context.Background(), snap, nil)(nil, ""); err != nil {
		t.Fatal(err)
	}
	if usage.PromptTokens != 100 || usage.CompletionTokens != 20 || usage.CacheHitTokens != 80 || usage.TotalTokens != 120 {
		t.Fatalf("split usage lost: %+v", usage)
	}
}

func TestCompactionRejectsIncompleteProviderStream(t *testing.T) {
	for _, token := range []types.StreamToken{
		{FinishReason: "length"}, {FinishReason: "content_filter"}, {Refused: true},
		{FinishReason: "tool_calls"}, {FinishReason: "tool_use"},
		{ToolCallDelta: &types.ToolCallDelta{ID: "a", Name: "read", Arguments: "{}"}},
	} {
		client := &controlledSummaryClient{tokens: make(chan types.StreamToken, 2), errs: make(chan error)}
		client.tokens <- types.StreamToken{Content: "<summary>Part of the previous conversation.</summary>"}
		client.tokens <- token
		close(client.tokens)
		close(client.errs)
		m := New(Config{CompactionModel: client, ContextWindow: 2000})
		for range 8 {
			m.Add("user", "old question")
			m.Add("assistant", "old answer")
		}
		applied, err := m.Summarize(t.Context())
		if applied || !errors.Is(err, protocol.ErrIncompleteResponse) || m.Status().Messages != 16 {
			t.Fatalf("token = %+v, applied = %v, messages = %d, err = %v", token, applied, m.Status().Messages, err)
		}
	}
}

func TestCancelledCompactionKeepsUsageWhenProviderLeavesStreamOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &controlledSummaryClient{tokens: make(chan types.StreamToken), errs: make(chan error)}
		m := New(Config{CompactionModel: client, ContextWindow: 2000})
		for range 8 {
			m.Add("user", "old question")
			m.Add("assistant", "old answer")
		}
		var usage types.StreamUsage
		m.SetLLMUsageRecorder(func(u types.StreamUsage) { usage = u })
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		go func() {
			<-ctx.Done()
			client.tokens <- types.StreamToken{Usage: &types.StreamUsage{CompletionTokens: 7}}
		}()
		start := time.Now()
		applied, err := m.Summarize(ctx)
		if applied || !errors.Is(err, context.DeadlineExceeded) || m.Status().Messages != 16 || usage.CompletionTokens != 7 {
			t.Fatalf("applied=%t, messages=%d, usage=%+v, err=%v", applied, m.Status().Messages, usage, err)
		}
		if elapsed := time.Since(start); elapsed > time.Second+summaryDrainTimeout {
			t.Fatalf("compaction exceeded cancellation grace period: %v", elapsed)
		}
	})
}

func TestAfterCompactionRunsWhenOnlyStaleHintsAreRemoved(t *testing.T) {
	var m *Manager
	var called int
	m = New(Config{Compaction: CompactionHooks{
		Observe: func(context.Context, protocol.CompactionEvent) { t.Fatal("local pruning emitted summary event") },
		AfterReplace: func() {
			called++
			if got := m.Snapshot().Messages; len(got) != 1 || got[0].Content != "actual request" {
				t.Errorf("callback observed stale history: %+v", got)
			}
		},
	}})
	m.Add("user", "old hint", types.MessageSourceHint)
	m.Add("user", "actual request")
	applied, err := m.Summarize(t.Context())
	if !applied || err != nil || called != 1 {
		t.Fatalf("applied=%v err=%v callbacks=%d", applied, err, called)
	}
}
