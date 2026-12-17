package background

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	done, err := b.beginSessionMutation(ctx, sessionID)
	if err != nil {
		return err
	}
	defer done()
	e := b.entries[id]
	if b.closed || e == nil || e.SessionID != sessionID || e.hasWorkLocked() || e.Delivery != "failed" {
		return fmt.Errorf("only failed result reviews may be retried")
	}
	if !e.review().BudgetAvailable() {
		return fmt.Errorf("this review requires its original connection's model call budget; the saved result is available for inspection")
	}
	next := e.Task
	next.SetDelivery("")
	if err := b.saveTaskLocked(e, next); err != nil {
		return err
	}
	b.Signal()
	return nil
}

func (b *Service) dependedOnLocked(id string) bool {
	for _, e := range b.entries {
		if !e.hasWorkLocked() {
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

type dependencyChange struct{ id, session, status string }

func (b *Service) dependencyStatusLocked(e *backgroundEntry, pending map[string]string) string {
	ready := true
	for _, id := range e.After {
		up := b.entries[id]
		if up == nil || pending[id] == "blocked" {
			return "blocked"
		}
		switch up.Status {
		case "failed", "partial", "interrupted", "blocked":
			return "blocked"
		case "completed":
			ready = ready && up.cancel == nil
		default:
			ready = false
		}
	}
	if ready {
		return "queued"
	}
	return ""
}

// Resumes retain their history position, so a dependent can precede its
// upstream. Resolve in history order first. A newly queued task cannot
// unblock another task until the worker finishes.
func (b *Service) dependencyChangesLocked(pending map[string]string, sessions map[string]bool) {
	var failures []string
	waiting := 0
	mark := func(e *backgroundEntry, status string) {
		pending[e.ID] = status
		sessions[e.SessionID] = true
		if status == "blocked" {
			failures = append(failures, e.ID)
		}
	}
	for _, id := range b.order {
		e := b.entries[id]
		if e.publishingQueue || e.Status != "waiting_dependencies" {
			continue
		}
		if status := b.dependencyStatusLocked(e, pending); status != "" {
			mark(e, status)
		} else {
			waiting++
		}
	}
	if waiting == 0 || len(failures) == 0 {
		return
	}

	// Index unresolved edges only when a failure can still propagate.
	dependents := make(map[string][]string, waiting)
	for i, id := range b.order {
		e := b.entries[id]
		if e.publishingQueue || e.Status != "waiting_dependencies" || pending[id] != "" {
			continue
		}
		for _, up := range e.After {
			if siblings := dependents[up]; siblings != nil {
				dependents[up] = append(siblings, id)
			} else {
				// Borrow the first ID from history. Clip so appending siblings
				// can never overwrite subsequent tasks.
				dependents[up] = slices.Clip(b.order[i : i+1])
			}
		}
	}
	for i := 0; i < len(failures); i++ {
		for _, id := range dependents[failures[i]] {
			if pending[id] == "" {
				mark(b.entries[id], "blocked")
			}
		}
	}
}

// Commit the cascade in snapshot order, independent of discovery order.
func (b *Service) resolveDependenciesLocked(limit int, releases *workReleases) ([]dependencyChange, error) {
	pending := make(map[string]string)
	sessions := make(map[string]bool)
	b.dependencyChangesLocked(pending, sessions)
	var changes []dependencyChange
	var err error
	for session := range sessions {
		state := b.snapshotLocked(session)
		for i := range state.Tasks {
			task := &state.Tasks[i]
			if status := pending[task.ID]; status != "" {
				task.Status, task.QueueReason = status, b.slots.Reason(status, limit)
				if status == "blocked" {
					task.Error = "upstream did not complete successfully"
				}
			}
		}
		if saveErr := b.saveStateLocked(session, state); saveErr != nil {
			err = errors.Join(err, fmt.Errorf("session %s dependency transition: %w", session, saveErr))
			continue
		}
		for i := range state.Tasks {
			task := &state.Tasks[i]
			if pending[task.ID] == "" {
				continue
			}
			e := b.entries[task.ID]
			e.Status, e.QueueReason, e.Error = task.Status, task.QueueReason, task.Error
			if task.Status == "blocked" {
				releases.take(e)
			}
			changes = append(changes, dependencyChange{id: e.ID, session: session, status: task.Status})
		}
	}
	return changes, err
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

// Detach work once under the task lock. Host callbacks may reenter the
// scheduler, so invoke them only after releasing all mutation and admission locks.
type workReleases []func()

func (r *workReleases) take(e *backgroundEntry) {
	if e.release != nil {
		*r = append(*r, e.release)
	}
	e.run, e.release = nil, nil
}

func (r *workReleases) run() {
	for _, release := range *r {
		release()
	}
	*r = nil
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
	done, err := b.beginSessionMutation(ctx, sessionID)
	if err != nil {
		return err
	}
	defer done()
	e := b.entries[id]
	if b.closed || e == nil || e.SessionID != sessionID {
		return fmt.Errorf("background task not found in session")
	}
	if !protocol.TaskActive(e.Status) || (e.cancel == nil && !protocol.TaskQueued(e.Status)) {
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
	done, err := b.beginSessionMutation(ctx, parent)
	if err != nil {
		return err
	}
	defer done()
	e := b.entries[id]
	if e != nil && e.SessionID != parent {
		return fmt.Errorf("task belongs to another session")
	}
	// A committed execution publishes from its own identity. History can
	// already be removed if the deletion marker will prevent ID reuse. A
	// queued receipt still needs its entry until publication finishes.
	reserved := e != nil && (e.publishingQueue || e.cancel != nil && b.host.Storage.Deleted == nil)
	if reserved || e != nil && e.Activity().InFlight() || b.dependedOnLocked(id) {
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
