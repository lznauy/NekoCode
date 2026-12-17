package runhost

import (
	"slices"
	"testing"

	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/runcontrol"
)

func TestRunEventsShareLeaseAndIdentity(t *testing.T) {
	bus := eventbus.NewEventBus()
	defer bus.Close()
	lease := runcontrol.NewLease()
	host := New(&Services{Events: bus}, "active", lease, nil)
	var got []core.EventType
	bus.AddObserver(func(ev core.Event) {
		if ev.RunID != "active" {
			t.Errorf("unexpected run ID %q", ev.RunID)
		}
		got = append(got, ev.Type)
	})
	publish := func() {
		host.Text("answer")
		host.Reason("progress")
		host.ResetText()
		host.Phase("running")
		host.Todos(nil)
		host.GoalContinuation(2)
		host.GoalStatus("pending")
		System(host, "notice", core.SourceRef{Kind: "runtime"})
		SessionChanged(host, "next")
	}
	want := []core.EventType{
		core.EventAssistantDelta, core.EventReasoningDelta, core.EventAssistantReset,
		core.EventPhaseChanged, core.EventTodosUpdated, core.EventSystemMessage,
		core.EventSystemMessage, core.EventSystemMessage, core.EventSessionChanged,
	}
	publish()
	if !slices.Equal(got, want) {
		t.Fatalf("active event order = %v", got)
	}
	lease.Deactivate()
	got = nil
	publish()
	if len(got) != 0 {
		t.Fatalf("expired host published %v", got)
	}
}
