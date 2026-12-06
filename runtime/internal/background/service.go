package background

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/backgroundresult"
	"nekocode/runtime/internal/backgroundstate"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/scheduler"
	"nekocode/runtime/internal/sessionlease"
	"nekocode/util/modelbudget"
)

const backgroundQueueLimit = 128

type backgroundEntry struct {
	roleScope protocol.TaskRoleScope // captured with the executable work at admission

	callBudget           *modelbudget.Budget
	recording            bool
	interactionID        core.RunID
	waitingApprovals     int
	waitingQuestions     int
	publishingWaitStatus bool
	workerStatus         string
	settling             bool // completion owns the attempt after this boundary
	workerSummary        protocol.RunSummary
	backgroundstate.Task
	work   protocol.BackgroundWork
	cancel context.CancelFunc
}

type backgroundInput struct {
	activity  *os.File // shared deletion guard retained until a transferred receipt settles
	handedOff bool     // persisted and available for another scheduler to resume
	input     core.Input
	sessionID string
	done      chan struct{}
	id        core.RunID
	ctx       context.Context
	cancel    context.CancelFunc
	doneOnce  sync.Once
}

type Service struct {
	idleRevision       idleBackgroundRevision                    // guarded by the runtime mutation gate
	detachedBudgets    map[string]map[string]*modelbudget.Budget // session -> admission binding -> original connection budget
	results            backgroundresult.Store
	retiredByTask      map[string]map[string]api.BackgroundUsage
	retired            map[string]api.BackgroundUsage
	host               coordination.Host
	mu                 sync.Mutex // state only; never held across storage I/O
	mutationMu         sync.Mutex // ordered persistent mutations, including rollback
	ctx                context.Context
	cancel             context.CancelFunc
	schedulerMu        sync.Mutex // orders scheduler startup and cancellation
	wake               chan struct{}
	wg                 sync.WaitGroup
	closed             bool
	entries            map[string]*backgroundEntry
	order              []string
	owners             map[string]*sessionlease.Lease
	retryAfter         time.Time
	retryDelay         time.Duration
	retryTimer         *time.Timer
	slots              scheduler.Slots
	inputs             []*backgroundInput
	pending            map[core.RunID]*backgroundInput
	coordinating       bool
	coordinatorCancel  context.CancelFunc
	coordinatorSession string
	demands            map[core.RunID]*backgroundstate.Demand
	demandOrder        []core.RunID
}

func New(rt coordination.Host) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{host: rt, ctx: ctx, cancel: cancel}
}

// Acquire initializes shared state before an admission or recovery can write it.
func (b *Service) initMapsLocked() {
	if b.entries != nil {
		return
	}
	b.entries = make(map[string]*backgroundEntry)
	b.owners = make(map[string]*sessionlease.Lease)
	b.pending = make(map[core.RunID]*backgroundInput)
	b.demands = make(map[core.RunID]*backgroundstate.Demand)
	b.retired = make(map[string]api.BackgroundUsage)
	b.retiredByTask = make(map[string]map[string]api.BackgroundUsage)
}

// Local admissions and durable state changes can both supply the first work.
func (b *Service) signalScheduler(activate bool) {
	b.schedulerMu.Lock()
	defer b.schedulerMu.Unlock()
	if b.wake == nil {
		if !activate || b.ctx == nil || b.ctx.Err() != nil {
			return
		}
		b.wake = make(chan struct{}, 1)
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			scheduler.Run(b.ctx, b.wake, b.schedule, func(err error) {
				b.host.Notify("Cannot persist background scheduling; retrying: " + err.Error())
			})
		}()
	}
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

func (b *Service) Signal() {
	// Durable hosts can discover another window's receipts on a session or mode change.
	b.signalScheduler(b.host.Storage.StatePath != nil)
}

// Busy reports work this runtime is executing or can dispatch. An omitted
// session list covers every session; transferred inputs belong to their owner.
func (b *Service) Busy(sessions ...string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.busyLocked(sessions...)
}

func (b *Service) busyLocked(sessions ...string) bool {
	matches := func(id string) bool { return len(sessions) == 0 || slices.Contains(sessions, id) }
	if b.coordinating && matches(b.coordinatorSession) {
		return true
	}
	for _, in := range b.pending {
		if !in.handedOff && matches(in.sessionID) {
			return true
		}
	}
	for _, e := range b.entries {
		if matches(e.SessionID) && (e.cancel != nil || e.Status == "queued" || e.Status == "waiting_dependencies") {
			return true
		}
	}
	return false
}

// GoalBusy observes the worker's owning scheduler, including other windows.
// A recovered, interrupted task no longer prevents goal continuation.
func (b *Service) GoalBusy(sessionID string) (bool, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return false, fmt.Errorf("task service closed")
	}
	busy := b.busyLocked(sessionID)
	if busy || sessionID == "" || b.hasLocalSessionLocked(sessionID) {
		b.mu.Unlock()
		return busy, nil
	}
	b.mu.Unlock()
	path := b.path(sessionID)
	if path == "" {
		return false, nil
	}
	file, orphan, err := sessionlease.OpenSnapshot(path)
	if err != nil || file == nil {
		return false, err
	}
	defer file.Close()
	if orphan {
		return false, nil
	}
	state, err := backgroundstate.ReadSnapshot(file, sessionID)
	if err != nil {
		return false, err
	}
	for _, task := range state.Tasks {
		if backgroundstate.Pending(task.Status) || task.Delivery == "claimed" {
			return true, nil
		}
	}
	for _, demand := range state.Demands {
		if demand.Status == "queued" || demand.Status == "claimed" {
			return true, nil
		}
	}
	return false, nil
}

func (b *Service) SessionBusy(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.coordinating && b.coordinatorSession == id {
		return true
	}
	for _, in := range b.pending {
		if in.sessionID == id {
			return true
		}
	}
	for _, e := range b.entries {
		if e.SessionID == id && (e.cancel != nil || backgroundstate.Pending(e.Status)) {
			return true
		}
	}
	return false
}
func (b *Service) Submit(ctx context.Context, work protocol.BackgroundWork) (protocol.BackgroundReceipt, error) {
	if err := ctx.Err(); err != nil {
		return protocol.BackgroundReceipt{}, err
	}
	if work.ID == "" || !utf8.ValidString(work.ID) || !utf8.ValidString(work.SessionID) {
		return protocol.BackgroundReceipt{}, fmt.Errorf("invalid background execution identity")
	}
	if work.ReviewPolicy != "" && work.ReviewPolicy != "immediate" && work.ReviewPolicy != "batch" {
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
	b.lockMutation()
	// Deletion owns the same mutation gate. Checking its durable marker
	// here also prevents submitting the retired ID after a restart.
	if deleted := b.host.Storage.Deleted; deleted != nil {
		b.mu.Unlock()
		tombstoned := deleted(work.SessionID, work.ID)
		b.mu.Lock()
		if tombstoned {
			b.unlockMutation()
			return protocol.BackgroundReceipt{}, fmt.Errorf("task %q has been deleted", work.ID)
		}
	}
	if b.closed || ctx.Err() != nil {
		b.unlockMutation()
		return protocol.BackgroundReceipt{}, fmt.Errorf("task service closed or coordinator cancelled")
	}
	budget := modelbudget.FromContext(ctx)
	if budget != nil && budget.Snapshot().WorkRemaining == 0 {
		b.unlockMutation()
		return protocol.BackgroundReceipt{}, modelbudget.ErrExhausted
	}
	if len(work.After) > 8 {
		b.unlockMutation()
		return protocol.BackgroundReceipt{}, fmt.Errorf("at most 8 dependencies")
	}
	dependencies := map[string]bool{}
	for _, id := range work.After {
		upstream := b.entries[id]
		if id == work.ID || dependencies[id] || upstream == nil || upstream.SessionID != work.SessionID || !protocol.TaskRoleFromContext(ctx).Allows(upstream.Owner) {
			b.unlockMutation()
			return protocol.BackgroundReceipt{}, fmt.Errorf("dependency must be a distinct accepted task in this session")
		}
		dependencies[id] = true
	}
	if b.dependedOnLocked(work.ID) {
		b.unlockMutation()
		return protocol.BackgroundReceipt{}, fmt.Errorf("task result is leased by a dependent task")
	}
	old := b.entries[work.ID]
	if old != nil && (old.SessionID != work.SessionID || !scope.AllowsApprovalUpgrade(old.Owner)) {
		b.unlockMutation()
		return protocol.BackgroundReceipt{}, fmt.Errorf("task belongs to another session or role")
	}
	if old != nil && work.ReviewPolicy == "" {
		work.ReviewPolicy = old.ReviewPolicy
	}
	// A durable task belongs to its original demand, across execution attempts.

	if old != nil {
		coordination := protocol.CoordinationFromContext(ctx)
		if coordination.Notification && coordination.GroupID != old.GroupID {
			b.unlockMutation()
			return protocol.BackgroundReceipt{}, fmt.Errorf("completion notification cannot resume another demand")
		}
		work.GroupID = old.GroupID
	}
	if old != nil && (old.Status == "queued" || old.Status == "waiting_dependencies" || old.cancel != nil || (!old.Notified && old.Delivery != "failed" && !(old.Delivery == "claimed" && old.GroupID == work.GroupID))) {
		var err error
		if old.Status == "queued" || old.Status == "waiting_dependencies" || old.cancel != nil {
			err = fmt.Errorf("task %q is still active (status=%s); use task_list to inspect its status, wait for the completion notification, then read task_result or resume", work.ID, old.Status)
		} else {
			err = fmt.Errorf("%w: task %q has finished. No new attempt started. Finish independent work and end this turn so the coordinator can receive the completion notice. Resume this ID from that notice if its report requires more work", protocol.ErrBackgroundResumeDeliveryPending, work.ID)
		}
		b.unlockMutation()
		return protocol.BackgroundReceipt{}, err
	}
	queued := 0
	for _, e := range b.entries {
		if e.Status == "queued" || e.Status == "waiting_dependencies" {
			queued++
		}
	}
	if queued >= backgroundQueueLimit {
		b.unlockMutation()
		return protocol.BackgroundReceipt{}, fmt.Errorf("background queue is full")
	}
	// Retain only consumed terminal history when making space. Unconsumed
	// results and executable jobs cannot be silently dropped.
	for old == nil && len(b.entries) >= backgroundstate.HistoryLimit {
		evicted := false
		for _, id := range b.order {
			if dependencies[id] {
				continue
			}
			if e := b.entries[id]; e != nil && !b.dependedOnLocked(e.ID) && e.Notified && len(e.PendingUpdates) == 0 && e.cancel == nil && (e.Status != "queued" && e.Status != "waiting_dependencies") {
				if err := b.removeTaskLocked(e, false); err != nil {
					b.unlockMutation()
					return protocol.BackgroundReceipt{}, err
				}
				evicted = true
				break
			}
		}
		if !evicted {
			break
		}
	}
	if old == nil && len(b.entries) >= backgroundstate.HistoryLimit {
		b.unlockMutation()
		return protocol.BackgroundReceipt{}, fmt.Errorf("background history full; consume pending results first")
	}
	entry := &backgroundEntry{
		roleScope: scope, callBudget: budget, interactionID: core.RunID("task_scope_" + uuid.NewString()),
		work: work,
		Task: backgroundstate.Task{Owner: scope.Role, ResultVersion: 1, Prompt: work.Prompt, UpdateSequence: work.UpdateSequenceFloor, ID: work.ID, SessionID: work.SessionID, GroupID: work.GroupID, Title: work.Title, Profile: work.Profile, Status: "queued"},
	}
	if old != nil {
		entry.PendingUpdates = append([]string(nil), old.PendingUpdates...)
		// Retained sidecar history may lag behind the child's committed receipt.
		// Never let it lower the floor used to assign newly appended updates.
		entry.UpdateSequence = max(entry.UpdateSequence, old.UpdateSequence)
	}
	entry.After = append([]string(nil), work.After...)
	if budget != nil {
		entry.BudgetBinding = uuid.NewString()
	}
	entry.ReviewPolicy = work.ReviewPolicy
	entry.Isolation, entry.SchedulingNote = work.Isolation, work.SchedulingNote
	if len(entry.After) > 0 {
		entry.Status, entry.QueueReason = "waiting_dependencies", "waiting_dependencies"
	}
	if old != nil {
		entry.Usage = old.Usage
		entry.AttemptSeq = old.AttemptSeq
	}
	if err := b.saveTaskLocked(entry, entry.Task); err != nil {
		b.unlockMutation()
		return protocol.BackgroundReceipt{}, err
	}
	b.entries[work.ID] = entry
	if old == nil {
		b.order = append(b.order, work.ID)
	}
	b.unlockMutation()
	b.host.PublishStep("", protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: work.ID, SubAgentProfile: work.Profile, SubAgentStatus: "queued", SubAgentPrompt: protocol.SubagentTextPreview(work.Prompt, 1024)}, work.SessionID)
	b.signalScheduler(true)
	return protocol.BackgroundReceipt{ID: work.ID, GroupID: work.GroupID, Status: "queued"}, nil
}

func (b *Service) schedule() (bool, error) {
	dispatchErr := b.dispatch()
	waiting := false
	coordinationErr := b.coordinate()
	if errors.Is(coordinationErr, errObserveBackground) {
		waiting = true
		coordinationErr = nil
	}
	return waiting, errors.Join(dispatchErr, coordinationErr, b.releaseIdleOwners())
}

func (e *backgroundEntry) candidate() scheduler.Candidate {
	return scheduler.Candidate{Group: e.GroupID, Status: e.Status}
}

func (b *Service) dispatch() (err error) {
	var blocked []blockedTask
	defer func() {
		for _, task := range blocked {
			b.host.PublishStep("", protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: task.id, SubAgentStatus: "blocked"}, task.session)
		}
	}()
	b.host.Gate.Lock()
	defer b.host.Gate.Unlock()
	limit := b.host.Scheduling()
	b.lockMutation()
	defer b.unlockMutation()
	if b.closed {
		return nil
	}
	defer func() {
		if saveErr := b.saveQueueReasonsLocked(limit); saveErr != nil {
			err = errors.Join(err, saveErr)
		}
	}()
	blocked, dependencyErr := b.resolveDependenciesLocked()
	for b.slots.Active() < limit {
		var next *backgroundEntry
		for id := range b.slots.Candidates(b.order, func(id string) scheduler.Candidate {
			return b.entries[id].candidate()
		}) {
			e := b.entries[id]
			if e.work.Run == nil {
				continue
			}
			next = e
			break
		}
		if next == nil {
			return dependencyErr
		}
		e := next
		admitted := e.Task
		admitted.AttemptID = uuid.NewString()
		admitted.AttemptSeq++
		admitted.Status = "running"
		if err := b.saveTaskLocked(e, admitted); err != nil {
			return errors.Join(dependencyErr, fmt.Errorf("persist background attempt admission: %w", err))
		}
		ctx, cancel := context.WithCancel(modelbudget.WithRole(modelbudget.WithBudget(b.ctx, e.callBudget), modelbudget.Work, e.ID))
		e.cancel = cancel
		e.recording = true
		b.slots.Start(e.candidate())
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			b.execute(ctx, e)
		}()
	}
	return dependencyErr
}

func (b *Service) execute(ctx context.Context, e *backgroundEntry) {
	// Receipt updates replace backgroundstate.Task under mu. Capture the execution
	// identity once rather than reading even unchanged fields concurrently.
	b.mu.Lock()
	taskID, sessionID, groupID, interactionID := e.ID, e.SessionID, e.GroupID, e.interactionID
	identity := protocol.ExecutionIdentity{RunID: "task_" + taskID, TaskID: taskID, AttemptID: e.AttemptID}
	run := e.work.Run
	b.mu.Unlock()
	if release := b.host.BeginRecording(interactionID, sessionID); release != nil {
		defer release()
	}
	ctx = protocol.WithCoordination(ctx, protocol.Coordination{GroupID: groupID})
	ctx = protocol.WithExecutionIdentity(ctx, identity)
	ctx = protocol.WithTaskRole(ctx, e.roleScope)
	ctx = protocol.WithBackgroundResultReader(ctx, workerResultReader{service: b, session: sessionID, scope: e.roleScope})
	host := backgroundHost{tasks: b, ctx: ctx, id: taskID, sessionID: sessionID, interactionID: interactionID}
	var result protocol.BackgroundResult
	var err error
	func() {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("background execution panicked: %v", p)
			}
		}()
		result, err = run(ctx, host)
	}()
	status := "completed"
	if err != nil {
		status = "failed"
	}
	b.lockMutation()
	// The worker reports its outcome without publishing a terminal event.
	// Runtime owns settlement and applies cancellation with final priority.
	if err == nil {
		switch e.workerStatus {
		case "partial", "failed", "interrupted":
			status = e.workerStatus
		}
	}
	// The public host contract owns settlement, independently of any subagent
	// bridge callbacks. Unfinished handoffs can never satisfy successful deps.
	if status == "completed" && result.Review != nil && len(result.Review.Unfinished) > 0 {
		status = "partial"
	}
	// Cancellation has final priority, including while waiting for the queue lock.
	if ctx.Err() != nil {
		status = "interrupted"
	}
	// This short state-locked decision orders completion against cancellation.
	// Later cancellation cannot rewrite an immutable attempt result.
	e.settling = true
	next, commitErr := b.commitResultLocked(e, result, status, err)
	if commitErr != nil {
		err = errors.Join(err, fmt.Errorf("persist background result: %w", commitErr))
		status = "failed"
		if ctx.Err() != nil {
			status = "interrupted"
		}
		next = e.Task
		next.ResultRef, next.Review, next.ReviewComplete = "", nil, false
		next.Result, next.ResultTruncated = "", false
		next.Error = backgroundresult.BoundedText(err.Error())
	}
	next.Status = status
	saveErr := b.saveTaskLocked(e, next)
	if saveErr != nil {
		// The canonical outcome is already immutable; only delivery failed.
		e.Task = next
		e.Delivery = "failed"
		e.DeliveryError = backgroundresult.BoundedText("Background result receipt persistence failed: " + saveErr.Error())
		b.markDirtyLocked(sessionID)
	}
	cancel := e.cancel
	e.cancel = nil
	releaseBackgroundWork(e)
	e.work.Run = nil
	b.slots.Finish()
	attemptID, attemptSeq := e.AttemptID, e.AttemptSeq
	summary := e.workerSummary
	b.unlockMutation()
	cancel()
	b.host.Approvals.RejectRun(interactionID)
	b.host.Questions.RejectRun(interactionID)
	b.host.PublishStep(interactionID, protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: taskID, SubAgentStatus: status, SubAgentAttemptID: attemptID, SubAgentAttemptSeq: attemptSeq, Summary: &summary}, sessionID)
	if saveErr != nil {
		b.host.Notify("Background result persistence failed: " + saveErr.Error())
	}
	b.Signal()
}

// BackgroundTasks exposes receipts independently of foreground RunStatus.
func (b *Service) BackgroundTasks(sessionID string) ([]backgroundstate.Task, error) {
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
	var limit int
	if view == b {
		limit = b.host.Scheduling()
	}
	view.mu.Lock()
	defer view.mu.Unlock()
	out := make([]backgroundstate.Task, 0)
	for _, id := range view.order {
		if e := view.entries[id]; e.SessionID == sessionID {
			task := e.Task
			if view == b {
				task.QueueReason = b.queueReasonLocked(e, limit)
			}
			task.Prompt = protocol.SubagentTextPreview(task.Prompt, 1024)
			task.PendingUpdates = append([]string(nil), task.PendingUpdates...)
			task.After = append([]string(nil), task.After...)
			task.Review = task.Review.Clone()
			out = append(out, task)
		}
	}
	return out, nil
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
	queued := e.Status == "queued" || e.Status == "waiting_dependencies"
	if !queued {
		cancel := e.cancel
		owner := e.interactionID
		if e.settling {
			cancel = nil
		}
		if cancel != nil {
			cancel()
		}
		b.mu.Unlock()
		if cancel != nil {
			b.host.Approvals.RejectRun(owner)
			b.host.Questions.RejectRun(owner)
		}
		return nil
	}
	b.mu.Unlock()

	// A queued task may have started while waiting for the persistent writer.
	// Re-select its current execution before changing or saving its receipt.
	b.lockMutation()
	if err := ctx.Err(); err != nil {
		b.unlockMutation()
		return err
	}
	e = b.entries[id]
	if e == nil || e.SessionID != sessionID || !protocol.TaskRoleFromContext(ctx).Allows(e.Owner) {
		b.unlockMutation()
		return fmt.Errorf("background task not found in session")
	}
	cancel, owner := e.cancel, e.interactionID
	settling := e.settling
	queued = e.Status == "queued" || e.Status == "waiting_dependencies"
	if !settling && cancel != nil {
		cancel()
	}
	var err error
	if queued {
		next := e.Task
		next.Status = "interrupted"
		next.Error = "cancelled before execution"
		err = b.saveTaskLocked(e, next)
		if err == nil {
			releaseBackgroundWork(e)
			e.work.Run = nil
		}
	}
	b.unlockMutation()
	if !settling {
		b.host.Approvals.RejectRun(owner)
		b.host.Questions.RejectRun(owner)
	}
	if queued && err == nil {
		b.host.PublishStep("", protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: id, SubAgentStatus: "interrupted"}, sessionID)
	}
	b.Signal()
	return err
}

func (b *Service) Close() {
	// Cancellation does not wait for pending storage commits.
	b.schedulerMu.Lock()
	b.cancel()
	b.schedulerMu.Unlock()
	b.lockMutation()
	b.closed = true
	for _, e := range b.entries {
		if e.cancel != nil {
			e.cancel()
		}
		if e.Status == "queued" || e.Status == "waiting_dependencies" {
			e.Status = "interrupted"
			e.Error = "runtime closed before execution"
			releaseBackgroundWork(e)
			e.work.Run = nil
		}
	}
	for id, in := range b.pending {
		if d := b.demands[id]; d != nil && d.Status == "claimed" {
			d.Status = "interrupted"
			d.Error = "runtime stopped after admission"
		}
		in.cancel()
		in.finish()
	}
	b.pending = nil
	b.inputs = nil
	for sessionID := range b.owners {
		if err := b.saveLocked(sessionID); err != nil {
			b.host.Notify("Background shutdown persistence failed: " + err.Error())
		}
	}
	b.unlockMutation()
	// Reject waits before joining executors, including when the foreground is idle.
	b.host.Approvals.Close()
	b.host.Questions.Close()
	b.wg.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.retryTimer != nil {
		b.retryTimer.Stop()
	}
	b.detachedBudgets = nil
	for id, owner := range b.owners {
		owner.Close()
		delete(b.owners, id)
	}
}

func (in *backgroundInput) finish() {
	in.doneOnce.Do(func() {
		if in.activity != nil {
			in.activity.Close()
		}
		close(in.done)
	})
}

// BackgroundTaskPrompt returns the accepted task instruction before a child
// transcript exists. Foreground tasks have their own child-session record.
func (b *Service) BackgroundTaskPrompt(sessionID, id string) (string, error) {
	if err := b.host.EnsureOpen(); err != nil {
		return "", err
	}
	if sessionID == "" {
		sessionID = b.host.Session()
	}
	view, doneReading, err := b.observation(sessionID)
	if err != nil {
		return "", err
	}
	defer doneReading()
	view.mu.Lock()
	defer view.mu.Unlock()
	e := view.entries[id]
	if e == nil || e.SessionID != sessionID {
		return "", nil
	}
	return e.Prompt, nil
}

func (b *Service) PendingPlan(sessionID, groupID string) int {
	super, role := b.host.SuperAgent(), b.host.Role()
	b.mu.Lock()
	defer b.mu.Unlock()
	count := 0
	for _, entry := range b.entries {
		if entry.SessionID != sessionID || entry.GroupID != groupID {
			continue
		}
		if backgroundstate.Pending(entry.Status) || (super && role.AllowsReport(entry.Owner) && entry.review().Ready(sessionID)) {
			count++
		}
	}
	return count
}
