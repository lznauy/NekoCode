package runcontrol

import (
	"context"
	"sync"
	"sync/atomic"
)

// Lease admits callbacks for one run and drains them after deactivation.
type Lease struct {
	mu            sync.Mutex
	drained       chan struct{}
	drainOnce     sync.Once
	interaction   chan struct{}
	interactionID atomic.Uint64
	active        bool
	inFlight      int
}

func NewLease() *Lease {
	return &Lease{active: true, drained: make(chan struct{}), interaction: make(chan struct{}, 1)}
}

func (l *Lease) Guard(fn func()) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	if !l.active {
		l.mu.Unlock()
		return false
	}
	l.inFlight++
	l.mu.Unlock()

	defer func() {
		l.mu.Lock()
		l.inFlight--
		l.signalDrainedLocked()
		l.mu.Unlock()
	}()
	fn()
	return true
}

func (l *Lease) Deactivate() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.active = false
	l.signalDrainedLocked()
	l.mu.Unlock()
}

func (l *Lease) Wait(ctx context.Context) error {
	if l == nil {
		return nil
	}
	select {
	case <-l.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *Lease) signalDrainedLocked() {
	if !l.active && l.inFlight == 0 {
		l.drainOnce.Do(func() { close(l.drained) })
	}
}

func (l *Lease) acquireInteraction(done <-chan struct{}) bool {
	select {
	case l.interaction <- struct{}{}:
		return true
	case <-done:
		return false
	}
}

// AcquireInteraction serializes interactive prompts. A queued child reports its wait
// until the release callback commits, allowing observers to reenter the runtime.
func (l *Lease) AcquireInteraction(done <-chan struct{}, publish func(uint64, bool, func())) (func(), bool) {
	release := func() { <-l.interaction }
	select {
	case l.interaction <- struct{}{}:
		return release, true
	default:
	}
	if publish == nil {
		return release, l.acquireInteraction(done)
	}
	id := l.interactionID.Add(1)
	publish(id, true, nil)
	if !l.acquireInteraction(done) {
		publish(id, false, nil)
		return nil, false
	}
	// Keep the interval open through registration and reply, so the two
	// sources of waiting evidence overlap across the queue-to-broker handoff.
	// Release at commit so ordinary observers can synchronously request the next slot.
	return func() { publish(id, false, release) }, true
}
