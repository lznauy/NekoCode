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

// AcquireInteraction serializes interactive prompts. A queued child reports its wait
// until the release callback commits, allowing observers to reenter the runtime.
func (l *Lease) AcquireInteraction(done <-chan struct{}, publish func(uint64, bool, func())) (func(), bool) {
	select {
	case <-done:
		return nil, false
	default:
	}
	var finishWait func(func())
	select {
	case l.interaction <- struct{}{}:
	default:
		if publish != nil {
			id := l.interactionID.Add(1)
			publish(id, true, nil)
			finishWait = func(commit func()) { publish(id, false, commit) }
		}
		select {
		case <-done:
			if finishWait != nil {
				finishWait(nil)
			}
			return nil, false
		case l.interaction <- struct{}{}:
		}
	}

	unlock := func() { <-l.interaction }
	release := unlock
	if finishWait != nil {
		// Release at commit so observers can synchronously request the next slot.
		release = func() { finishWait(unlock) }
	}
	// Both cases may have been ready. Give cancellation precedence after acquisition.
	select {
	case <-done:
		release()
		return nil, false
	default:
		return release, true
	}
}
