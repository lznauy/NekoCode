package foreground

import (
	"context"

	"nekocode/runtime/internal/core"
)

// WaitRun waits until the identified run has completed all lifecycle cleanup.
// It is safe to call after receiving a terminal run event.
func (r *Runtime) WaitRun(ctx context.Context, runID core.RunID) error {
	if queuedDone := r.background.DemandDone(runID); queuedDone != nil {
		select {
		case <-queuedDone:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.waitActiveRun(ctx, runID)
}

func (r *Runtime) waitActiveRun(ctx context.Context, runID core.RunID) error {
	r.mu.Lock()
	if runID == "" || r.turn.id != runID || r.turn.status == core.RunIdle {
		r.mu.Unlock()
		return nil
	}
	done := r.turn.execution.done
	r.mu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
