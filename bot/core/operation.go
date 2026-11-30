package core

import (
	"context"
	"errors"
	"sync"
)

type operationKind uint8

const (
	foregroundOperation operationKind = iota
	projectRefresh
)

// Foreground requests can wait for an internal project refresh. Overlapping
// user operations still fail immediately, before either can bind a new host.
type operationGate struct {
	mu   sync.Mutex
	done chan struct{}
	kind operationKind
}

func (g *operationGate) acquire(ctx context.Context, kind operationKind) error {
	for {
		g.mu.Lock()
		done := g.done
		if done == nil {
			g.done = make(chan struct{})
			g.kind = kind
			g.mu.Unlock()
			return nil
		}
		wait := kind == projectRefresh || g.kind == projectRefresh
		g.mu.Unlock()
		if !wait {
			return errors.New("bot: another operation is running")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			if err := ctx.Err(); err != nil {
				return err
			}
		}
	}
}

func (g *operationGate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.done)
	g.done = nil
}
