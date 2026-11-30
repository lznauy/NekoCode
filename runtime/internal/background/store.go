package background

import (
	"nekocode/runtime/internal/backgroundstate"
	"nekocode/runtime/internal/core"
)

func (b *Service) RecordingTarget(task string) (core.RunID, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[task]; e != nil && e.recording {
		return e.interactionID, e.SessionID
	}
	return "", ""
}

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

func (b *Service) recovery() backgroundstate.Recovery {
	return backgroundstate.Recovery{Deleted: b.host.Storage.Deleted, Usage: b.host.Storage.Usage, Result: b.recoverResult}
}

// Caller holds mu. Mutable collections are owned by persistent writers;
// progress callbacks change only copied scalar status and attempt fields.
func (b *Service) snapshotLocked(sessionID string) backgroundstate.Snapshot {
	tasks := make([]backgroundstate.Task, 0)
	for _, id := range b.order {
		if e := b.entries[id]; e != nil && e.SessionID == sessionID {
			tasks = append(tasks, e.Task)
		}
	}
	demands := []backgroundstate.Demand{}
	for _, id := range b.demandOrder {
		if d := b.demands[id]; d.SessionID == sessionID {
			demands = append(demands, *d)
		}
	}
	return backgroundstate.Snapshot{Tasks: tasks, Demands: demands, RetiredUsage: b.retired[sessionID], RetiredByTask: b.retiredByTask[sessionID]}
}

// saveTaskLocked keeps a proposed receipt private until storage accepts it.
func (b *Service) saveTaskLocked(e *backgroundEntry, next backgroundstate.Task) error {
	before := e.Task
	if next.Status != before.Status {
		// A reason describes one queue state. In particular a cancelled
		// or admitted receipt must stop advertising its former blocker.
		next.QueueReason = ""
		if next.Status == "waiting_dependencies" {
			next.QueueReason = next.Status
		}
	}
	state := b.snapshotLocked(next.SessionID)
	found := false
	for i := range state.Tasks {
		if state.Tasks[i].ID == next.ID {
			state.Tasks[i] = next
			found = true
			break
		}
	}
	if !found {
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
