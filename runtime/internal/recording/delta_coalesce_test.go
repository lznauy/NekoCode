package recording

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runstore"
)

func TestReasoningDeltaCoalescingAndMetricsThrottle(t *testing.T) {
	r, err := NewEventRecorder(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, r.Close)

	now := time.Now()
	var seq uint64
	var wantReasoning strings.Builder
	emit := func(ev core.Event) {
		t.Helper()
		seq++
		ev.Sequence = seq
		ev.RunID = "run_1"
		ev.ID = fmt.Sprintf("evt_%d", seq)
		ev.Time = now.Add(time.Duration(seq) * time.Microsecond)
		if err := r.RecordError(ev); err != nil {
			t.Fatal(err)
		}
	}

	emit(core.Event{Type: core.EventRunStarted})
	for i := range 2000 {
		chunk := "tok "
		wantReasoning.WriteString(chunk)
		emit(core.Event{
			Type:    core.EventReasoningDelta,
			Source:  core.SourceRef{Kind: "bot"},
			Payload: core.DeltaPayload{Delta: chunk},
		})
		if i%10 == 0 {
			emit(core.Event{
				Type:    core.EventMetricsUpdated,
				Source:  core.SourceRef{Kind: "bot"},
				Payload: protocol.Metrics{CompletionTokens: i + 1},
			})
		}
	}
	emit(core.Event{
		Type:    core.EventAssistantMessage,
		Source:  core.SourceRef{Kind: "bot"},
		Payload: core.MessagePayload{Content: "final answer"},
	})
	emit(core.Event{
		Type:    core.EventRunDone,
		Source:  core.SourceRef{Kind: "bot"},
		Payload: core.RunResult{Output: "final answer"},
	})

	path := filepath.Join(r.RunDir("run_1"), "events.jsonl")
	r.EndRun("run_1")

	events, err := loadRecordedEventFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var reasoningCount, metricsCount int
	var lastMetrics protocol.Metrics
	store := runstore.NewRunStore(0)
	for _, ev := range events {
		store.Record(ev)
		switch ev.Type {
		case core.EventReasoningDelta:
			reasoningCount++
		case core.EventMetricsUpdated:
			metricsCount++
			lastMetrics = ev.Payload.(protocol.Metrics)
		}
	}
	// 2000 * 4 bytes = 8000 bytes fits in a single coalesced reasoning_delta frame,
	// and metrics_updated must stay throttled instead of flushing on every delta.
	if reasoningCount > 2 {
		t.Fatalf("reasoning_delta not coalesced: got %d frames for 2000 tiny deltas", reasoningCount)
	}
	if metricsCount > 3 {
		t.Fatalf("metrics_updated throttle defeated by streaming deltas: got %d frames", metricsCount)
	}
	if lastMetrics.CompletionTokens != 1991 {
		t.Fatalf("final metrics lost: got %d want 1991", lastMetrics.CompletionTokens)
	}
	snap, ok := store.Lookup("run_1")
	if !ok {
		t.Fatal("missing replayed run snapshot")
	}
	if snap.Reasoning != wantReasoning.String() {
		t.Fatalf("replayed reasoning len=%d want=%d", len(snap.Reasoning), wantReasoning.Len())
	}
	if snap.Output != "final answer" {
		t.Fatalf("replayed output = %q", snap.Output)
	}
}
