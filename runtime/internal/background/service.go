package background

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/google/uuid"

	modelbudget "nekocode/agent/budget"
	"nekocode/internal/cleanup"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundresult "nekocode/runtime/internal/background/result"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/scheduler"
	"nekocode/runtime/internal/sessionlease"
)

type backgroundEntry struct {
	reviewRetry     scheduler.Backoff
	queueSequence   uint64
	publishingQueue bool                   // retain a queued receipt until its notice reaches observers
	roleScope       protocol.TaskRoleScope // captured with the executable work at admission

	callBudget           *modelbudget.Budget
	interactionID        core.RunID
	waitingApprovals     int
	waitingQuestions     int
	publishingWaitStatus bool
	workerStatus         string
	settling             bool // completion owns the attempt after this boundary
	workerSummary        protocol.RunSummary
	backgroundstate.Task
	// The receipt owns the admitted metadata. Only these callbacks are live.
	run     func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error)
	release func()
	cancel  context.CancelFunc
}

// A terminal status can be visible while a worker releases its slot or
// publishes the event that closes its queued receipt.
func (e *backgroundEntry) reservedLocked() bool {
	return e.cancel != nil || e.publishingQueue
}

func (e *backgroundEntry) hasWorkLocked() bool {
	return e.reservedLocked() || protocol.TaskActive(e.Status)
}

// A coordinator can own delivery after execution has finished.
func (e *backgroundEntry) inFlightLocked() bool {
	return e.reservedLocked() || e.Activity().InFlight()
}

type Service struct {
	idleRevision    idleBackgroundRevision                    // guarded by the runtime mutation gate
	detachedBudgets map[string]map[string]*modelbudget.Budget // session -> admission binding -> original connection budget
	results         backgroundresult.Store
	retiredByTask   map[string]map[string]api.BackgroundUsage
	retired         map[string]api.BackgroundUsage
	host            coordination.Host
	mu              sync.Mutex // state only; never held across storage I/O
	mutationMu      sync.Mutex // ordered persistent mutations, including rollback
	ctx             context.Context
	cancel          context.CancelFunc
	schedulerMu     sync.Mutex // orders scheduler startup and cancellation
	wake            chan struct{}
	wg              sync.WaitGroup
	closed          bool
	entries         map[string]*backgroundEntry
	order           []string
	owners          map[string]*sessionlease.Lease
	slots           scheduler.Slots
	lastSubmission  uint64
	inputs          inputQueue
	coordinator     *coordinatorTurn
	demands         map[core.RunID]*backgroundstate.Demand
	demandOrder     []core.RunID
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
	return b.busyLocked(false, sessions...)
}

// Session deletion also waits for local callers following a transferred input.
func (b *Service) SessionBusy(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.busyLocked(true, id)
}

func (b *Service) busyLocked(includeTransferred bool, sessions ...string) bool {
	matches := func(id string) bool { return len(sessions) == 0 || slices.Contains(sessions, id) }
	if b.coordinator != nil && matches(b.coordinator.sessionID) {
		return true
	}
	for _, in := range b.inputs {
		if (includeTransferred || !in.handedOff) && matches(in.sessionID) {
			return true
		}
	}
	for _, e := range b.entries {
		if matches(e.SessionID) && e.hasWorkLocked() {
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
	busy := b.busyLocked(false, sessionID)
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
	defer cleanup.Close(file)
	if orphan {
		return false, nil
	}
	state, err := backgroundstate.ReadSnapshot(file, sessionID)
	if err != nil {
		return false, err
	}
	for i := range state.Tasks {
		if state.Tasks[i].Activity().InFlight() {
			return true, nil
		}
	}
	for i := range state.Demands {
		if state.Demands[i].Activity().InFlight() {
			return true, nil
		}
	}
	return false, nil
}

func (b *Service) schedule() (scheduler.Wake, error) {
	dispatchErr := b.dispatch()
	next, coordinationErr := b.coordinate()
	return next, errors.Join(dispatchErr, coordinationErr)
}

func (e *backgroundEntry) candidate() scheduler.Candidate {
	return scheduler.Candidate{SessionID: e.SessionID, Group: e.GroupID, Status: e.Status, Sequence: e.queueSequence}
}

// An admission or a dependency transition wakes the scheduler. Idle polls
// need neither a configuration snapshot nor the persistent writer lock.
func (b *Service) needsDispatch() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.entries {
		if !e.publishingQueue && (protocol.TaskQueued(e.Status) || e.QueueReason != "") {
			return true
		}
	}
	return false
}

func (b *Service) dispatch() error {
	if !b.needsDispatch() {
		return nil
	}
	// Observers may query the scheduler. Publish committed changes only
	// after releasing both the mutation gate and the task lock.
	changes, err := b.admitReady()
	for _, task := range changes {
		action := protocol.StepActionSubAgentUpdate
		if task.status == "blocked" {
			action = protocol.StepActionSubAgentEnd
		}
		b.publishQueueStep(protocol.StepEvent{Action: action, SubAgentID: task.id, SubAgentStatus: task.status}, task.session)
	}
	return err
}

func (b *Service) admitReady() ([]dependencyChange, error) {
	var releases workReleases
	defer releases.run()
	b.host.Gate.Lock()
	defer b.host.Gate.Unlock()
	limit := b.host.Scheduling()
	b.lockMutation()
	defer b.unlockMutation()
	if b.closed {
		return nil, nil
	}
	changes, dependencyErr := b.resolveDependenciesLocked(limit, &releases)
	admissionErr := b.startQueuedLocked(limit)
	// Workers admitted in this pass publish their own start.
	pending := changes[:0]
	for _, change := range changes {
		if e := b.entries[change.id]; e.Status == change.status {
			e.publishingQueue = true
			pending = append(pending, change)
		}
	}
	return pending, errors.Join(dependencyErr, admissionErr, b.saveQueueReasonsLocked(limit))
}

func (b *Service) startQueuedLocked(limit int) error {
	for b.slots.Active() < limit {
		id := b.slots.Next(b.order, func(id string) scheduler.Candidate {
			e := b.entries[id]
			if e.run == nil || e.publishingQueue {
				return scheduler.Candidate{}
			}
			return e.candidate()
		})
		if id == "" {
			return nil
		}
		e := b.entries[id]
		admitted := e.Task
		admitted.AttemptID = uuid.NewString()
		admitted.AttemptSeq++
		admitted.Status = "running"
		if err := b.saveTaskLocked(e, admitted); err != nil {
			return fmt.Errorf("persist background attempt admission: %w", err)
		}
		ctx, cancel := context.WithCancel(modelbudget.WithRole(modelbudget.WithBudget(b.ctx, e.callBudget), modelbudget.Work, e.ID))
		e.cancel = cancel
		b.slots.Start(e.candidate())
		b.wg.Go(func() { b.execute(ctx, e) })
	}
	return nil
}

func (b *Service) execute(ctx context.Context, e *backgroundEntry) {
	// Receipt updates replace backgroundstate.Task under mu. Capture the execution
	// identity once rather than reading even unchanged fields concurrently.
	b.mu.Lock()
	taskID, sessionID, groupID, interactionID := e.ID, e.SessionID, e.GroupID, e.interactionID
	identity := protocol.ExecutionIdentity{RunID: string(core.TaskRunID(taskID)), TaskID: taskID, AttemptID: e.AttemptID}
	run := e.run
	var releases workReleases
	releases.take(e)
	b.mu.Unlock()
	if release := b.host.BeginRecording(interactionID, sessionID); release != nil {
		defer release()
	}
	ctx = protocol.WithCoordination(ctx, protocol.Coordination{GroupID: groupID})
	ctx = protocol.WithExecutionIdentity(ctx, identity)
	ctx = protocol.WithTaskRole(ctx, e.roleScope)
	ctx = protocol.WithBackgroundResultReader(ctx, workerResultReader{service: b, session: sessionID, scope: e.roleScope})
	host := backgroundHost{tasks: b, ctx: ctx, id: taskID, sessionID: sessionID, interactionID: interactionID}
	// The worker owns both callbacks until it has detached the result and
	// released its resources. Keep the slot occupied throughout cleanup.
	var result protocol.BackgroundResult
	var failed bool
	var diagnostic string
	func() {
		defer func() {
			if p := recover(); p != nil {
				failed = true
				diagnostic = hostDiagnostic(fmt.Errorf("background execution panicked: %v", p))
			}
		}()
		defer releases.run()
		var err error
		result, err = run(ctx, host)
		failed, diagnostic = err != nil, hostDiagnostic(err)
		if result.Review != nil {
			result.Review = result.Review.Clone()
			result.Text = ""
		}
	}()
	b.lockMutation()
	saveErr := b.settleWorkerLocked(ctx, e, result, failed, diagnostic)
	status := e.Status
	cancel := e.cancel
	b.slots.Finish(e.candidate())
	attemptID, attemptSeq := e.AttemptID, e.AttemptSeq
	summary := e.workerSummary
	b.unlockMutation()
	cancel()
	b.rejectInteractions(interactionID)
	b.host.PublishStep(interactionID, protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: taskID, SubAgentStatus: status, SubAgentAttemptID: attemptID, SubAgentAttemptSeq: attemptSeq, Summary: &summary}, sessionID)
	// The slot is free, but a resume must wait for the old receipt to close.
	// Finish against this execution even if the session was detached.
	b.mu.Lock()
	e.cancel = nil
	b.mu.Unlock()
	if saveErr != nil {
		b.host.Notify("Background result persistence failed: " + saveErr.Error())
	}
	b.Signal()
}

// BackgroundTasks exposes receipts independently of foreground RunStatus.
func (b *Service) BackgroundTasks(sessionID string) ([]core.BackgroundTask, error) {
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
	limit := view.lockTaskView(sessionID, view == b)
	defer view.mu.Unlock()
	out := make([]core.BackgroundTask, 0)
	for _, id := range view.order {
		if e := view.entries[id]; e.SessionID == sessionID {
			task := e.Task.View()
			if view == b {
				task.QueueReason = b.slots.Reason(task.Status, limit)
			}
			out = append(out, task)
		}
	}
	return out, nil
}

func (b *Service) Close() {
	// Cancellation does not wait for pending storage commits.
	b.schedulerMu.Lock()
	b.cancel()
	b.schedulerMu.Unlock()
	var releases workReleases
	b.lockMutation()
	b.closed = true
	for _, e := range b.entries {
		if e.cancel != nil {
			e.cancel()
		}
		if protocol.TaskQueued(e.Status) {
			e.Interrupt("runtime closed before execution")
			releases.take(e)
		}
	}
	for _, in := range b.inputs {
		if d := b.demands[in.id]; d != nil && d.Status == "claimed" {
			d.Status = "interrupted"
			d.Error = "runtime stopped after admission"
		}
		in.finish()
	}
	b.inputs = nil
	var saveErr error
	for sessionID := range b.owners {
		saveErr = errors.Join(saveErr, b.saveLocked(sessionID))
	}
	b.unlockMutation()
	releases.run()
	if saveErr != nil {
		b.host.Notify("Background shutdown persistence failed: " + saveErr.Error())
	}
	// Reject waits before joining executors, including when the foreground is idle.
	b.host.Approvals.Close()
	b.host.Questions.Close()
	b.wg.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.detachedBudgets = nil
	for id, owner := range b.owners {
		owner.Close()
		delete(b.owners, id)
	}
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
		if !entry.visibleInPlan(sessionID, groupID, role) {
			continue
		}
		if entry.hasWorkLocked() || (super && entry.review().Ready(sessionID)) {
			count++
		}
	}
	return count
}

// WaitState observes work and its unclaimed receipt under the same lock.
// Tasks awaiting a question or approval need attention and cannot yield here.
func (b *Service) WaitState(sessionID, groupID, taskID string) protocol.BackgroundWait {
	if !b.host.SuperAgent() {
		return protocol.BackgroundWait{}
	}
	role := b.host.Role()
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[taskID]
	if b.closed || !e.visibleInPlan(sessionID, groupID, role) {
		return protocol.BackgroundWait{}
	}
	review := e.review()
	if review.Ready(sessionID) {
		return protocol.BackgroundWait{ReviewPending: true, ReviewComplete: e.Status == "completed" && e.ReviewComplete && scheduler.BatchableHandoff(&e.Task)}
	}
	return protocol.BackgroundWait{Running: review.BudgetAvailable() && (e.Status == "running" || protocol.TaskQueued(e.Status))}
}
