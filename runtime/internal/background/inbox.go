package background

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/google/uuid"

	modelbudget "nekocode/agent/budget"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundresult "nekocode/runtime/internal/background/result"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/scheduler"
)

type backgroundInput struct {
	retry     scheduler.Backoff
	activity  *os.File // shared deletion guard retained until a transferred receipt settles
	handedOff bool     // persisted and available for another scheduler to resume
	sessionID string
	done      chan struct{}
	id        core.RunID
	ctx       context.Context
	cancel    context.CancelFunc
}

// A live input keeps its FIFO position through admission and a transient retry.
// Its content and token ceiling come from the durable demand receipt.
type inputQueue []*backgroundInput

func (q inputQueue) find(id core.RunID) *backgroundInput {
	for _, in := range q {
		if in.id == id {
			return in
		}
	}
	return nil
}

func (in *backgroundInput) finish() {
	in.cancel()
	if in.activity != nil {
		_ = in.activity.Close()
	}
	close(in.done)
}

func (q *inputQueue) remove(in *backgroundInput) {
	if i := slices.Index(*q, in); i >= 0 {
		*q = slices.Delete(*q, i, i+1)
		in.finish()
	}
}

func (b *Service) queuedInputCountLocked() int {
	n := 0
	for _, in := range b.inputs {
		if !in.handedOff && (b.coordinator == nil || b.coordinator.demand != in) {
			n++
		}
	}
	return n
}

// The durable receipt carries the token ceiling. The live call budget
// belongs to the submitting connection and cannot be restored from disk.
func (b *Service) enqueueLocked(ctx context.Context, d *backgroundstate.Demand) {
	parent := modelbudget.WithBudget(b.ctx, modelbudget.FromContext(ctx))
	ctx, cancel := context.WithCancel(modelbudget.WithRole(parent, modelbudget.Coordinator, ""))
	b.inputs = append(b.inputs, &backgroundInput{
		id: d.ID, sessionID: d.SessionID, done: make(chan struct{}), ctx: ctx, cancel: cancel,
	})
}

func (b *Service) DemandDone(id core.RunID) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if input := b.inputs.find(id); input != nil {
		return input.done
	}
	return nil
}

func (in *backgroundInput) acceptsDemand(d *backgroundstate.Demand) bool {
	return !d.Budgeted || in != nil && modelbudget.FromContext(in.ctx) != nil
}

func (in *backgroundInput) ready(d *backgroundstate.Demand, sessionID string, scope protocol.TaskRoleScope) bool {
	return in.sessionID == sessionID && d != nil && d.SessionID == sessionID && d.Owner == scope.Role &&
		d.Activity().Unstarted() && (!in.handedOff || d.Status == "pending") && in.acceptsDemand(d)
}

func (b *Service) nextDemandLocked(sessionID string, scope protocol.TaskRoleScope) *backgroundInput {
	for _, in := range b.inputs {
		if in.ready(b.demands[in.id], sessionID, scope) {
			return in
		}
	}
	return nil
}

// QueueInput accepts a new demand while a coordinator turn is active. Images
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
	done, err := b.beginSessionMutation(ctx, sessionID)
	if err != nil {
		return "", err
	}
	defer done()
	if b.closed {
		return "", api.NewError(api.ErrorClosed, "queue_input", "closed")
	}
	if b.queuedInputCountLocked() >= backgroundQueueLimit {
		return "", api.NewError(api.ErrorBusy, "queue_input", "coordinator input queue is full")
	}
	id := core.RunID("queued_" + uuid.NewString())
	d := backgroundstate.Demand{
		ID: id, SessionID: sessionID, Owner: owner, Status: "queued", Input: input,
		TokenCeiling: modelbudget.TokenCeiling(ctx), Budgeted: modelbudget.FromContext(ctx) != nil,
	}
	if err := b.addDemandLocked(d); err != nil {
		return "", err
	}
	b.enqueueLocked(ctx, &d)
	b.signalScheduler(true)
	return id, nil
}

func (b *Service) addDemandLocked(d backgroundstate.Demand) error {
	state := b.snapshotLocked(d.SessionID)
	evicted := core.RunID("")
	if len(state.Demands) >= backgroundstate.HistoryLimit {
		for i, old := range state.Demands {
			if old.Status == "done" || old.Status == "cancelled" {
				evicted = old.ID
				state.Demands = slices.Delete(state.Demands, i, i+1)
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
		b.demandOrder = slices.DeleteFunc(b.demandOrder, func(id core.RunID) bool { return id == evicted })
	}
	b.demands[d.ID] = &d
	b.demandOrder = append(b.demandOrder, d.ID)
	return nil
}

func (b *Service) BackgroundDemands(sessionID string) ([]core.BackgroundDemand, error) {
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
	out := []core.BackgroundDemand{}
	for _, id := range view.demandOrder {
		if item := view.demands[id]; item.SessionID == sessionID {
			out = append(out, item.View())
		}
	}
	return out, nil
}

// ResumeDemand requeues an unstarted receipt for the role selected at admission.
func (b *Service) ResumeDemand(ctx context.Context, sessionID string, id core.RunID, scope protocol.TaskRoleScope) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done, err := b.beginSessionMutation(ctx, sessionID)
	if err != nil {
		return err
	}
	defer done()
	d := b.demands[id]
	if b.closed || d == nil || d.SessionID != sessionID || d.Status != "pending" {
		return fmt.Errorf("only unstarted recovered demands may be resumed")
	}
	if d.Owner != scope.Role {
		return protocol.ErrTaskRoleChanged
	}
	original := b.inputs.find(id)
	if original != nil && !original.handedOff {
		return fmt.Errorf("demand is already resuming")
	}
	if !original.acceptsDemand(d) {
		return fmt.Errorf("this demand requires its original connection's model call budget; submit a new demand to use this connection")
	}
	if b.queuedInputCountLocked() >= backgroundQueueLimit {
		return fmt.Errorf("coordinator input queue is full")
	}
	next := *d
	next.Status = "queued"
	next.TokenCeiling = modelbudget.TighterTokenCeiling(modelbudget.TokenCeiling(ctx), d.TokenCeiling)
	next.Budgeted = d.Budgeted || modelbudget.FromContext(ctx) != nil
	if err := b.saveDemandLocked(d, next); err != nil {
		return err
	}
	if original != nil {
		// Keep the original budget and completion channel for local waiters.
		if modelbudget.FromContext(original.ctx) == nil {
			original.ctx = modelbudget.WithBudget(original.ctx, modelbudget.FromContext(ctx))
		}
		original.handedOff = false
	} else {
		b.enqueueLocked(ctx, d)
	}
	b.signalScheduler(true)
	return nil
}

// CancelQueued runs under the foreground admission gate.
func (b *Service) CancelQueued(id core.RunID) (bool, error) {
	b.mu.Lock()
	candidate := b.inputs.find(id)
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
	in := b.inputs.find(id)
	if in == nil || in != candidate {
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
		next.Status, next.Error = "cancelled", ""
		if err := b.saveDemandLocked(d, next); err != nil {
			saveErr = err
			d.Status, d.Error = "cancelled", backgroundresult.BoundedText(err.Error())
			b.markDirtyLocked(d.SessionID)
		}
	}
	b.inputs.remove(in)
	// The cancelled head may have been the only reason for a delayed wake.
	b.Signal()
	return true, saveErr
}

func (b *Service) DiscardBackgroundDemand(ctx context.Context, sessionID string, id core.RunID) error {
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
	if in := b.inputs.find(id); in != nil {
		b.inputs.remove(in)
	}
	return nil
}

func (b *Service) claimDemandLocked(in *backgroundInput) error {
	d := b.demands[in.id]
	if b.inputs.find(in.id) != in || d == nil || d.SessionID != in.sessionID || !d.Activity().Unstarted() {
		return fmt.Errorf("background demand changed before admission")
	}
	next := *d
	next.Status = "claimed"
	if err := b.saveDemandLocked(d, next); err != nil {
		return fmt.Errorf("persist demand admission: %w", err)
	}
	return nil
}

func (b *Service) settleDemandLocked(in *backgroundInput, outcome coordination.Outcome, reason string) error {
	// Cancellation or shutdown can retire a reservation before the host returns.
	// A later admission with the same ID owns its own receipt and waiter.
	if b.inputs.find(in.id) != in {
		return nil
	}
	d := b.demands[in.id]
	if d == nil || d.SessionID != in.sessionID || !d.Activity().Unsettled() {
		b.inputs.remove(in)
		return nil
	}
	retry := outcome == coordination.Retry && !b.closed && in.ctx.Err() == nil
	var saveErr error
	if !retry || d.Status != "queued" {
		next := *d
		next.Error = ""
		switch {
		case retry:
			next.Status = "queued"
		case outcome == coordination.Completed:
			next.Status = "done"
		default:
			next.Status = "interrupted"
			next.Error = reason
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
	if !retry {
		b.inputs.remove(in)
	}
	return saveErr
}
