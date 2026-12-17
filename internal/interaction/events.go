package interaction

import (
	"context"
	"fmt"
	"slices"
	"time"

	controlruntime "nekocode/runtime"
)

type eventRuntime interface {
	controlruntime.RunEvents
	CancelRun(context.Context, controlruntime.RunID) error
}

// A run-scoped subscription uses the same run for recovery, even if another
// foreground turn has started since the last event.
func subscriptionSnapshot(rt eventRuntime, id controlruntime.RunID) (controlruntime.RunSnapshot, bool) {
	if id != "" {
		if reader, ok := rt.(interface {
			LookupRun(controlruntime.RunID) (controlruntime.RunSnapshot, bool)
		}); ok {
			run, exists := reader.LookupRun(id)
			return run, exists && run.ID == id
		}
	}
	if reader, ok := rt.(interface {
		CurrentRun() (controlruntime.RunSnapshot, bool)
	}); ok {
		run, exists := reader.CurrentRun()
		return run, exists && run.ID != "" && (id == "" || run.ID == id)
	}
	return controlruntime.RunSnapshot{}, false
}

// SubscribeRunEvents keeps interactive surfaces subscribed after an overflow.
// Lost controls cannot safely be replayed: reconnect first, cancel the affected
// run, and show a failure so the user can retry with a working event stream.
func SubscribeRunEvents(ctx context.Context, rt eventRuntime, filter controlruntime.EventFilter) (<-chan controlruntime.Event, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	// A terminal snapshot that predates this subscription is not a lost answer.
	var cursor runCursor
	if run, exists := subscriptionSnapshot(rt, filter.RunID); exists && !run.ID.IsBackground() {
		if _, terminal := terminalEventType(run.Status); terminal {
			cursor.finished = run.ID
		} else {
			cursor.active = run.ID
		}
	}
	events, err := rt.Events(streamCtx, filter)
	if err != nil || events == nil {
		cancel()
		return nil, err
	}
	out := make(chan controlruntime.Event)
	go func() {
		defer cancel()
		defer close(out)
		for {
			var ev controlruntime.Event
			var open bool
			select {
			case <-streamCtx.Done():
				return
			case ev, open = <-events:
			}
			if !open {
				// Bound retries even for backends returning a closed channel.
				select {
				case <-streamCtx.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
				next, err := rt.Events(streamCtx, filter)
				if err != nil || next == nil {
					return
				}
				events = next
				// Subscribe before reading the snapshot to cover the reconnect gap.
				recovered := cursor.recoverRun(streamCtx, rt, filter)
				if recovered == nil {
					continue
				}
				ev = *recovered
				cursor.active, cursor.finished, cursor.recovered = "", ev.RunID, ev.RunID
			} else if !cursor.observe(ev) {
				continue
			}
			select {
			case out <- ev:
			case <-streamCtx.Done():
				return
			}
		}
	}()
	return out, nil
}

// Task IDs survive multiple attempts. Their lifecycle and interactions are
// forwarded but never take ownership of foreground recovery.
type runCursor struct {
	active, finished, recovered controlruntime.RunID
}

func (c *runCursor) observe(ev controlruntime.Event) bool {
	id := ev.RunID
	switch {
	case id == "" || id.IsBackground():
		return true
	case id == c.recovered:
		return false // Late controls cannot reopen a settled run.
	case ev.IsRunTerminal():
		c.finished = id
		if c.active == id {
			c.active = ""
		}
	case id != c.finished:
		c.active = id
	}
	return true
}

func (c *runCursor) recoverRun(ctx context.Context, rt eventRuntime, filter controlruntime.EventFilter) *controlruntime.Event {
	if filter.RunID.IsBackground() {
		return nil
	}
	run, exists := subscriptionSnapshot(rt, filter.RunID)
	if exists && run.ID.IsBackground() {
		// CurrentRun falls back to the last history entry when idle. A worker
		// can be newer than the foreground terminal event that we missed.
		if c.active == "" {
			return nil
		}
		run, exists = subscriptionSnapshot(rt, c.active)
	}
	id := c.active
	if exists {
		id = run.ID
	}
	if id == "" || id == c.finished || id == c.recovered {
		return nil
	}
	if typ, terminal := terminalEventType(run.Status); exists && terminal {
		return terminalReceipt(rt, filter, run, typ)
	}
	// Only a full lifecycle subscriber owns interruption of lost controls.
	if len(filter.Types) != 0 || len(filter.Sources) != 0 || filter.SubAgentID != "" || filter.After != 0 {
		return nil
	}
	stopCtx, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	message := "Runtime event stream was interrupted. Please retry the affected task."
	if err := rt.CancelRun(stopCtx, id); err != nil {
		message = fmt.Sprintf("Runtime event stream was interrupted; cancellation failed: %v", err)
	}
	return &controlruntime.Event{
		Type: controlruntime.EventRunFailed, RunID: id,
		Source:  controlruntime.SourceRef{Kind: "runtime"},
		Payload: controlruntime.RunResult{Error: message},
	}
}

// Prefer the original receipt: a run snapshot omits stop reason, execution
// budget and event identity. Keep the subscriber's constraints on history reads.
func terminalReceipt(rt eventRuntime, filter controlruntime.EventFilter, run controlruntime.RunSnapshot, typ controlruntime.EventType) *controlruntime.Event {
	if len(filter.Types) != 0 && !slices.Contains(filter.Types, typ) {
		return nil
	}
	if reader, ok := rt.(interface {
		EventHistory(controlruntime.EventFilter) []controlruntime.Event
	}); ok {
		filter.RunID = run.ID
		filter.Types = []controlruntime.EventType{typ}
		if events := reader.EventHistory(filter); len(events) > 0 {
			return &events[len(events)-1]
		}
	}
	// The snapshot carries neither the terminal event's sequence nor its
	// emitting source. Those filters can only be satisfied by an actual event.
	if filter.After != 0 || len(filter.Sources) != 0 || filter.SubAgentID != "" {
		return nil
	}
	return &controlruntime.Event{
		SessionID: run.SessionID, Type: typ, RunID: run.ID, Source: controlruntime.SourceRef{Kind: "runtime"},
		Payload: controlruntime.RunResult{Output: run.Output, Error: run.Error, EvidenceIncomplete: run.EvidenceIncomplete},
	}
}

func terminalEventType(status controlruntime.RunStatus) (controlruntime.EventType, bool) {
	switch status {
	case controlruntime.RunDone:
		return controlruntime.EventRunDone, true
	case controlruntime.RunFailed:
		return controlruntime.EventRunFailed, true
	case controlruntime.RunCancelled:
		return controlruntime.EventRunCancelled, true
	default:
		return "", false
	}
}
