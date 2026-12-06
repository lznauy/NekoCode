package eventbus

import (
	"context"
	"strings"
	"testing"
	"time"

	"nekocode/runtime/internal/core"
)

func TestHistoryWrapImportAndReplay(t *testing.T) {
	bus := NewEventBus()
	bus.historyLimit = 3
	defer bus.Close()
	for i := 0; i < 8; i++ {
		bus.Publish(core.Event{Type: core.EventAssistantDelta})
	}
	before := bus.History(core.EventFilter{})
	bus.ImportHistory([]core.Event{{ID: "evt_20", Sequence: 20, Type: core.EventRunDone}, {ID: "evt_21", Sequence: 21, Type: core.EventRunDone}}, 0)
	history := bus.History(core.EventFilter{})
	for i, want := range []uint64{8, 20, 21} {
		if len(history) != 3 || history[i].Sequence != want {
			t.Fatalf("history = %+v", history)
		}
	}
	if before[0].Sequence != 6 {
		t.Fatalf("previous history changed: %+v", before)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	events, err := bus.SubscribeReplay(ctx, core.EventFilter{After: 8, Types: []core.EventType{core.EventRunDone}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []uint64{20, 21} {
		select {
		case ev := <-events:
			if ev.Sequence != want {
				t.Fatalf("replay = %d, want %d", ev.Sequence, want)
			}
		case <-ctx.Done():
			t.Fatal("replay timed out")
		}
	}
	ev := bus.Publish(core.Event{Type: core.EventRunDone})
	if ev.Sequence != 22 {
		t.Fatalf("next sequence = %d", ev.Sequence)
	}
}

func BenchmarkPublishFullHistory(b *testing.B) {
	bus := NewEventBus()
	defer bus.Close()
	ev := core.Event{Type: core.EventAssistantDelta, Payload: core.DeltaPayload{Delta: "abcdefghijklmnop"}}
	for i := 0; i < defaultEventHistoryLimit; i++ {
		bus.Publish(ev)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bus.Publish(ev)
	}
}

func TestImportUsesExplicitSequence(t *testing.T) {
	b := NewEventBus()
	defer b.Close()
	b.ImportHistory([]core.Event{{ID: "evt_999", Sequence: 7, Version: core.ProtocolVersion, Type: core.EventRunDone}}, 0)
	if got := b.Publish(core.Event{Type: core.EventRunStarted}); got.Sequence != 8 {
		t.Fatalf("next sequence = %d", got.Sequence)
	}
}

func TestImportHistoryRetainsNewestSequencesAcrossBatches(t *testing.T) {
	b := NewEventBus()
	defer b.Close()
	b.historyLimit = 3
	for _, n := range []uint64{2, 6, 3, 4, 5, 1} {
		b.ImportHistory([]core.Event{{Sequence: n, Type: core.EventRunStarted}}, 0)
	}
	history := b.History(core.EventFilter{})
	if len(history) != 3 {
		t.Fatalf("history size = %d", len(history))
	}
	for i, want := range []uint64{4, 5, 6} {
		if history[i].Sequence != want {
			t.Fatalf("retained sequences = %d, %d, %d", history[0].Sequence, history[1].Sequence, history[2].Sequence)
		}
	}
	if ev := b.Publish(core.Event{Type: core.EventRunDone}); ev.Sequence != 7 {
		t.Fatalf("next live sequence = %d", ev.Sequence)
	}
}

func TestLateImportHonorsByteBudgetWithoutDiscardingNewerEvents(t *testing.T) {
	b := NewEventBus()
	defer b.Close()
	payload := core.DeltaPayload{Delta: strings.Repeat("x", 3<<20)}
	for _, seq := range []uint64{1, 4, 3, 2} {
		b.ImportHistory([]core.Event{{Sequence: seq, Type: core.EventAssistantDelta, Payload: payload}}, 0)
	}
	history := b.History(core.EventFilter{})
	if len(history) != 2 || history[0].Sequence != 3 || history[1].Sequence != 4 {
		t.Fatal("old imports displaced newer output under byte pressure")
	}
	if got, want := b.historyBytes, eventBytes(history[0])+eventBytes(history[1]); got != want {
		t.Fatalf("retained byte count = %d, want %d", got, want)
	}
}
