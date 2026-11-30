// Package scheduler owns background dispatch policy and the retry loop.
package scheduler

import (
	"context"
	"time"
)

const RetryMin = 250 * time.Millisecond
const RetryMax = 5 * time.Second

// Run retries unavailable work with a single bounded timer. Only the owner of
// Run calls cycle; external submissions may coalesce any number of wakes.
func Run(ctx context.Context, wake <-chan struct{}, cycle func() (bool, error), report func(error)) {
	// The service loop owns the timer so retries are bounded, deduplicated and
	// cancelled with the runtime, without detached timer callbacks.
	var timer *time.Timer
	var retry <-chan time.Time
	delay := RetryMin
	retrying := false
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
			retry = nil
		}
		waiting, err := cycle()
		if err != nil || waiting {
			if !retrying && err != nil {
				report(err)
			}
			retrying = err != nil
			if retry == nil {
				if timer == nil {
					timer = time.NewTimer(delay)
				} else {
					timer.Reset(delay)
				}
				retry = timer.C
				delay = min(2*delay, RetryMax)
			}
		} else {
			if timer != nil {
				timer.Stop()
			}
			retry = nil
			delay = RetryMin
			retrying = false
		}
	}
}
