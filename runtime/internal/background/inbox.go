package background

import (
	"context"
	"fmt"

	"nekocode/protocol"
	"nekocode/runtime/internal/backgroundstate"
	"nekocode/runtime/internal/core"
	"nekocode/util/modelbudget"
)

func (b *Service) DemandDone(id core.RunID) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if input := b.pending[id]; input != nil {
		return input.done
	}
	return nil
}

func (in *backgroundInput) acceptsDemand(d *backgroundstate.Demand) bool {
	return !d.Budgeted || in != nil && modelbudget.FromContext(in.ctx) != nil
}

func (b *Service) addDemandLocked(d backgroundstate.Demand) error {
	state := b.snapshotLocked(d.SessionID)
	evicted := core.RunID("")
	if len(state.Demands) >= backgroundstate.HistoryLimit {
		for i, old := range state.Demands {
			if old.Status == "done" || old.Status == "cancelled" {
				evicted = old.ID
				state.Demands = append(state.Demands[:i], state.Demands[i+1:]...)
				break
			}
		}
	}
	if len(state.Demands) >= backgroundstate.HistoryLimit {
		return fmt.Errorf("demand history is full; inspect and discard pending receipts first")
	}
	state.Demands = append(state.Demands, d)
	if err := b.saveStateLocked(d.SessionID, state); err != nil {
		return err
	}
	if evicted != "" {
		delete(b.demands, evicted)
		for i, id := range b.demandOrder {
			if id == evicted {
				b.demandOrder = append(b.demandOrder[:i], b.demandOrder[i+1:]...)
				break
			}
		}
	}
	b.demands[d.ID] = &d
	b.demandOrder = append(b.demandOrder, d.ID)
	return nil
}

func (b *Service) saveDemandLocked(d *backgroundstate.Demand, next backgroundstate.Demand) error {
	state := b.snapshotLocked(next.SessionID)
	for i := range state.Demands {
		if state.Demands[i].ID == next.ID {
			state.Demands[i] = next
			break
		}
	}
	if err := b.saveStateLocked(next.SessionID, state); err != nil {
		return err
	}
	*d = next
	return nil
}

func (b *Service) BackgroundDemands(sessionID string) ([]backgroundstate.Demand, error) {
	if err := b.host.EnsureOpen(); err != nil {
		return nil, err
	}
	if sessionID == "" {
		sessionID = b.host.Session()
	}
	view, doneReading, err := b.observation(sessionID)
	if err != nil {
		return nil, err
	}
	defer doneReading()
	view.mu.Lock()
	defer view.mu.Unlock()
	out := []backgroundstate.Demand{}
	for _, id := range view.demandOrder {
		if item := view.demands[id]; item.SessionID == sessionID {
			out = append(out, *item)
		}
	}
	return out, nil
}

// ResumeDemand requeues an unstarted receipt for the role selected at admission.
func (b *Service) ResumeDemand(ctx context.Context, sessionID string, id core.RunID, scope protocol.TaskRoleScope) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	releaseOwner, ownerErr := b.Acquire(sessionID)
	if ownerErr != nil {
		return ownerErr
	}
	defer releaseOwner()
	b.lockMutation()
	if err := ctx.Err(); err != nil {
		b.unlockMutation()
		return err
	}
	d := b.demands[id]
	if b.closed || d == nil || d.SessionID != sessionID || d.Status != "pending" {
		b.unlockMutation()
		return fmt.Errorf("only unstarted recovered demands may be resumed")
	}
	if d.Owner != scope.Role {
		b.unlockMutation()
		return protocol.ErrTaskRoleChanged
	}
	original := b.pending[id]
	if original != nil && !original.handedOff {
		b.unlockMutation()
		return fmt.Errorf("demand is already resuming")
	}
	if !original.acceptsDemand(d) {
		b.unlockMutation()
		return fmt.Errorf("this demand requires its original connection's model call budget; submit a new demand to use this connection")
	}
	if b.queuedInputCountLocked() >= backgroundQueueLimit {
		b.unlockMutation()
		return fmt.Errorf("coordinator input queue is full")
	}
	next := *d
	next.Status = "queued"
	next.Budgeted = d.Budgeted || modelbudget.FromContext(ctx) != nil
	if err := b.saveDemandLocked(d, next); err != nil {
		b.unlockMutation()
		return err
	}
	if original != nil {
		// Keep the original budget and completion channel for local waiters.
		if modelbudget.FromContext(original.ctx) == nil {
			original.ctx = modelbudget.WithBudget(original.ctx, modelbudget.FromContext(ctx))
		}
		original.handedOff = false
	} else {
		inputCtx, cancel := context.WithCancel(modelbudget.WithRole(modelbudget.WithBudget(b.ctx, modelbudget.FromContext(ctx)), modelbudget.Coordinator, ""))
		in := &backgroundInput{input: d.Input, sessionID: sessionID, id: id, ctx: inputCtx, cancel: cancel, done: make(chan struct{})}
		b.inputs = append(b.inputs, in)
		b.pending[id] = in
	}
	b.unlockMutation()
	b.signalScheduler(true)
	return nil
}

func (b *Service) DiscardBackgroundDemand(ctx context.Context, sessionID string, id core.RunID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.host.EnsureOpen(); err != nil {
		return err
	}
	releaseOwner, ownerErr := b.Acquire(sessionID)
	if ownerErr != nil {
		return ownerErr
	}
	defer releaseOwner()
	b.lockMutation()
	defer b.unlockMutation()
	if err := ctx.Err(); err != nil {
		return err
	}
	d := b.demands[id]
	if b.closed || d == nil || d.SessionID != sessionID {
		return fmt.Errorf("demand not found in session")
	}
	if d.Status != "pending" && d.Status != "interrupted" && d.Status != "failed" {
		return fmt.Errorf("cancel a live demand through its run ID")
	}
	next := *d
	next.Status = "cancelled"
	if err := b.saveDemandLocked(d, next); err != nil {
		return err
	}
	if in := b.pending[id]; in != nil {
		in.cancel()
		b.removePendingInputLocked(in)
	}
	return nil
}
