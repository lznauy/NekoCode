package background

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/backgroundresult"
	"nekocode/runtime/internal/backgroundstate"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/scheduler"
	"nekocode/util/filelock"
	"nekocode/util/modelbudget"
)

// A remote scheduler cannot wake this process. Re-observe while an eligible
// worker or a transferred request can still change the next admission.
var errObserveBackground = errors.New("waiting for background state in another window")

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
	return os.SameFile(rev.file, file) && rev.file.Size() == file.Size() && rev.file.ModTime() == file.ModTime()
}

// coordinate starts at most one serialized foreground turn. The service loop
// never waits for that model call, so workers keep admitting and finishing jobs.
func (b *Service) coordinate() (err error) {
	b.host.Gate.Lock()
	defer b.host.Gate.Unlock()
	observing, err := b.RefreshTransferred("")
	if err != nil {
		return err
	}
	defer func() {
		if err == nil && observing {
			err = errObserveBackground
		}
	}()
	idle := b.host.Idle()
	if !idle || !b.host.SuperAgent() {
		return nil
	}
	sessionID := b.host.Session()
	role := sync.OnceValue(b.host.Role)
	b.mu.Lock()
	inspectDisk := !b.hasLocalSessionLocked(sessionID)
	var transfers []*backgroundInput
	if inspectDisk {
		for _, in := range b.inputs {
			if in.handedOff && in.sessionID == sessionID {
				transfers = append(transfers, in)
			}
		}
	}
	b.mu.Unlock()
	if inspectDisk {
		state := b.path(sessionID)
		var revision os.FileInfo
		if state != "" && sessionID != "" && len(transfers) == 0 {
			info, err := os.Stat(state)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if info == nil {
				return errObserveBackground
			}
			revision = info
			if b.idleRevision.matches(sessionID, revision) && (b.idleRevision.anyRole || b.idleRevision.scope == role()) {
				return errObserveBackground
			}
		}
		view, done, err := b.observation(sessionID)
		if err != nil {
			return err
		}
		view.mu.Lock()
		// A settled snapshot stays idle across role changes. Only a receipt
		// whose eligibility depends on its owner needs the current role.
		anyWork := len(transfers) > 0
		for _, e := range view.entries {
			if e.SessionID == sessionID && (backgroundstate.Pending(e.Status) || e.Delivery == "claimed" || e.review().Ready(sessionID)) {
				anyWork = true
				break
			}
		}
		if !anyWork {
			view.mu.Unlock()
			done()
			if state == "" || sessionID == "" {
				return nil
			}
			b.idleRevision = idleBackgroundRevision{session: sessionID, file: revision, anyRole: true}
			return errObserveBackground
		}
		view.mu.Unlock()
		scope := role()
		view.mu.Lock()
		ids, _ := view.reviewIDsLocked(sessionID, scope)
		waiting := false
		for _, e := range view.entries {
			if scope.AllowsReport(e.Owner) && (backgroundstate.Pending(e.Status) || e.Delivery == "claimed") {
				waiting = true
				break
			}
		}
		ready := false
		for _, in := range transfers {
			if d := view.demands[in.id]; d != nil && d.Status == "pending" && d.Owner == scope.Role && in.acceptsDemand(d) {
				ready = true
				break
			}
		}
		view.mu.Unlock()
		done()
		if len(ids) == 0 && !ready {
			if !waiting && len(transfers) == 0 && state != "" && sessionID != "" {
				b.idleRevision = idleBackgroundRevision{session: sessionID, scope: scope, file: revision}
				return errObserveBackground
			}
			if waiting {
				return errObserveBackground
			}
			return nil
		}
		release, err := b.Acquire(sessionID)
		if errors.Is(err, filelock.ErrSessionActive) {
			return errObserveBackground
		}
		if err != nil {
			return err
		}
		defer release()
	}
	scope := role()
	b.lockMutation()
	if b.closed || b.coordinating || time.Now().Before(b.retryAfter) {
		b.unlockMutation()
		return nil
	}
	var in *backgroundInput
	inputIndex := -1
	for i, candidate := range b.inputs {
		receipt := b.demands[candidate.id]
		if candidate.sessionID == sessionID && receipt != nil && receipt.Owner == scope.Role && candidate.acceptsDemand(receipt) && (!candidate.handedOff || receipt.Status == "pending") {
			candidate.handedOff = false
			inputIndex = i
			break
		}
	}
	if inputIndex >= 0 {
		in = b.inputs[inputIndex]
		b.inputs = append(b.inputs[:inputIndex], b.inputs[inputIndex+1:]...)
	}
	ids := []string{}
	claimed := map[string]*backgroundEntry{}
	group := ""
	if in == nil {
		ids, group = b.reviewIDsLocked(sessionID, scope)
		if len(ids) == 0 {
			b.unlockMutation()
			return nil
		}
		// A persisted plan can span distinct host-owned execution budgets. Do
		// not charge a delivery to an arbitrary historical task or merge trees.
		selectedBudget := b.entries[ids[0]].callBudget
		selected := make([]string, 0, len(ids))
		for _, id := range ids {
			if b.entries[id].callBudget == selectedBudget {
				selected = append(selected, id)
			}
		}
		ids = selected
		for _, id := range ids {
			claimed[id] = b.entries[id]
		}

	}
	b.coordinating = true
	b.wg.Add(1)
	var input core.Input
	pendingTasks := 0
	pendingReviews := 0
	if in != nil {
		input = in.input
	} else {
		review := b.reviewLocked(sessionID, group, ids, scope)
		pendingTasks = review.PendingTasks
		pendingReviews = review.PendingReviews
		input = core.Input{Text: review.Prompt(), Source: core.SourceRef{Kind: "task_completion", ID: group}}
	}
	parent := b.ctx
	if in != nil {
		parent = context.WithValue(in.ctx, coordination.QueuedRunKey{}, in.id)
	} else {
		budget := claimed[ids[0]].callBudget
		b.releaseIdleHandoffsLocked(budget)
		parent = modelbudget.WithRole(modelbudget.WithBudget(parent, budget), modelbudget.Coordinator, "")
		parent = protocol.WithCoordination(parent, protocol.Coordination{GroupID: group, Notification: true, PendingTasks: pendingTasks, PendingReviews: pendingReviews})
	}
	parent = protocol.WithTaskRole(parent, scope)
	parent = context.WithValue(parent, coordination.DemandSessionKey{}, sessionID)
	ctx, cancel := context.WithCancel(parent)
	b.coordinatorCancel, b.coordinatorSession = cancel, sessionID
	b.unlockMutation()
	go func() {
		defer b.wg.Done()
		defer cancel()
		outcome, runErr := b.host.RunCoordinator(ctx, b.ctx, input, func() error { return b.claimCoordinator(sessionID, in, claimed) })
		b.lockMutation()
		var saveErr error
		if in != nil {
			saveErr = b.settleDemandLocked(in, outcome, runErr)
		} else {
			saveErr = b.settleReviewsLocked(sessionID, claimed, outcome, runErr)
		}
		if outcome == coordination.Retry {
			if b.retryDelay == 0 {
				b.retryDelay = scheduler.RetryMin
			} else {
				b.retryDelay = min(2*b.retryDelay, scheduler.RetryMax)
			}
			b.retryAfter = time.Now().Add(b.retryDelay)
			if b.retryTimer == nil {
				b.retryTimer = time.AfterFunc(b.retryDelay, b.Signal)
			} else {
				b.retryTimer.Reset(b.retryDelay)
			}
		} else {
			b.retryDelay = 0
			b.retryAfter = time.Time{}
		}
		b.unlockMutation()
		b.releaseCoordinator()
		// Busy/conflict is a normal retry; a failed receipt write still
		// needs to be visible even if admission itself can be retried.
		if outcome == coordination.Retry {
			runErr = nil
		}
		if err := errors.Join(runErr, saveErr); err != nil && b.ctx.Err() == nil {
			b.host.Notify("Task result review interrupted; inspect task history before explicitly continuing: " + err.Error())
		}
	}()
	return nil
}

// Write the claim only after foreground admission. A crash while another
// window owns the writer leaves queued input and undelivered reviews retryable.
func (b *Service) claimCoordinator(sessionID string, in *backgroundInput, claimed map[string]*backgroundEntry) error {
	b.lockMutation()
	defer b.unlockMutation()
	if in != nil {
		d := b.demands[in.id]
		if b.pending[in.id] != in || d == nil || (d.Status != "queued" && d.Status != "pending") {
			return fmt.Errorf("background demand changed before admission")
		}
		next := *d
		next.Status = "claimed"
		if err := b.saveDemandLocked(d, next); err != nil {
			return fmt.Errorf("persist demand admission: %w", err)
		}
		return nil
	}
	for id, entry := range claimed {
		if b.entries[id] != entry || !entry.review().Ready(sessionID) {
			return fmt.Errorf("background review changed before admission")
		}
	}
	state := b.snapshotLocked(sessionID)
	for i := range state.Tasks {
		if claimed[state.Tasks[i].ID] != nil {
			state.Tasks[i].Delivery = "claimed"
			state.Tasks[i].DeliveryAttempts++
			state.Tasks[i].DeliveryError = ""
		}
	}
	if err := b.saveStateLocked(sessionID, state); err != nil {
		return fmt.Errorf("persist task notification: %w", err)
	}
	for _, entry := range claimed {
		entry.Delivery = "claimed"
		entry.DeliveryAttempts++
		entry.DeliveryError = ""
	}
	return nil
}

func (b *Service) settleDemandLocked(in *backgroundInput, outcome coordination.Outcome, runErr error) error {
	retry := outcome == coordination.Retry && !b.closed && in.ctx.Err() == nil
	var saveErr error
	if d := b.demands[in.id]; d != nil && d.Status != "cancelled" && !(retry && d.Status == "queued") {
		next := *d
		switch {
		case retry:
			next.Status = "queued"
		case outcome == coordination.Completed:
			next.Status = "done"
		default:
			next.Status = "interrupted"
			if runErr != nil {
				next.Error = backgroundresult.BoundedText(runErr.Error())
			}
		}
		if err := b.saveDemandLocked(d, next); err != nil {
			saveErr = fmt.Errorf("save demand receipt: %w", err)
			if retry {
				// Admission was rejected. Keep the request eligible for a
				// handoff once the scheduler can save the rollback of its claim.
				*d = next
			} else {
				// The run is over. Keep the unconfirmed receipt inspectable
				// and discardable, as it would be after recovering a claim.
				d.Status, d.Error = "interrupted", backgroundresult.BoundedText(saveErr.Error())
			}
			b.markDirtyLocked(d.SessionID)
		}
	}
	if retry {
		b.inputs = append([]*backgroundInput{in}, b.inputs...)
	} else {
		delete(b.pending, in.id)
		in.cancel()
		in.finish()
	}
	return saveErr
}

func (b *Service) settleReviewsLocked(sessionID string, claimed map[string]*backgroundEntry, outcome coordination.Outcome, runErr error) error {
	state := b.snapshotLocked(sessionID)
	var changed []*backgroundstate.Task
	for i := range state.Tasks {
		next := &state.Tasks[i]
		entry := b.entries[next.ID]
		if entry == nil || entry != claimed[next.ID] || entry.Delivery == "stopped" {
			continue
		}
		if outcome == coordination.Retry && next.Delivery == "" {
			continue
		}
		changed = append(changed, next)
		switch outcome {
		case coordination.Retry:
			next.Delivery = ""
		case coordination.Rejected:
			next.Delivery = "failed"
			next.DeliveryError = "coordinator admission failed"
		case coordination.Completed:
			next.Delivery = "delivered"
			next.Notified = true
		case coordination.Interrupted:
			next.Delivery = "failed"
			next.DeliveryError = "coordinator did not complete; inspect conversation before retry"
			if runErr != nil {
				next.DeliveryError = backgroundresult.BoundedText(runErr.Error())
			}
		}
	}
	if len(changed) == 0 {
		return nil
	}
	if err := b.saveStateLocked(sessionID, state); err != nil {
		err = fmt.Errorf("save task notification: %w", err)
		for _, task := range changed {
			entry := claimed[task.ID]
			entry.Delivery, entry.DeliveryError = "failed", backgroundresult.BoundedText(err.Error())
		}
		b.markDirtyLocked(sessionID)
		return err
	}
	for _, task := range changed {
		entry := claimed[task.ID]
		entry.Delivery, entry.DeliveryError, entry.Notified = task.Delivery, task.DeliveryError, task.Notified
	}
	return nil
}

// A foreground completion can consume its wake while this reservation is held.
// Always wake again after releasing it, including a Busy admission retry. A
// permanent admission failure is marked failed above, so it cannot spin here.
func (b *Service) releaseCoordinator() {
	b.mu.Lock()
	b.coordinating = false
	b.coordinatorCancel = nil
	b.coordinatorSession = ""
	b.mu.Unlock()
	b.Signal()
}

// queueInput accepts a new demand while a coordinator turn is active. Images
// remain a retryable draft until the normal attachment adoption path is used.
func (b *Service) QueueInput(ctx context.Context, input core.Input) (core.RunID, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(input.Images) > 0 {
		return "", api.NewError(api.ErrorBusy, "queue_input", "wait for the short coordinator turn before sending images; the image draft must be retained")
	}
	if b.host.IsSlashCommand(input.Text) {
		return "", api.NewError(api.ErrorBusy, "queue_input", "control commands must wait for the coordinator turn")
	}
	sessionID := b.host.Session()
	if sessionID == "" {
		return "", api.NewError(api.ErrorBusy, "queue_input", "wait for session initialization before queuing demands")
	}
	if len(input.ModelPromptSuffix) > backgroundstate.DemandTextLimit-len(input.Text) {
		return "", api.NewError(api.ErrorInvalidInput, "queue_input", "demand exceeds 64 KiB")
	}
	owner := b.host.Role().Role
	releaseOwner, ownerErr := b.Acquire(sessionID)
	if ownerErr != nil {
		return "", ownerErr
	}
	defer releaseOwner()
	b.lockMutation()
	if err := ctx.Err(); err != nil {
		b.unlockMutation()
		return "", err
	}
	if b.closed {
		b.unlockMutation()
		return "", api.NewError(api.ErrorClosed, "queue_input", "closed")
	}
	if b.queuedInputCountLocked() >= backgroundQueueLimit {
		b.unlockMutation()
		return "", api.NewError(api.ErrorBusy, "queue_input", "coordinator input queue is full")
	}
	id := core.RunID("queued_" + uuid.NewString())
	inputCtx, cancel := context.WithCancel(modelbudget.WithRole(modelbudget.WithBudget(b.ctx, modelbudget.FromContext(ctx)), modelbudget.Coordinator, ""))
	in := &backgroundInput{input: input, sessionID: sessionID, done: make(chan struct{}), id: id, ctx: inputCtx, cancel: cancel}
	if err := b.addDemandLocked(backgroundstate.Demand{ID: id, SessionID: sessionID, Owner: owner, Budgeted: modelbudget.FromContext(ctx) != nil, Input: input, Status: "queued"}); err != nil {
		b.unlockMutation()
		cancel()
		return "", err
	}

	b.inputs = append(b.inputs, in)
	b.pending[id] = in
	b.unlockMutation()
	b.signalScheduler(true)
	return id, nil
}

// Caller holds mutationMu, shared with StartRun admission.
func (b *Service) CancelQueued(id core.RunID) (bool, error) {
	b.mu.Lock()
	candidate := b.pending[id]
	handedOff := candidate != nil && candidate.handedOff
	b.mu.Unlock()
	if handedOff {
		release, err := b.Acquire(candidate.sessionID)
		if err != nil {
			return true, err
		}
		defer release()
	}
	b.lockMutation()
	defer b.unlockMutation()
	in := b.pending[id]
	if in == nil {
		return false, nil
	}
	if in.handedOff {
		d := b.demands[id]
		if d == nil || d.Status != "pending" {
			return true, fmt.Errorf("transferred demand is no longer pending")
		}
	}
	in.cancel()
	var saveErr error
	if d := b.demands[id]; d != nil {
		next := *d
		next.Status = "cancelled"
		if err := b.saveDemandLocked(d, next); err != nil {
			saveErr = err
			d.Status, d.Error = "cancelled", err.Error()
			b.markDirtyLocked(d.SessionID)
		}
	}
	b.removePendingInputLocked(in)
	return true, saveErr
}

func (b *Service) removePendingInputLocked(in *backgroundInput) {
	for i, candidate := range b.inputs {
		if candidate == in {
			b.inputs = append(b.inputs[:i], b.inputs[i+1:]...)
			break
		}
	}
	delete(b.pending, in.id)
	in.finish()
}

func (b *Service) ReleaseIdleHandoffs(budget *modelbudget.Budget) {
	b.lockMutation()
	defer b.unlockMutation()
	b.releaseIdleHandoffsLocked(budget)
}

func (b *Service) releaseIdleHandoffsLocked(budget *modelbudget.Budget) {
	if budget == nil {
		return
	}
	for _, e := range b.entries {
		if e.callBudget == budget && backgroundstate.Pending(e.Status) {
			return
		}
	}
	budget.ReleaseHandoffs()
}
