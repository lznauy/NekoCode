package broker

import (
	"fmt"
	"sync"

	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
)

// A request may be answered synchronously by an event observer. The side
// finishing last (request publication or resolution) owns the terminal event.
type request[V interface{ Clone() V }, R any] struct {
	owner     core.RunID
	done      <-chan struct{}
	event     core.Event
	view      V
	reply     chan R
	result    R
	published bool
}

type pendingRequests[V interface{ Clone() V }, R any] struct {
	mu                  sync.Mutex
	pending             map[string]*request[V, R]
	closed              bool
	eventBus            *eventbus.EventBus
	source              core.SourceRef
	runID               func() core.RunID
	kind                string
	requested, resolved core.EventType
	rejected            R
	// complete validates before changing the view. Rejection is always valid.
	complete func(*V, R) error
}

func (b *pendingRequests[V, R]) currentRunID() core.RunID {
	if b.runID == nil {
		return ""
	}
	return b.runID()
}

func (b *pendingRequests[V, R]) register(id string, owner, run core.RunID, session string, done <-chan struct{}, view V) func() R {
	rec := &request[V, R]{owner: owner, done: done, view: view, reply: make(chan R, 1),
		event: core.Event{RunID: run, SessionID: session, Source: b.source}}
	if owner != run {
		rec.event.RecordingRunID = &owner
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	if b.pending == nil {
		b.pending = make(map[string]*request[V, R])
	}
	b.pending[id] = rec
	event := rec.event
	event.Type, event.Payload = b.requested, rec.view.Clone()
	b.mu.Unlock()

	b.eventBus.Publish(event)
	b.mu.Lock()
	rec.published = true
	resolved := b.pending[id] != rec
	b.mu.Unlock()
	if resolved {
		b.publishResolved([]*request[V, R]{rec})
	}
	return func() R {
		select {
		case reply := <-rec.reply:
			return reply
		case <-done:
			_ = b.resolve(id, b.rejected)
			return <-rec.reply
		}
	}
}

func (b *pendingRequests[V, R]) resolve(id string, reply R) error {
	b.mu.Lock()
	rec := b.pending[id]
	if rec == nil {
		b.mu.Unlock()
		return fmt.Errorf("runtime: %s %s not pending", b.kind, id)
	}
	var expired error
	select {
	case <-rec.done:
		expired = fmt.Errorf("runtime: %s %s expired", b.kind, id)
		reply = b.rejected
	default:
	}
	if err := b.complete(&rec.view, reply); err != nil {
		b.mu.Unlock()
		return err
	}
	delete(b.pending, id)
	rec.result = reply
	publish := rec.published
	b.mu.Unlock()
	if publish {
		b.publishResolved([]*request[V, R]{rec})
	}
	return expired
}

func (b *pendingRequests[V, R]) Pending() []V {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]V, 0, len(b.pending))
	for _, rec := range b.pending {
		out = append(out, rec.view.Clone())
	}
	return out
}

func (b *pendingRequests[V, R]) RejectAll() { b.rejectAll(false, "") }
func (b *pendingRequests[V, R]) Close()     { b.rejectAll(true, "") }
func (b *pendingRequests[V, R]) RejectRun(id core.RunID) {
	if id != "" {
		b.rejectAll(false, id)
	}
}

func (b *pendingRequests[V, R]) rejectAll(closeBroker bool, onlyRun core.RunID) {
	b.mu.Lock()
	b.closed = b.closed || closeBroker
	var ready []*request[V, R]
	for id, rec := range b.pending {
		if onlyRun != "" && rec.owner != onlyRun {
			continue
		}
		_ = b.complete(&rec.view, b.rejected)
		rec.result = b.rejected
		if rec.published {
			ready = append(ready, rec)
		}
		delete(b.pending, id)
	}
	b.mu.Unlock()
	b.publishResolved(ready)
}

// All terminal projections must commit before any worker is released.
func (b *pendingRequests[V, R]) publishResolved(records []*request[V, R]) {
	if len(records) == 0 {
		return
	}
	events := make([]core.Event, len(records))
	for i, rec := range records {
		events[i] = rec.event
		events[i].Type, events[i].Payload = b.resolved, rec.view.Clone()
	}
	b.eventBus.PublishCommitted(events, func() {
		for _, rec := range records {
			rec.reply <- rec.result
		}
	})
}
