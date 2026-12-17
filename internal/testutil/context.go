package testutil

import (
	"context"
	"sync"
)

type observedContext struct {
	context.Context
	notify func()
}

func (c observedContext) Done() <-chan struct{} {
	c.notify()
	return c.Context.Done()
}

// ObserveDone signals the first call to Done, allowing a test to coordinate
// with a cancellable wait without relying on when its goroutine is scheduled.
func ObserveDone(ctx context.Context) (context.Context, <-chan struct{}) {
	reached := make(chan struct{})
	return observedContext{ctx, sync.OnceFunc(func() { close(reached) })}, reached
}
