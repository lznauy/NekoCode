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
			return reader.LookupRun(id)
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
	// Establish the baseline before subscribing so runs completed during a
	// later reconnect can be distinguished from preexisting history.
	var initialFinishedRun controlruntime.RunID
	if run, exists := subscriptionSnapshot(rt, filter.RunID); exists {
		if _, terminal := terminalEventType(run.Status); terminal {
			initialFinishedRun = run.ID
		}
	}
	events, err := rt.Events(streamCtx, filter)
	if err != nil {
		cancel()
		return nil, err
	}
	if events == nil {
		cancel()
		return nil, nil
	}
	out := make(chan controlruntime.Event)
	go func() {
		defer cancel()
		defer close(out)
		var lastRun controlruntime.RunID
		var finishedRun controlruntime.RunID
		var interrupted controlruntime.RunID
		send := func(ev controlruntime.Event) bool {
			select {
			case out <- ev:
				return true
			case <-streamCtx.Done():
				return false
			}
		}
		for {
			select {
			case <-streamCtx.Done():
				return
			case ev, ok := <-events:
				if !ok {
					if streamCtx.Err() != nil {
						return
					}
					// Also bounds retries for implementations that repeatedly
					// return an already-closed channel.
					timer := time.NewTimer(100 * time.Millisecond)
					select {
					case <-timer.C:
					case <-streamCtx.Done():
						timer.Stop()
						return
					}
					next, err := rt.Events(streamCtx, filter)
					if err != nil || next == nil {
						return
					} // Runtime shutdown closes subscriptions.
					events = next
					// Read after subscribing: a task may finish in the reconnect
					// gap. Its snapshot supplies the terminal event we missed.
					affected := lastRun
					var recovered *controlruntime.Event
					if run, exists := subscriptionSnapshot(rt, filter.RunID); exists {
						affected = run.ID
						if typ, terminal := terminalEventType(run.Status); terminal {
							if run.ID == initialFinishedRun && lastRun != run.ID {
								affected = ""
							} else {
								recovered = terminalReceipt(rt, filter, run, typ)
								if recovered == nil {
									affected = ""
								}
							}
						}
					}
					if affected == finishedRun || affected == interrupted {
						affected = ""
					}
					if affected == "" {
						continue
					}
					if recovered != nil {
						finishedRun, interrupted, lastRun = affected, affected, ""
						if !send(*recovered) {
							return
						}
						continue
					}
					// A filtered stream can observe a subset of events from many runs.
					// Only a full lifecycle subscription owns interruption of lost controls.
					if len(filter.Types) != 0 || len(filter.Sources) != 0 || filter.SubAgentID != "" || filter.After != 0 {
						continue
					}
					stopCtx, stop := context.WithTimeout(streamCtx, time.Second)
					cancelErr := rt.CancelRun(stopCtx, affected)
					stop()
					message := "Runtime event stream was interrupted. Please retry the affected task."
					if cancelErr != nil {
						message = fmt.Sprintf("Runtime event stream was interrupted; cancellation failed: %v", cancelErr)
					}
					// Settle once even if cancellation times out. Queued controls
					// from this run must not reopen an already-failed interaction.
					finishedRun, interrupted, lastRun = affected, affected, ""
					if !send(controlruntime.Event{
						Type: controlruntime.EventRunFailed, RunID: affected,
						Source:  controlruntime.SourceRef{Kind: "runtime"},
						Payload: controlruntime.RunResult{Error: message},
					}) {
						return
					}
					continue
				}
				if interrupted != "" && ev.RunID == interrupted {
					continue // The recovered run is already settled, including its controls.
				}
				if ev.RunID != "" && ev.RunID != finishedRun {
					lastRun = ev.RunID
				}
				if ev.RunID != "" && (ev.Type == controlruntime.EventRunDone || ev.Type == controlruntime.EventRunFailed || ev.Type == controlruntime.EventRunCancelled) {
					finishedRun = ev.RunID
					if lastRun == ev.RunID {
						lastRun = ""
					}
				}
				if !send(ev) {
					return
				}
			}
		}
	}()
	return out, nil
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
