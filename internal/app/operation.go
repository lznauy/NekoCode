package app

import (
	"context"
	"errors"
	"sync"

	"nekocode/protocol"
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
	host protocol.RunHost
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
	g.host = nil
	close(g.done)
	g.done = nil
}

// The host is visible only during the callback portion of an admitted
// operation. Never hold the gate lock while invoking the host.
func (g *operationGate) bindHost(ctx context.Context, host protocol.RunHost) context.Context {
	g.mu.Lock()
	g.host = host
	g.mu.Unlock()
	if reader, ok := host.(protocol.BackgroundResultReader); ok {
		return protocol.WithBackgroundResultReader(ctx, reader)
	}
	return ctx
}

func (g *operationGate) currentHost() protocol.RunHost {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.host
}

func (g *operationGate) phase(phase string) {
	if host := g.currentHost(); host != nil {
		host.Phase(phase)
	}
}

func (g *operationGate) todos(items []protocol.TodoItem) {
	if host := g.currentHost(); host != nil {
		host.Todos(items)
	}
}

func (g *operationGate) ask(request protocol.QuestionRequest) protocol.QuestionReply {
	if host := g.currentHost(); host != nil {
		return host.Ask(request)
	}
	return protocol.QuestionReply{Rejected: true}
}

func (g *operationGate) confirmSource() protocol.ConfirmFunc {
	if host := g.currentHost(); host != nil {
		return host.Confirm
	}
	return nil
}

func (g *operationGate) compaction(event protocol.CompactionEvent) {
	if host := g.currentHost(); host != nil {
		host.Step(protocol.StepEvent{Action: protocol.StepActionCompaction, Compaction: &event})
	}
}
