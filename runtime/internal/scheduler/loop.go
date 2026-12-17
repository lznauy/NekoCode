// Package scheduler owns background dispatch policy and the retry loop.
package scheduler

import (
	"context"
	"time"
)

const RetryMin = 250 * time.Millisecond
const RetryMax = 5 * time.Second

// Backoff belongs to the work that was deferred. It never owns a timer.
type Backoff struct {
	Until time.Time
	delay time.Duration
}

func (b *Backoff) Advance(now time.Time) {
	b.delay = min(max(RetryMin, 2*b.delay), RetryMax)
	b.Until = now.Add(b.delay)
}

// Wake keeps remote observation independent of foreground admission retries.
type Wake struct {
	Poll    bool
	RetryAt time.Time
}

// Run owns a single timer. Other wakes may recheck work but cannot postpone
// a scheduled poll or cause an early admission retry.
func Run(ctx context.Context, wake <-chan struct{}, cycle func() (Wake, error), report func(error)) {
	var timer *time.Timer
	var retry <-chan time.Time
	var poll Backoff
	reported := false
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-retry:
		}
		next, err := cycle()
		if err != nil && !reported {
			report(err)
		}
		reported = err != nil
		at := next.RetryAt
		if next.Poll || err != nil {
			now := time.Now()
			if !poll.Until.After(now) {
				poll.Advance(now)
			}
			if at.IsZero() || poll.Until.Before(at) {
				at = poll.Until
			}
		} else {
			poll = Backoff{}
		}
		if at.IsZero() {
			if timer != nil {
				timer.Stop()
			}
			retry = nil
			continue
		}
		if timer == nil {
			timer = time.NewTimer(time.Until(at))
		} else {
			timer.Reset(time.Until(at))
		}
		retry = timer.C
	}
}
