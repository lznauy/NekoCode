package foreground

import (
	"context"
	"fmt"

	"nekocode/runtime/api"

	"nekocode/runtime/internal/core"
)

// CancellationState describes the lifecycle boundary observed atomically with
// cancellation. Only queued work can disappear without a terminal run event.
type CancellationState string

const (
	CancellationAbsent   CancellationState = "absent"
	CancellationQueued   CancellationState = "queued_removed"
	CancellationStarted  CancellationState = "started"
	CancellationTerminal CancellationState = "terminal"
)

type RunCancellation struct {
	RunID core.RunID        `json:"run_id,omitempty"`
	State CancellationState `json:"state"`
}

// CancelRunWithResult selects the current execution when id is empty. Admission
// and queued removal use the same mutation lock, so callers never infer whether
// a cancellation raced with the queued-to-started transition.
func (r *Runtime) CancelRunWithResult(ctx context.Context, id core.RunID) (RunCancellation, error) {
	if err := ctx.Err(); err != nil {
		return RunCancellation{}, err
	}
	if err := r.ensureOpen(); err != nil {
		return RunCancellation{}, err
	}
	if err := r.mutationMu.LockContext(ctx); err != nil {
		return RunCancellation{}, err
	}
	if err := r.ensureOpen(); err != nil {
		r.mutationMu.Unlock()
		return RunCancellation{}, err
	}
	r.mu.Lock()
	if id == "" {
		id = r.turn.id
	}
	current := r.turn.id
	r.mu.Unlock()
	result := RunCancellation{RunID: id, State: CancellationAbsent}
	if id == "" {
		r.mutationMu.Unlock()
		return result, nil
	}
	if id != current {
		if _, ok := r.LookupRun(id); ok {
			r.mutationMu.Unlock()
			result.State = CancellationTerminal
			return result, nil
		}
		if handled, err := r.background.CancelQueued(id); handled {
			r.mutationMu.Unlock()
			result.State = CancellationQueued
			return result, err
		}
	}
	turn, claimed, err := r.beginCancel(id)
	r.mutationMu.Unlock()
	if err != nil {
		return result, err
	}
	if !claimed {
		if turn.id != "" {
			result.State = CancellationTerminal
		}
		return result, nil
	}
	result.State = CancellationStarted
	turn.execution.stop()
	r.approvals.RejectRun(turn.id)
	r.questions.RejectRun(turn.id)
	go r.publishCancellation(turn, "cancelled")
	return result, turn.execution.lease.Wait(ctx)
}

// Select and claim under the same lock used by natural completion and Close.
func (r *Runtime) beginCancel(id core.RunID) (foregroundTurn, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return foregroundTurn{}, false, api.NewError(api.ErrorClosed, "cancel_run", "closed")
	}
	if id != "" && r.turn.id != "" && id != r.turn.id {
		return foregroundTurn{}, false, api.NewError(api.ErrorConflict, "cancel_run", fmt.Sprintf("run %s is not active; current run is %s", id, r.turn.id))
	}
	claimed := r.turn.claimTerminal(core.RunCancelled)
	return r.turn, claimed, nil
}
