package eventbus

import (
	"context"
	"nekocode/runtime/internal/core"
	"testing"
	"time"
)

func TestSubscriberReplayFiltersAndContinuesWithLiveEvents(t *testing.T) {
	b := NewEventBus()
	defer b.Close()
	for i := 0; i < 5; i++ {
		b.Publish(core.Event{RunID: "other", Type: core.EventRunDone})
	}
	original := b.History(core.EventFilter{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ch, err := b.SubscribeReplayEvents(ctx, core.EventFilter{RunID: "target", After: 4, Types: []core.EventType{core.EventRunDone}}, []core.Event{
		{ID: "evt_3", Sequence: 3, RunID: "target", Type: core.EventRunDone},
		{ID: "evt_5", Sequence: 5, RunID: "target", Type: core.EventAssistantDelta},
		{ID: "evt_5", Sequence: 5, RunID: "target", Type: core.EventRunDone},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.History(core.EventFilter{})) != len(original) {
		t.Fatal("replay mutated shared cache")
	}
	live := b.Publish(core.Event{RunID: "target", Type: core.EventRunDone})
	for _, want := range []uint64{5, live.Sequence} {
		select {
		case ev, ok := <-ch:
			if !ok || ev.Sequence != want {
				t.Fatalf("replay sequence=%d open=%v want=%d", ev.Sequence, ok, want)
			}
		case <-ctx.Done():
			t.Fatal("replay lost historical or live event")
		}
	}
}

func TestSubscriptionOwnsTypeAndSourceFilters(t *testing.T) {
	b := NewEventBus()
	defer b.Close()
	filter := core.EventFilter{Types: []core.EventType{core.EventRunDone}, Sources: []string{"editor"}}
	ch, err := b.Subscribe(t.Context(), filter)
	if err != nil {
		t.Fatal(err)
	}
	filter.Types[0], filter.Sources[0] = core.EventRunFailed, "terminal"
	b.Publish(core.Event{Type: core.EventRunFailed, Source: core.SourceRef{Kind: "terminal"}})
	b.Publish(core.Event{Type: core.EventRunDone, Source: core.SourceRef{Kind: "editor"}})
	select {
	case ev := <-ch:
		if ev.Type != core.EventRunDone {
			t.Fatalf("subscriber filter changed to %s", ev.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("lost subscribed event")
	}
}

func TestCancelledSubscriptionSkipsRegistration(t *testing.T) {
	b := NewEventBus()
	defer b.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, subscribe := range []func(context.Context, core.EventFilter) (<-chan core.Event, error){b.Subscribe, b.SubscribeReplay} {
		ch, err := subscribe(ctx, core.EventFilter{})
		if ch != nil || err != context.Canceled {
			t.Errorf("cancelled subscription opened: stream=%v err=%v", ch, err)
		}
	}
}

func TestChildSubscriptionIncludesInteractionQueue(t *testing.T) {
	b := NewEventBus()
	defer b.Close()
	for _, child := range []string{"left", "right"} {
		for _, waiting := range []bool{true, false} {
			b.Publish(core.Event{RunID: "main", Type: core.EventInteractionQueue, Payload: core.InteractionQueuePayload{ID: 1, SubAgentID: child, Waiting: waiting}})
		}
	}
	events := b.History(core.EventFilter{SubAgentID: "right"})
	if len(events) != 2 {
		t.Fatalf("got %d queue events for right", len(events))
	}
	for i, ev := range events {
		queue := ev.Payload.(core.InteractionQueuePayload)
		if queue.SubAgentID != "right" || queue.Waiting != (i == 0) {
			t.Fatalf("wrong queue event: %+v", queue)
		}
	}
}

func TestReliableReplayAllowsLiveBurstWhileDeliveringRetainedHistory(t *testing.T) {
	bus := NewEventBus()
	defer bus.Close()
	for range defaultEventHistoryLimit {
		bus.Publish(core.Event{RunID: "run", Type: core.EventRunStarted})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	stream, err := bus.SubscribeReplay(ctx, core.EventFilter{RunID: "run", Reliable: true})
	if err != nil {
		t.Fatal(err)
	}
	// Even if delivery has filled its output channel, this burst alone fits
	// comfortably in the live queue.
	const burst = defaultSubscriberBuffer + 8
	for range burst {
		bus.Publish(core.Event{RunID: "run", Type: core.EventSystemMessage})
	}
	for want := 1; want <= defaultEventHistoryLimit+burst; want++ {
		select {
		case ev, ok := <-stream:
			if !ok || ev.Sequence != uint64(want) {
				t.Fatalf("sequence %d: open=%t got=%d", want, ok, ev.Sequence)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
