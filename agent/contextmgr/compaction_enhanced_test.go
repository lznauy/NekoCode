package contextmgr

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/provider/types"
)

func TestCompactionPreservesVerbatimUserRequestsAcrossMultipleCycles(t *testing.T) {
	m := New(Config{
		SystemPrompt:  "system",
		ContextWindow: 64000,
		Summarizer: func([]types.Message, string) (string, error) {
			return "<summary>## Current State & Next Step\nworking</summary>", nil
		},
	})
	m.Add("user", "Initial requirement: use SQLite only")
	m.Add("assistant", "starting sqlite implementation")
	for i := 0; i < 4; i++ {
		m.Add("user", fmt.Sprintf("step %d check", i))
		m.Add("assistant", "ok")
	}
	if applied, err := m.Summarize(context.Background()); err != nil || !applied {
		t.Fatalf("round 1 Summarize = %v, %v", applied, err)
	}

	// Mid-task requirement change, followed by another compaction cycle.
	m.Add("user", "Requirement update: switch from SQLite to PostgreSQL")
	m.Add("assistant", "switching to postgres")
	for i := 0; i < 4; i++ {
		m.Add("user", fmt.Sprintf("followup %d", i))
		m.Add("assistant", "done")
	}
	if applied, err := m.Summarize(context.Background()); err != nil || !applied {
		t.Fatalf("round 2 Summarize = %v, %v", applied, err)
	}

	snap := m.Snapshot()
	joined := strings.Join(snap.UserRequests, "\n")
	if !strings.Contains(joined, "Initial requirement: use SQLite only") ||
		!strings.Contains(joined, "Requirement update: switch from SQLite to PostgreSQL") {
		t.Fatalf("preserved user requests missing history: %#v", snap.UserRequests)
	}
	// Chronological order: original request precedes requirement update.
	initIdx := strings.Index(joined, "Initial requirement: use SQLite only")
	updateIdx := strings.Index(joined, "Requirement update: switch from SQLite to PostgreSQL")
	if initIdx >= updateIdx {
		t.Fatalf("user requests out of chronological order: %#v", snap.UserRequests)
	}

	// Round-trip through Snapshot/Restore preserves verbatim user requests.
	restored := New(Config{ContextWindow: 64000})
	restored.Restore(snap)
	built := restored.BuildRequest(ModelRequest{})
	found := false
	for _, msg := range built {
		if msg.Source == types.MessageSourceUserHistory &&
			strings.Contains(msg.Content, "Initial requirement: use SQLite only") &&
			strings.Contains(msg.Content, "Requirement update: switch from SQLite to PostgreSQL") {
			found = true
		}
	}
	if !found {
		t.Fatalf("restored request missing verbatim user history message: %+v", built)
	}
}

type stubNativeCompactor struct {
	compactBlob  string
	compactErr   error
	compactCalls int
	streamReply  string
	streamCalls  int
}

func (s *stubNativeCompactor) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	return &types.Response{}, nil
}

func (s *stubNativeCompactor) ChatStream(ctx context.Context, _ []types.Message, _ []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	s.streamCalls++
	tokens := make(chan types.StreamToken, 2)
	errs := make(chan error, 1)
	tokens <- types.StreamToken{Content: s.streamReply, FinishReason: "stop", Usage: &types.StreamUsage{PromptTokens: 100, CompletionTokens: 20}}
	close(tokens)
	close(errs)
	return tokens, errs
}

func (s *stubNativeCompactor) Compact(_ context.Context, _ []types.Message) (string, types.StreamUsage, error) {
	s.compactCalls++
	if s.compactErr != nil {
		return "", types.StreamUsage{}, s.compactErr
	}
	return s.compactBlob, types.StreamUsage{PromptTokens: 200, CompletionTokens: 50, UsageReported: true}, nil
}

func TestNativeCompactionSuccessAndFallback(t *testing.T) {
	t.Run("native success stores blob and emits safe summary label", func(t *testing.T) {
		client := &stubNativeCompactor{compactBlob: "gAAAAABopaque_blob"}
		var events []protocol.CompactionEvent
		m := New(Config{
			SystemPrompt:     "system",
			ContextWindow:    64000,
			CompactionModel:  client,
			PrefixCacheModel: client,
			Compaction: CompactionHooks{Observe: func(_ context.Context, ev protocol.CompactionEvent) {
				events = append(events, ev)
			}},
		})
		for i := 0; i < 6; i++ {
			m.Add("user", fmt.Sprintf("task turn %d", i))
			m.Add("assistant", fmt.Sprintf("reply %d", i))
		}
		applied, err := m.Summarize(context.Background())
		if err != nil || !applied {
			t.Fatalf("Summarize = %v, %v", applied, err)
		}
		if client.compactCalls != 1 || client.streamCalls != 0 {
			t.Fatalf("calls compact=%d stream=%d", client.compactCalls, client.streamCalls)
		}
		snap := m.Snapshot()
		if snap.CompactionBlob != "gAAAAABopaque_blob" || snap.Archive != "" {
			t.Fatalf("snap blob=%q archive=%q", snap.CompactionBlob, snap.Archive)
		}
		if !m.Report().HasArchive {
			t.Fatal("Report().HasArchive should be true when CompactionBlob is set")
		}
		// Never expose raw encrypted ciphertext in user-facing CompactionEvent.Summary.
		completed := events[len(events)-1]
		if completed.Status != protocol.CompactionCompleted || completed.Summary != "[server-side compaction]" {
			t.Fatalf("completed event = %+v", completed)
		}
		// Wire projection includes compaction message with MessageSourceCompaction.
		req := m.BuildRequest(ModelRequest{})
		hasCompactionMsg := false
		for _, msg := range req {
			if msg.Source == types.MessageSourceCompaction && msg.Content == "gAAAAABopaque_blob" {
				hasCompactionMsg = true
			}
		}
		if !hasCompactionMsg {
			t.Fatalf("request missing compaction message: %+v", req)
		}
	})

	t.Run("native failure falls back seamlessly with one started event", func(t *testing.T) {
		client := &stubNativeCompactor{
			compactErr:  errors.New("404 not found"),
			streamReply: "<summary>## Current State & Next Step\nfallback text summary</summary>",
		}
		startedCount := 0
		m := New(Config{
			SystemPrompt:     "system",
			ContextWindow:    64000,
			CompactionModel:  client,
			PrefixCacheModel: client,
			Compaction: CompactionHooks{Observe: func(_ context.Context, ev protocol.CompactionEvent) {
				if ev.Status == protocol.CompactionStarted {
					startedCount++
				}
			}},
		})
		for i := 0; i < 6; i++ {
			m.Add("user", fmt.Sprintf("task turn %d", i))
			m.Add("assistant", fmt.Sprintf("reply %d", i))
		}
		applied, err := m.Summarize(context.Background())
		if err != nil || !applied {
			t.Fatalf("Summarize fallback = %v, %v", applied, err)
		}
		if client.compactCalls != 1 || client.streamCalls != 1 {
			t.Fatalf("calls compact=%d stream=%d", client.compactCalls, client.streamCalls)
		}
		if startedCount != 1 {
			t.Fatalf("CompactionStarted emitted %d times, want 1", startedCount)
		}
		snap := m.Snapshot()
		if snap.CompactionBlob != "" || !strings.Contains(snap.Archive, "fallback text summary") {
			t.Fatalf("snap blob=%q archive=%q", snap.CompactionBlob, snap.Archive)
		}
	})
}

func TestOversizedUserPasteDoesNotEvictEarlierRequirements(t *testing.T) {
	m := New(Config{
		SystemPrompt:  "system",
		ContextWindow: 64000,
		Summarizer: func([]types.Message, string) (string, error) {
			return "<summary>summary</summary>", nil
		},
	})
	m.Add("user", "Initial core requirement: preserve API compatibility")
	m.Add("assistant", "ack")
	m.Add("user", "HEAD_MARKER "+strings.Repeat("log line data ", 2000)+" TAIL_MARKER")
	m.Add("assistant", "analyzed logs")
	for i := 0; i < 4; i++ {
		m.Add("user", fmt.Sprintf("turn %d", i))
		m.Add("assistant", "ok")
	}
	if applied, err := m.Summarize(context.Background()); err != nil || !applied {
		t.Fatalf("Summarize = %v, %v", applied, err)
	}
	joined := strings.Join(m.Snapshot().UserRequests, "\n")
	if !strings.Contains(joined, "Initial core requirement: preserve API compatibility") {
		t.Fatalf("initial requirement was evicted by large paste: %#v", m.Snapshot().UserRequests)
	}
	if !strings.Contains(joined, "HEAD_MARKER") || !strings.Contains(joined, "TAIL_MARKER") {
		t.Fatalf("large paste lost head/tail markers: %q", joined)
	}
}

func TestModelSwitchFromNativeCompactionRepricesAndHidesCiphertext(t *testing.T) {
	hugeBlob := strings.Repeat("A", 40000)
	client := &stubNativeCompactor{compactBlob: hugeBlob}
	m := New(Config{
		SystemPrompt:     "system",
		ContextWindow:    64000,
		CompactionModel:  client,
		PrefixCacheModel: client,
	})
	for i := 0; i < 6; i++ {
		m.Add("user", fmt.Sprintf("req %d", i))
		m.Add("assistant", fmt.Sprintf("ans %d", i))
	}
	if applied, err := m.Summarize(context.Background()); err != nil || !applied {
		t.Fatalf("Summarize = %v, %v", applied, err)
	}
	// Build() must never leak raw ciphertext as an unlabeled user message.
	for _, msg := range m.Build() {
		if strings.Contains(msg.Content, hugeBlob) {
			t.Fatal("Build() leaked opaque compaction ciphertext")
		}
	}
	beforeReport := m.Report()
	// Switch to a non-NativeCompactor model (e.g. Anthropic / Chat Completions).
	m.ConfigureModel(ModelContext{Window: 64000, NativeCompaction: false})
	for _, msg := range m.BuildRequest(ModelRequest{}) {
		if msg.Source == types.MessageSourceCompaction {
			t.Fatal("non-native model request still included CompactionBlob")
		}
	}
	if afterReport := m.Report(); afterReport.Archive >= beforeReport.Archive {
		t.Fatalf("archive estimate did not drop after switching off native compaction: %d -> %d", beforeReport.Archive, afterReport.Archive)
	}
}
