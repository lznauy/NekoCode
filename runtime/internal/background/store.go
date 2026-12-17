package background

import (
	"context"
	"fmt"

	backgroundstate "nekocode/runtime/internal/background/state"
)

func (b *Service) path(sessionID string) string {
	if fn := b.host.Storage.StatePath; fn != nil {
		return fn(sessionID)
	}
	return ""
}

// Persistent writers take mutationMu before mu. Storage drops only mu, so
// readers, worker progress and cancellation remain independent of disk latency.
func (b *Service) lockMutation() {
	b.mutationMu.Lock()
	b.mu.Lock()
}
func (b *Service) unlockMutation() {
	b.mu.Unlock()
	b.mutationMu.Unlock()
}

// Pin session ownership before taking the writer locks. Release in reverse
// order because dropping the last owner may itself need the state lock.
func (b *Service) beginSessionMutation(ctx context.Context, sessionID string) (func(), error) {
	release, err := b.Acquire(sessionID)
	if err != nil {
		return nil, err
	}
	b.lockMutation()
	done := func() {
		b.unlockMutation()
		release()
	}
	if err := ctx.Err(); err != nil {
		done()
		return nil, err
	}
	return done, nil
}

func (b *Service) recovery() backgroundstate.Recovery {
	return backgroundstate.Recovery{Deleted: b.host.Storage.Deleted, Usage: b.host.Storage.Usage, Result: b.recoverResult}
}

// Caller holds mu. Mutable collections are owned by persistent writers;
// progress callbacks change only copied scalar status and attempt fields.
func (b *Service) snapshotLocked(sessionID string) backgroundstate.Snapshot {
	state, _ := b.snapshotWithLocked(sessionID, nil, nil)
	return state
}

// Substitute a single proposed receipt while copying the session in history
// order. A missing update is never an insert except on first task admission.
func (b *Service) snapshotWithLocked(sessionID string, task *backgroundstate.Task, demand *backgroundstate.Demand) (backgroundstate.Snapshot, bool) {
	replaced := false
	tasks := make([]backgroundstate.Task, 0)
	for _, id := range b.order {
		if e := b.entries[id]; e != nil && e.SessionID == sessionID {
			if task != nil && id == task.ID {
				tasks = append(tasks, *task)
				replaced = true
			} else {
				tasks = append(tasks, e.Task)
			}
		}
	}
	demands := []backgroundstate.Demand{}
	for _, id := range b.demandOrder {
		if d := b.demands[id]; d != nil && d.SessionID == sessionID {
			if demand != nil && id == demand.ID {
				d = demand
				replaced = true
			}
			demands = append(demands, *d)
		}
	}
	return backgroundstate.Snapshot{Tasks: tasks, Demands: demands, RetiredUsage: b.retired[sessionID], RetiredByTask: b.retiredByTask[sessionID]}, replaced
}

func (b *Service) saveDemandLocked(d *backgroundstate.Demand, next backgroundstate.Demand) error {
	state, found := b.snapshotWithLocked(next.SessionID, nil, &next)
	if !found {
		return fmt.Errorf("demand %q missing from session snapshot", next.ID)
	}
	if err := b.saveStateLocked(next.SessionID, state); err != nil {
		return err
	}
	*d = next
	return nil
}

// saveTaskLocked keeps a proposed receipt private until storage accepts it.
func (b *Service) saveTaskLocked(e *backgroundEntry, next backgroundstate.Task) error {
	before := e.Task
	if next.Status != before.Status {
		// A reason describes one queue state. In particular a cancelled
		// or admitted receipt must stop advertising its former blocker.
		next.QueueReason = ""
	}
	state, found := b.snapshotWithLocked(next.SessionID, &next, nil)
	if !found {
		if b.entries[next.ID] != nil {
			return fmt.Errorf("task %q missing from session snapshot", next.ID)
		}
		state.Tasks = append(state.Tasks, next)
	}
	if err := b.saveStateLocked(next.SessionID, state); err != nil {
		return err
	}
	// Unrelated worker observations arriving during storage must survive an
	// update that did not itself change these fields.
	if next.Status == before.Status {
		next.Status = e.Status
	}
	if next.AttemptSeq == before.AttemptSeq {
		next.AttemptSeq = e.AttemptSeq
	}
	e.Task = next
	return nil
}

// Caller holds mutationMu and mu. Retaining mutationMu prevents an older
// snapshot or rollback from overwriting a newer accepted mutation.
func (b *Service) saveLocked(sessionID string) error {
	return b.saveStateLocked(sessionID, b.snapshotLocked(sessionID))
}

func (b *Service) saveStateLocked(sessionID string, state backgroundstate.Snapshot) error {
	err := func() error {
		b.mu.Unlock()
		defer b.mu.Lock()
		return state.Save(b.path(sessionID))
	}()
	if owner := b.owners[sessionID]; owner != nil && err == nil {
		owner.Dirty = false
	}
	return err
}
