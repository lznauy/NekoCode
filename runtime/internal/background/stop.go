package background

import (
	"context"
	"fmt"
	"slices"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

// Once settlement starts the attempt owns its outcome.
func (e *backgroundEntry) cancelRunningLocked() bool {
	if e.settling || e.cancel == nil {
		return false
	}
	e.cancel()
	return true
}

func (b *Service) rejectInteractions(owner core.RunID) {
	b.host.Approvals.RejectRun(owner)
	b.host.Questions.RejectRun(owner)
}

// A pending queue publisher also owns any interruption that arrives during
// its callback. Keep the ID reserved until the last notice is delivered.
func (e *backgroundEntry) claimInterruptionLocked() bool {
	if e.publishingQueue {
		return false
	}
	e.publishingQueue = true
	return true
}

func queuedInterruption(id string) protocol.StepEvent {
	return protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: id, SubAgentStatus: "interrupted"}
}

func (b *Service) CancelBackgroundTask(ctx context.Context, sessionID, id string) error {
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
	// Running cancellation changes no durable state. Signal it under the short
	// state lock; execute will persist the final outcome after the worker exits.
	b.mu.Lock()
	if err := ctx.Err(); err != nil {
		b.mu.Unlock()
		return err
	}
	e := b.entries[id]
	if e == nil || e.SessionID != sessionID || !protocol.TaskRoleFromContext(ctx).Allows(e.Owner) {
		b.mu.Unlock()
		return fmt.Errorf("background task not found in session")
	}
	if protocol.TaskQueued(e.Status) {
		b.mu.Unlock()
		return b.cancelQueued(ctx, id, e)
	}
	owner := e.interactionID
	cancelled := e.cancelRunningLocked()
	b.mu.Unlock()
	if cancelled {
		b.rejectInteractions(owner)
	}
	return nil
}

// Dispatch keeps the same entry. A resume replaces it, even if the task ID
// is unchanged. Never redirect an earlier cancellation to that new submission.
func (b *Service) cancelQueued(ctx context.Context, id string, expected *backgroundEntry) error {
	b.lockMutation()
	if err := ctx.Err(); err != nil {
		b.unlockMutation()
		return err
	}
	e := b.entries[id]
	if e != expected {
		b.unlockMutation()
		return fmt.Errorf("background task changed before cancellation")
	}
	owner, sessionID := e.interactionID, e.SessionID
	queued := protocol.TaskQueued(e.Status)
	var err error
	var releases workReleases
	cancelled := e.cancelRunningLocked()
	if queued {
		next := e.Task
		next.Interrupt("cancelled before execution")
		err = b.saveTaskLocked(e, next)
		if err == nil {
			releases.take(e)
		}
	}
	announce := queued && err == nil && e.claimInterruptionLocked()
	b.unlockMutation()
	releases.run()
	if queued || cancelled {
		b.rejectInteractions(owner)
	}
	if announce {
		b.publishQueueStep(queuedInterruption(id), sessionID)
	}
	b.Signal()
	return err
}

// StopBackgroundTasks stops this session's coordination and execution together.
// Unlike CancelRun, it also discards queued demands and suppresses result review
// for the stopped batch. New user demands can start a fresh batch afterwards.
func (b *Service) StopBackgroundTasks(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.host.EnsureOpen(); err != nil {
		return err
	}
	if sessionID == "" {
		sessionID = b.host.Session()
	}
	releaseOwner, ownerErr := b.Acquire(sessionID)
	if ownerErr != nil {
		return ownerErr
	}
	defer releaseOwner()
	// Signal workers before waiting for admission or storage. The sweep also
	// captures work admitted while waiting for either lock.
	b.signalStop(sessionID)
	batch, err := b.stopBatch(ctx, sessionID)
	if batch == nil {
		return err
	}
	batch.releases.run()
	for _, id := range batch.queued {
		b.publishQueueStep(queuedInterruption(id), sessionID)
	}
	for _, owner := range batch.owners {
		b.rejectInteractions(owner)
	}
	if batch.finish != nil {
		batch.finish()
	}
	b.Signal()
	if err == nil && sessionID == b.host.Session() && !protocol.HasCommandStatusDisplay(ctx) {
		b.host.Notify(fmt.Sprintf("已停止 %d 项后台任务；%d 项已结束但尚未消费的结果不再自动验收，结果记录仍保留，可在子任务详情中查看。", batch.stopped, len(batch.owners)-batch.stopped))
	}
	return err
}

func (b *Service) signalStop(sessionID string) {
	b.mu.Lock()
	if b.coordinator != nil && b.coordinator.sessionID == sessionID {
		b.coordinator.cancel()
	}
	for _, e := range b.entries {
		if e.SessionID == sessionID {
			e.cancelRunningLocked()
		}
	}
	for _, in := range b.inputs {
		if in.sessionID == sessionID {
			in.cancel()
		}
	}
	b.mu.Unlock()
}

// A non-nil batch needs cleanup outside the admission and mutation locks,
// including when the stop took effect locally but storage failed.
type stoppedBatch struct {
	finish   func()
	releases workReleases
	owners   []core.RunID
	queued   []string
	stopped  int
}

func (b *Service) stopBatch(ctx context.Context, sessionID string) (*stoppedBatch, error) {
	if err := b.host.Gate.LockContext(ctx); err != nil {
		return nil, err
	}
	defer b.host.Gate.Unlock()
	if err := b.host.EnsureOpen(); err != nil {
		return nil, err
	}
	// Already admitted submissions must finish or observe cancellation before the sweep.
	finish, err := b.host.StopForeground(sessionID)
	if err != nil {
		return nil, err
	}
	batch := &stoppedBatch{finish: finish}
	b.lockMutation()
	defer b.unlockMutation()
	if b.coordinator != nil && b.coordinator.sessionID == sessionID {
		b.coordinator.cancel()
	}
	for _, id := range b.order {
		e := b.entries[id]
		if e == nil || e.SessionID != sessionID || !e.Activity().Unsettled() {
			continue
		}
		if protocol.TaskActive(e.Status) {
			batch.stopped++
		}
		batch.owners = append(batch.owners, e.interactionID)
		e.cancelRunningLocked()
		e.SetDelivery("stopped")
		if protocol.TaskQueued(e.Status) {
			if e.claimInterruptionLocked() {
				batch.queued = append(batch.queued, id)
			}
			e.Interrupt("stopped before execution")
			batch.releases.take(e)
		}
	}
	changed := len(batch.owners) != 0
	for _, d := range b.demands {
		if d.SessionID == sessionID && d.Activity().Unsettled() {
			d.Status = "cancelled"
			changed = true
		}
	}
	// A stop is irreversible. Save the live decision once and retain the
	// session for retry on failure, without copying stale worker state back.
	err = b.saveLocked(sessionID)
	if err != nil && changed {
		b.markDirtyLocked(sessionID)
	}
	b.inputs = slices.DeleteFunc(b.inputs, func(in *backgroundInput) bool {
		if in.sessionID != sessionID {
			return false
		}
		// The reserved turn owns its waiter through settlement.
		if b.coordinator != nil && b.coordinator.demand == in {
			in.cancel()
			return false
		}
		in.finish()
		return true
	})
	return batch, err
}
