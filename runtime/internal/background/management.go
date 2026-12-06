package background

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"nekocode/protocol"
	"nekocode/runtime/api"
)

// RetryBackgroundNotification replays review only, never the execution closure.
func (b *Service) RetryBackgroundNotification(ctx context.Context, sessionID, id string) error {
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
	e := b.entries[id]
	if b.closed || e == nil || e.SessionID != sessionID || e.cancel != nil || e.Delivery != "failed" {
		return fmt.Errorf("only failed result reviews may be retried")
	}
	if e.BudgetBinding != "" && e.callBudget == nil {
		return fmt.Errorf("this review requires its original connection's model call budget; the saved result is available for inspection")
	}
	next := e.Task
	next.Delivery, next.DeliveryError = "", ""
	if err := b.saveTaskLocked(e, next); err != nil {
		return err
	}
	b.Signal()
	return nil
}

func (b *Service) dependedOnLocked(id string) bool {
	for _, e := range b.entries {
		if e.Status != "queued" && e.Status != "waiting_dependencies" && e.cancel == nil {
			continue
		}
		for _, upstream := range e.After {
			if upstream == id {
				return true
			}
		}
	}
	return false
}

type blockedTask struct{ id, session string }

func (b *Service) resolveDependenciesLocked() ([]blockedTask, error) {
	var blocked []blockedTask
	// Registration only permits backward edges. Iterate so a blocked upstream
	// cascades in this wake even if admission order changes after recovery.
	for changed := true; changed; {
		changed = false
		for _, e := range b.entries {
			if e.Status != "waiting_dependencies" {
				continue
			}
			ready, failed := true, false
			for _, id := range e.After {
				up := b.entries[id]
				if up == nil || up.Status == "failed" || up.Status == "partial" || up.Status == "interrupted" || up.Status == "blocked" {
					failed = true
					break
				}
				if up.Status != "completed" || up.cancel != nil {
					ready = false
				}
			}
			if !failed && !ready {
				continue
			}
			next := e.Task
			if failed {
				next.Status = "blocked"
				next.Error = "upstream did not complete successfully"
			} else {
				next.Status = "queued"
			}
			if err := b.saveTaskLocked(e, next); err != nil {
				return blocked, fmt.Errorf("task %s dependency transition: %w", e.ID, err)
			}
			if failed {
				// Discard execution and release captured resources only after the
				// terminal dependency outcome is durably committed.
				e.work.Run = nil
				releaseBackgroundWork(e)
				blocked = append(blocked, blockedTask{id: e.ID, session: e.SessionID})
			}
			changed = true
		}
	}
	return blocked, nil
}

func (h backgroundHost) Usage(u protocol.BackgroundUsage) error {
	b := h.tasks
	b.lockMutation()
	defer b.unlockMutation()
	e := b.entries[h.id]
	if !h.owns(e) || e.cancel == nil {
		return fmt.Errorf("task is no longer active")
	}
	next := e.Task
	next.RecordUsage(api.BackgroundUsage(u))
	return b.saveTaskLocked(e, next)
}

func (b *Service) BackgroundUsage(sessionID string) (api.BackgroundUsage, error) {
	if err := b.host.EnsureOpen(); err != nil {
		return api.BackgroundUsage{}, err
	}
	if sessionID == "" {
		sessionID = b.host.Session()
	}
	view, doneReading, err := b.observation(sessionID)
	if err != nil {
		return api.BackgroundUsage{}, err
	}
	defer doneReading()
	view.mu.Lock()
	defer view.mu.Unlock()
	total := view.retired[sessionID]
	for _, e := range view.entries {
		if e.SessionID != sessionID {
			continue
		}
		total = total.Add(e.Usage)
	}
	return total, nil
}

// Eviction rolls back on write failure. Once the child history has been
// deleted, remove it locally and retain the lease to retry the receipt write.
func (b *Service) removeTaskLocked(e *backgroundEntry, historyDeleted bool) error {
	state := b.snapshotLocked(e.SessionID)
	for i, task := range state.Tasks {
		if task.ID == e.ID {
			state.Tasks = append(state.Tasks[:i], state.Tasks[i+1:]...)
			break
		}
	}
	state.RetiredByTask = maps.Clone(state.RetiredByTask)
	state.RetireUsage(e.Task)
	err := b.saveStateLocked(e.SessionID, state)
	if err != nil {
		if !historyDeleted {
			return err
		}
		b.markDirtyLocked(e.SessionID)
	}
	b.retired[e.SessionID] = state.RetiredUsage
	b.retiredByTask[e.SessionID] = state.RetiredByTask
	delete(b.entries, e.ID)
	for i, id := range b.order {
		if id == e.ID {
			b.order = append(b.order[:i], b.order[i+1:]...)
			break
		}
	}
	return err
}

// Caller owns the task mutex. Every accepted task releases captured resources,
// including those cancelled or blocked before their execution function starts.
func releaseBackgroundWork(e *backgroundEntry) {
	if e.work.Release != nil {
		release := e.work.Release
		e.work.Release = nil
		release()
	}
}

// AppendBackgroundTask addresses a particular task, never the foreground agent.
// Updates are applied between model turns; an in-progress tool is not interrupted.
func (b *Service) AppendBackgroundTask(ctx context.Context, sessionID, id, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.host.EnsureOpen(); err != nil {
		return err
	}
	text = strings.TrimSpace(text)
	if text == "" || len(text) > protocol.MaxBackgroundUpdateBytes {
		return fmt.Errorf("task update must contain 1–%d bytes", protocol.MaxBackgroundUpdateBytes)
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
	e := b.entries[id]
	if b.closed || e == nil || e.SessionID != sessionID {
		return fmt.Errorf("background task not found in session")
	}
	queued := e.Status == "queued" || e.Status == "waiting_dependencies"
	active := e.cancel != nil && (e.Status == "running" || strings.HasPrefix(e.Status, "waiting_"))
	if !queued && !active {
		return fmt.Errorf("task has ended; resume it explicitly")
	}
	next := e.Task
	if err := next.QueueUpdate(text); err != nil {
		return err
	}
	return b.saveTaskLocked(e, next)
}

// DeleteHistory removes the child's storage, results and receipt under the
// session ownership lease. The foreground caller holds admission through commit.
func (b *Service) DeleteHistory(ctx context.Context, parent, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	releaseOwner, ownerErr := b.Acquire(parent)
	if ownerErr != nil {
		return ownerErr
	}
	defer releaseOwner()
	b.lockMutation()
	defer b.unlockMutation()
	if err := ctx.Err(); err != nil {
		return err
	}
	e := b.entries[id]
	if e != nil && e.SessionID != parent {
		return fmt.Errorf("task belongs to another session")
	}
	if e != nil && (e.cancel != nil || e.Status == "queued" || e.Status == "waiting_dependencies" || e.Delivery == "claimed") || b.dependedOnLocked(id) {
		return fmt.Errorf("task is active or leased; cancel and wait before deletion")
	}
	if b.host.Storage.Delete == nil {
		return fmt.Errorf("task deletion unavailable")
	}
	b.mu.Unlock()
	deleteErr := b.host.Storage.Delete(parent, id)
	deleted := b.host.Storage.Deleted
	committed := deleteErr == nil || deleted != nil && deleted(parent, id)
	b.mu.Lock()
	if !committed {
		return deleteErr
	}
	if err := b.deleteResultsLocked(parent, id); err != nil {
		deleteErr = errors.Join(deleteErr, fmt.Errorf("history deleted; result cleanup failed, retry: %w", err))
	}
	var receiptErr error
	if e != nil {
		receiptErr = b.removeTaskLocked(e, true)
	} else if owner := b.owners[parent]; owner != nil && owner.Dirty {
		// A previous attempt already removed the local receipt. An explicit
		// retry acknowledges cleanup only after that version reaches disk.
		receiptErr = b.saveLocked(parent)
	}
	if receiptErr != nil {
		deleteErr = errors.Join(deleteErr, fmt.Errorf("history deleted; receipt cleanup failed, retry: %w", receiptErr))
	}
	return deleteErr
}
