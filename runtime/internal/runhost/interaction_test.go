package runhost

import (
	"context"
	"testing"
	"time"

	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/runcontrol"
)

func TestQueuedChildReleasesInteractionSlot(t *testing.T) {
	eventsBus := eventbus.NewEventBus()
	host := New(&Services{Events: eventsBus}, "run", runcontrol.NewLease(), nil)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	first, ok := host.acquireInteraction("first", ctx.Done())
	if !ok {
		t.Fatal("first child could not acquire the slot")
	}
	var events []core.InteractionQueuePayload
	eventsBus.AddObserver(func(e core.Event) {
		if e.Type != core.EventInteractionQueue {
			return
		}
		event := e.Payload.(core.InteractionQueuePayload)
		events = append(events, event)
		if len(events) > 2 {
			t.Fatalf("duplicate queue event: %+v", event)
		}
		if event.Waiting {
			// Release the first child only after the second has queued.
			first()
		} else {
			// A synchronous observer of the end must be able to take the slot.
			next, ok := host.acquireInteraction("", ctx.Done())
			if !ok {
				t.Fatal("queue end observer could not take the released slot")
			}
			next()
		}
	})
	second, ok := host.acquireInteraction("second", ctx.Done())
	if !ok {
		t.Fatal("queued child could not acquire the slot")
	}
	second()

	third, ok := host.acquireInteraction("", ctx.Done())
	if !ok {
		t.Fatal("queued child did not release the slot")
	}
	third()
	if len(events) != 2 || events[0].SubAgentID != "second" || !events[0].Waiting {
		t.Fatalf("unexpected queue events: %+v", events)
	}
	wantEnd := events[0]
	wantEnd.Waiting = false
	if events[1] != wantEnd {
		t.Fatalf("queue end = %+v, want %+v", events[1], wantEnd)
	}
}
