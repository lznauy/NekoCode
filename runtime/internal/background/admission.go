package background

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	modelbudget "nekocode/agent/budget"
	"nekocode/protocol"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/core"
)

const backgroundQueueLimit = 128

func (b *Service) Submit(ctx context.Context, work protocol.BackgroundWork) (protocol.BackgroundReceipt, error) {
	if err := ctx.Err(); err != nil {
		return protocol.BackgroundReceipt{}, err
	}
	if work.ID == "" || !utf8.ValidString(work.ID) || !utf8.ValidString(work.SessionID) {
		return protocol.BackgroundReceipt{}, fmt.Errorf("invalid background execution identity")
	}
	if !protocol.ValidReviewPolicy(work.ReviewPolicy) {
		return protocol.BackgroundReceipt{}, fmt.Errorf("invalid review_policy")
	}
	if work.Isolation == "worktree" && (!filepath.IsAbs(work.Workspace) || strings.HasSuffix(work.Workspace, "#worktree:"+work.ID)) {
		return protocol.BackgroundReceipt{}, fmt.Errorf("worktree workspace must be an absolute checkout path")
	}
	scope := protocol.TaskRoleFromContext(ctx)
	if !protocol.HasTaskRole(ctx) && b.host.Role != nil {
		scope = b.host.Role()
		ctx = protocol.WithTaskRole(ctx, scope)
	}
	releaseOwner, ownerErr := b.Acquire(work.SessionID)
	if ownerErr != nil {
		return protocol.BackgroundReceipt{}, ownerErr
	}
	defer releaseOwner()
	receipt, err := b.enqueue(ctx, work, scope, b.host.Scheduling())
	if err != nil {
		return protocol.BackgroundReceipt{}, err
	}
	b.publishQueueStep(protocol.StepEvent{
		Action: protocol.StepActionSubAgentStart, SubAgentID: work.ID,
		SubAgentProfile: work.Profile, SubAgentStatus: receipt.Status,
		SubAgentPrompt: protocol.SubagentTextPreview(work.Prompt, 1024),
	}, work.SessionID)
	b.signalScheduler(true)
	return receipt, nil
}

// Keep the ID reserved until the receipt has reached observers. If a
// subscriber stops a queued task synchronously, this publisher also owns
// the interruption event. Never call observers under the task lock.
func (b *Service) publishQueueStep(step protocol.StepEvent, session string) {
	b.host.PublishStep("", step, session)
	b.mu.Lock()
	e := b.entries[step.SubAgentID] // pinned by hasWorkLocked until publication
	if e.Status == "interrupted" && step.Action != protocol.StepActionSubAgentEnd {
		b.mu.Unlock()
		b.host.PublishStep("", queuedInterruption(step.SubAgentID), session)
		b.mu.Lock()
	}
	e.publishingQueue = false
	b.mu.Unlock()
}

// Persist under a single mutation gate. Publish and wake the scheduler only
// after releasing it, including when a callback reads the task immediately.
func (b *Service) enqueue(ctx context.Context, work protocol.BackgroundWork, scope protocol.TaskRoleScope, limit int) (protocol.BackgroundReceipt, error) {
	// Hold the mutation gate across the deletion check, but never invoke
	// the storage callback under the in-memory state lock.
	b.mutationMu.Lock()
	defer b.mutationMu.Unlock()
	if deleted := b.host.Storage.Deleted; deleted != nil && deleted(work.SessionID, work.ID) {
		return protocol.BackgroundReceipt{}, fmt.Errorf("task %q has been deleted", work.ID)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || ctx.Err() != nil {
		return protocol.BackgroundReceipt{}, fmt.Errorf("task service closed or coordinator cancelled")
	}
	budget := modelbudget.FromContext(ctx)
	if budget != nil && budget.Snapshot().WorkRemaining == 0 {
		return protocol.BackgroundReceipt{}, modelbudget.ErrExhausted
	}

	deps, err := b.dependenciesLocked(work, scope)
	if err != nil {
		return protocol.BackgroundReceipt{}, err
	}
	old := b.entries[work.ID]
	if old != nil {
		if err := old.resume(&work, scope, protocol.CoordinationFromContext(ctx)); err != nil {
			return protocol.BackgroundReceipt{}, err
		}
	}
	if err := b.reserveQueueLocked(old != nil, deps); err != nil {
		return protocol.BackgroundReceipt{}, err
	}
	entry := queuedEntry(work, scope, budget, modelbudget.TokenCeiling(ctx), old)
	// Include the current blocker in the initial receipt. Dispatch rechecks
	// capacity under its own gate before it starts any worker.
	entry.QueueReason = b.slots.Reason(entry.Status, limit)
	if err := b.saveTaskLocked(entry, entry.Task); err != nil {
		return protocol.BackgroundReceipt{}, err
	}
	// A resume joins the tail of its workline without moving the original
	// task in history. Executable closures never survive scheduler restart.
	b.lastSubmission++
	entry.queueSequence = b.lastSubmission
	entry.publishingQueue = true
	b.entries[work.ID] = entry
	if old == nil {
		b.order = append(b.order, work.ID)
	}

	return protocol.BackgroundReceipt{ID: entry.ID, GroupID: entry.GroupID, Status: entry.Status}, nil
}

func (b *Service) dependenciesLocked(work protocol.BackgroundWork, scope protocol.TaskRoleScope) (map[string]bool, error) {
	if len(work.After) > protocol.MaxBackgroundInputs {
		return nil, fmt.Errorf("at most %d dependencies", protocol.MaxBackgroundInputs)
	}
	dependencies := map[string]bool{}
	for _, id := range work.After {
		upstream := b.entries[id]
		if id == work.ID || dependencies[id] || upstream == nil || upstream.SessionID != work.SessionID || !scope.Allows(upstream.Owner) {
			return nil, fmt.Errorf("dependency must be a distinct accepted task in this session")
		}
		dependencies[id] = true
	}
	if b.dependedOnLocked(work.ID) {
		return nil, fmt.Errorf("task result is leased by a dependent task")
	}
	return dependencies, nil
}

func (old *backgroundEntry) resume(work *protocol.BackgroundWork, scope protocol.TaskRoleScope, c protocol.Coordination) error {
	if old.SessionID != work.SessionID || !scope.AllowsApprovalUpgrade(old.Owner) {
		return fmt.Errorf("task belongs to another session or role")
	}
	if c.Notification && c.GroupID != old.GroupID {
		return fmt.Errorf("completion notification cannot resume another demand")
	}
	const wait = "Finish independent work and end this turn. Resume this task only after its completion notice. Do not poll, retry or create a replacement."
	// The receipt is visible before the terminal event finishes publishing.
	// Report the same pending notification throughout that interval, even
	// while the publisher still reserves the ID.
	if old.Activity().WaitingForDelivery() {
		return &protocol.PendingDelivery{TaskID: work.ID}
	}
	if old.hasWorkLocked() {
		return fmt.Errorf("task %q is still active (status=%s). %s", work.ID, old.Status, wait)
	}
	work.GroupID = old.GroupID
	if work.ReviewPolicy == "" {
		work.ReviewPolicy = old.ReviewPolicy
	}
	return nil
}

func (b *Service) reserveQueueLocked(resume bool, dependencies map[string]bool) error {
	queued := 0
	for _, e := range b.entries {
		if protocol.TaskQueued(e.Status) {
			queued++
		}
	}
	if queued >= backgroundQueueLimit {
		return fmt.Errorf("background queue is full")
	}
	if resume {
		return nil
	}
	// Retain only consumed terminal history when making space. Unconsumed
	// results and executable jobs cannot be silently dropped.
	for len(b.entries) >= backgroundstate.HistoryLimit {
		var victim *backgroundEntry
		for _, id := range b.order {
			e := b.entries[id]
			if dependencies[id] || e == nil || e.hasWorkLocked() || len(e.PendingUpdates) > 0 {
				continue
			}
			if e.Activity().DeliverySettled() && !b.dependedOnLocked(id) {
				victim = e
				break
			}
		}
		if victim == nil {
			return fmt.Errorf("background history full; consume pending results first")
		}
		if err := b.removeTaskLocked(victim, false); err != nil {
			return err
		}
	}
	return nil
}

func queuedEntry(work protocol.BackgroundWork, scope protocol.TaskRoleScope, budget *modelbudget.Budget, ceiling int64, old *backgroundEntry) *backgroundEntry {
	entry := &backgroundEntry{
		roleScope: scope, callBudget: budget, interactionID: core.TaskScopeID(uuid.NewString()),
		run: work.Run, release: work.Release,
		Task: backgroundstate.Task{TokenCeiling: ceiling, Owner: scope.Role, ResultVersion: 1, Prompt: work.Prompt, UpdateSequence: work.UpdateSequenceFloor, ID: work.ID, SessionID: work.SessionID, GroupID: work.GroupID, Title: work.Title, Profile: work.Profile, Status: "queued"},
	}
	if old != nil {
		entry.PendingUpdates = slices.Clone(old.PendingUpdates)
		// Retained sidecar history may lag behind the child's committed receipt.
		// Never let it lower the floor used to assign newly appended updates.
		entry.UpdateSequence = max(entry.UpdateSequence, old.UpdateSequence)
		entry.Usage, entry.AttemptSeq = old.Usage, old.AttemptSeq
		if old.Owner == entry.Owner && old.Review != nil && (old.Status == "completed" || old.Status == "partial") {
			entry.Issues = old.Issues
		}
	}
	entry.After = slices.Clone(work.After)
	if budget != nil {
		entry.BudgetBinding = uuid.NewString()
	}
	entry.ReviewPolicy = work.ReviewPolicy
	entry.Isolation, entry.SchedulingNote = work.Isolation, work.SchedulingNote
	if len(entry.After) > 0 {
		entry.Status = "waiting_dependencies"
	}
	return entry
}
