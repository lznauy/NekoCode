package background

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/internal/filelock"
	"nekocode/protocol"
	backgroundresult "nekocode/runtime/internal/background/result"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/scheduler"
)

// Durable receipts are published by rename. Once a role has inspected an
// idle revision, subsequent idle polls need only stat the sidecar.
type idleBackgroundRevision struct {
	session string
	scope   protocol.TaskRoleScope
	file    os.FileInfo
	anyRole bool // this revision has no pending work or deliverable receipt for any role
}

func (rev idleBackgroundRevision) matches(session string, file os.FileInfo) bool {
	if rev.session != session {
		return false
	}
	if rev.file == nil || file == nil {
		return false
	}
	return os.SameFile(rev.file, file) && rev.file.Size() == file.Size() && rev.file.ModTime().Equal(file.ModTime())
}

// The reservation and its exact inputs live until the foreground outcome is
// recorded. A turn owns either one queued demand or a batch of reviews.
type coordinatorTurn struct {
	retry     *scheduler.Backoff
	sessionID string
	ctx       context.Context
	cancel    context.CancelFunc
	input     core.Input
	demand    *backgroundInput
	reviews   map[string]*backgroundEntry
}

// coordinate starts at most one serialized foreground turn. The service loop
// never waits for that model call, so workers keep admitting and finishing jobs.
func (b *Service) coordinate() (scheduler.Wake, error) {
	b.host.Gate.Lock()
	defer b.host.Gate.Unlock()
	waiting, err := b.RefreshTransferred("")
	next := scheduler.Wake{Poll: waiting}
	sessionID := b.host.Session()
	super := b.host.SuperAgent()
	role := sync.OnceValue(b.host.Role)
	var release func()
	if err == nil && super && b.host.Idle() {
		var poll bool
		release, poll, err = b.coordinatorLease(sessionID, role)
		next.Poll = next.Poll || poll
		if release != nil {
			defer release()
		}
	}

	// Selection and lease release use one view of the foreground. Only a
	// queued input or a deliverable review needs a role, even in super mode.
	b.lockMutation()
	var scope *protocol.TaskRoleScope
	if super && b.needsRoleLocked(sessionID) {
		b.unlockMutation()
		current := role()
		scope = &current
		b.lockMutation()
	}
	defer b.unlockMutation()
	if release != nil && scope != nil && !b.closed && b.coordinator == nil {
		turn, retryAt := b.nextTurnLocked(sessionID, *scope)
		next.RetryAt = retryAt
		if turn != nil {
			b.coordinator = turn
			b.wg.Add(1)
			go b.runCoordinator(turn)
		}
	}
	return next, errors.Join(err, b.releaseIdleOwnersLocked(sessionID, scope))
}

func (b *Service) needsRoleLocked(sessionID string) bool {
	if b.coordinator != nil && b.coordinator.sessionID == sessionID {
		return false
	}
	for _, in := range b.inputs {
		if in.sessionID == sessionID && b.demands[in.id] != nil {
			return true
		}
	}
	for _, e := range b.entries {
		if e.review().Ready(sessionID) {
			return true
		}
	}
	return false
}

// Keep user input ahead of automatic reviews. Only the request at the head
// of the eligible queue can delay its own admission.
func (b *Service) nextTurnLocked(sessionID string, scope protocol.TaskRoleScope) (*coordinatorTurn, time.Time) {
	in := b.nextDemandLocked(sessionID, scope)
	var ids []string
	var group string
	var retry *scheduler.Backoff
	if in != nil {
		retry = &in.retry
	} else {
		ids, group = b.reviewIDsLocked(sessionID, scope)
		if len(ids) == 0 {
			return nil, time.Time{}
		}
		retry = &b.entries[ids[0]].reviewRetry
	}
	if retry.Until.After(time.Now()) {
		return nil, retry.Until
	}
	turn := &coordinatorTurn{sessionID: sessionID, demand: in, retry: retry}
	var parent context.Context
	if in != nil {
		in.handedOff = false
		d := b.demands[in.id]
		turn.input = d.Input
		parent = modelbudget.WithTokenCeiling(in.ctx, d.TokenCeiling)
	} else {
		parent, turn.input, turn.reviews = b.reviewTurnLocked(sessionID, scope, ids, group)
	}
	parent = protocol.WithTaskRole(parent, scope)
	turn.ctx, turn.cancel = context.WithCancel(parent)
	return turn, time.Time{}
}

func (b *Service) runCoordinator(turn *coordinatorTurn) {
	defer b.wg.Done()
	defer turn.cancel()
	request := coordination.Admission{SessionID: turn.sessionID, Claim: func() error { return b.claimCoordinator(turn) }}
	if turn.demand != nil {
		request.QueuedID = turn.demand.id
	}
	outcome, runErr := b.host.RunCoordinator(turn.ctx, b.ctx, turn.input, request)
	reason := hostDiagnostic(runErr)
	b.lockMutation()
	var saveErr error
	if turn.demand != nil {
		saveErr = b.settleDemandLocked(turn.demand, outcome, reason)
	} else {
		saveErr = b.settleReviewsLocked(turn.sessionID, turn.reviews, outcome, reason)
	}
	if outcome == coordination.Retry {
		turn.retry.Advance(time.Now())
	} else {
		*turn.retry = scheduler.Backoff{}
	}
	b.coordinator = nil
	b.unlockMutation()
	// Foreground completion may have consumed its wake while we reserved the turn.
	b.Signal()

	// A busy foreground is transient. Receipt write failures must still be visible.
	var notification error
	if runErr != nil && outcome != coordination.Retry {
		notification = errors.New(reason)
	}
	if err := errors.Join(notification, saveErr); err != nil && b.ctx.Err() == nil {
		b.host.Notify("Task result review interrupted; inspect task history before explicitly continuing: " + err.Error())
	}
}

// coordinatorLease checks remote work before acquiring a writer. A nil
// release means nothing can run now. Poll only when another window can
// change this decision without waking our scheduler. The host gate is held.
func (b *Service) coordinatorLease(sessionID string, role func() protocol.TaskRoleScope) (release func(), poll bool, err error) {
	b.mu.Lock()
	if b.hasLocalSessionLocked(sessionID) {
		b.mu.Unlock()
		return func() {}, false, nil
	}
	var transfers []*backgroundInput
	for _, in := range b.inputs {
		if in.handedOff && in.sessionID == sessionID {
			transfers = append(transfers, in)
		}
	}
	b.mu.Unlock()
	state := b.path(sessionID)
	var revision os.FileInfo
	if state == "" || sessionID == "" {
		return nil, false, nil
	}
	if len(transfers) == 0 {
		info, err := os.Stat(state)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, false, err
		}
		if info == nil {
			return nil, true, nil
		}
		revision = info
		if b.idleRevision.matches(sessionID, revision) && (b.idleRevision.anyRole || b.idleRevision.scope == role()) {
			return nil, true, nil
		}
	}
	view, done, err := b.observation(sessionID)
	if err != nil {
		return nil, false, err
	}
	// Never resolve the role under the service lock, or for a settled revision.
	idle := idleBackgroundRevision{session: sessionID, file: revision}
	ready, waiting := false, false
	if len(transfers) == 0 && view.settledForAllRoles(sessionID) {
		idle.anyRole = true
	} else {
		idle.scope = role()
		ready, waiting = view.coordinatorWork(sessionID, idle.scope, transfers)
	}
	done()
	if !ready {
		if !waiting && revision != nil {
			b.idleRevision = idle
		}
		return nil, true, nil
	}
	release, err = b.Acquire(sessionID)
	if errors.Is(err, filelock.ErrSessionActive) {
		return nil, true, nil
	}
	return release, false, err
}

func (b *Service) settledForAllRoles(sessionID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.entries {
		if e.SessionID == sessionID && (e.inFlightLocked() || e.review().Ready(sessionID)) {
			return false
		}
	}
	return true
}

func (b *Service) coordinatorWork(sessionID string, scope protocol.TaskRoleScope, transfers []*backgroundInput) (ready, waiting bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, in := range transfers {
		if d := b.demands[in.id]; in.ready(d, sessionID, scope) {
			return true, false
		}
	}
	if len(b.eligibleReviewsLocked(sessionID, scope)) != 0 {
		return true, false
	}
	for _, e := range b.entries {
		if e.SessionID == sessionID && scope.AllowsReport(e.Owner) && e.inFlightLocked() {
			return false, true
		}
	}
	return false, false
}

// Build the notice only after the selected batch is eligible to run.
func (b *Service) reviewTurnLocked(sessionID string, scope protocol.TaskRoleScope, ids []string, group string) (context.Context, core.Input, map[string]*backgroundEntry) {
	budget := b.entries[ids[0]].callBudget
	claimed := make(map[string]*backgroundEntry, len(ids))
	parent := b.ctx
	for _, id := range ids {
		entry := b.entries[id]
		claimed[id] = entry
		parent = modelbudget.WithTokenCeiling(parent, entry.TokenCeiling)
	}
	review := b.reviewLocked(sessionID, group, ids, scope)
	input := core.Input{Text: review.Prompt(), Source: core.SourceRef{Kind: "task_completion", ID: group}}
	b.releaseIdleHandoffsLocked(budget)
	parent = modelbudget.WithRole(modelbudget.WithBudget(parent, budget), modelbudget.Coordinator, "")
	parent = protocol.WithCoordination(parent, review.Coordination())
	return parent, input, claimed
}

// Write the claim only after foreground admission. A crash while another
// window owns the writer leaves queued input and undelivered reviews retryable.
func (b *Service) claimCoordinator(turn *coordinatorTurn) error {
	b.lockMutation()
	defer b.unlockMutation()
	if turn.demand != nil {
		return b.claimDemandLocked(turn.demand)
	}
	sessionID, claimed := turn.sessionID, turn.reviews
	state := b.snapshotLocked(sessionID)
	var changed []*backgroundstate.Task
	for i := range state.Tasks {
		task := &state.Tasks[i]
		if entry := claimed[task.ID]; entry != nil && entry == b.entries[task.ID] && entry.review().Ready(sessionID) {
			task.ClaimDelivery()
			changed = append(changed, task)
		}
	}
	if len(changed) != len(claimed) {
		return fmt.Errorf("background review changed before admission")
	}
	if err := b.saveReviewsLocked(sessionID, state, changed); err != nil {
		return fmt.Errorf("persist task notification: %w", err)
	}
	return nil
}

func (b *Service) settleReviewsLocked(sessionID string, claimed map[string]*backgroundEntry, outcome coordination.Outcome, reason string) error {
	state := b.snapshotLocked(sessionID)
	var changed []*backgroundstate.Task
	for i := range state.Tasks {
		next := &state.Tasks[i]
		entry := b.entries[next.ID]
		if entry == nil || entry != claimed[next.ID] || entry.Activity().DeliverySettled() {
			continue
		}
		if outcome == coordination.Retry && next.Delivery == "" {
			continue
		}
		changed = append(changed, next)
		switch outcome {
		case coordination.Retry:
			next.SetDelivery("")
		case coordination.Rejected:
			next.FailDelivery("coordinator admission failed")
		case coordination.Completed:
			next.SetDelivery("delivered")
		case coordination.Interrupted:
			next.FailDelivery(reason)
		}
	}
	if err := b.saveReviewsLocked(sessionID, state, changed); err != nil {
		err = fmt.Errorf("save task notification: %w", err)
		message := backgroundresult.BoundedText(err.Error())
		for _, task := range changed {
			claimed[task.ID].FailDelivery(message)
		}
		b.markDirtyLocked(sessionID)
		return err
	}
	return nil
}

// Publish the exact delivery fields committed to disk. Worker progress and
// cancellation may change independently while the state lock is released.
func (b *Service) saveReviewsLocked(sessionID string, state backgroundstate.Snapshot, changed []*backgroundstate.Task) error {
	if len(changed) == 0 {
		return nil
	}
	if err := b.saveStateLocked(sessionID, state); err != nil {
		return err
	}
	for _, task := range changed {
		b.entries[task.ID].ApplyDelivery(task)
	}
	return nil
}

func (b *Service) ReleaseIdleHandoffs(budget *modelbudget.Budget) {
	b.lockMutation()
	defer b.unlockMutation()
	b.releaseIdleHandoffsLocked(budget)
}

func (b *Service) releaseIdleHandoffsLocked(budget *modelbudget.Budget) {
	if budget != nil && b.budgetPeersLocked(budget, nil) == 0 {
		budget.ReleaseHandoffs()
	}
}

// A budget follows its connection across plans. A terminal worker may still
// be publishing events, but it cannot spend any more model calls.
func (b *Service) budgetPeersLocked(budget *modelbudget.Budget, except *backgroundEntry) int {
	count := 0
	for _, e := range b.entries {
		if e != except && e.callBudget == budget && protocol.TaskActive(e.Status) {
			count++
		}
	}
	return count
}
