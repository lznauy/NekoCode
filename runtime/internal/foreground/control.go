package foreground

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"nekocode/internal/filelock"
	"nekocode/internal/slash"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
)

const redactedSecret = "[redacted]"

// RedactInputText masks connector credentials before persistence or display.
func RedactInputText(input string) string {
	// History normalization calls this for every prompt, including large pastes.
	// Bare verbs are accepted by connector clients as well as slash commands.
	head, _ := slash.CutWord(input)
	name := strings.TrimPrefix(head, "/")
	plugin := strings.EqualFold(name, "plugin")
	if !plugin && !strings.EqualFold(name, "connect") && !strings.EqualFold(head, "/im") {
		return input
	}
	fields := strings.Fields(input)
	if plugin && len(fields) >= 3 && strings.EqualFold(fields[1], "install") {
		if parsed, err := url.Parse(fields[2]); err == nil {
			if parsed.User != nil {
				parsed.User = nil
				fields[2] = parsed.String()
				return strings.Join(fields, " ")
			}
		}
		if at := strings.LastIndex(fields[2], "@"); at >= 0 {
			suffix := fields[2][at+1:]
			host := strings.ToLower(suffix)
			if strings.HasPrefix(host, "github.com:") || strings.HasPrefix(host, "gitlab.com:") {
				fields[2] = suffix
				return strings.Join(fields, " ")
			}
		}
	}
	verb := 0
	if len(fields) != 0 && strings.EqualFold(fields[0], "/im") {
		verb = 1
	}
	if len(fields) < verb+4 || !strings.EqualFold(strings.TrimPrefix(fields[verb], "/"), "connect") {
		return input
	}
	keep := verb + 3
	switch strings.ToLower(fields[verb+2]) {
	case "token":
	case "add":
		if len(fields) > keep+1 {
			keep++
		}
	default:
		return input
	}
	return strings.Join(append(fields[:keep], redactedSecret), " ")
}

type detachedRunKey struct{}

// WithDetachedRun keeps StartRun admission bound to ctx, but gives an accepted
// run its own cancellation lifetime. The runtime still cancels it on abort or
// shutdown. Ordinary StartRun callers retain their existing cancellation semantics.
func WithDetachedRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, detachedRunKey{}, true)
}

func (r *Runtime) StartRun(ctx context.Context, input core.Input) (core.RunID, error) {
	turn, err := r.startCurrentRun(ctx, input, nil, nil)
	return turn.id, err
}

// StartRunIfCurrent admits a queued message only in the session that owns it.
func (r *Runtime) StartRunIfCurrent(ctx context.Context, sessionID string, input core.Input) (core.RunID, error) {
	turn, err := r.startCurrentRun(ctx, input, func() error { return r.checkQueuedSessionLocked(sessionID) }, nil)
	return turn.id, err
}

// StartConnectorRun binds an incoming message to its receiving session while
// preserving normal Super Agent inbox admission during an active turn.
func (r *Runtime) StartConnectorRun(ctx context.Context, sessionID string, input core.Input) (core.RunID, error) {
	turn, err := r.startCurrentRun(ctx, input, func() error { return r.checkDisplayedSession(&sessionID, "connector_input") }, nil)
	return turn.id, err
}

func (r *Runtime) startCurrentRun(ctx context.Context, input core.Input, checkSession func() error, admission *coordination.Admission) (foregroundTurn, error) {
	if err := ctx.Err(); err != nil {
		return foregroundTurn{}, err
	}
	if err := r.mutationMu.LockContext(ctx); err != nil {
		return foregroundTurn{}, err
	}
	defer r.mutationMu.Unlock()
	if checkSession != nil {
		if err := checkSession(); err != nil {
			return foregroundTurn{}, err
		}
	}
	return r.startRunLocked(ctx, input, nil, "", admission)
}

// ExecuteLocalCommandIfCurrent keeps queued local commands inside the same
// session selection barrier as queued foreground runs.
func (r *Runtime) ExecuteLocalCommandIfCurrent(ctx context.Context, sessionID, input string) (string, protocol.LocalCommandResult, error) {
	if err := r.mutationMu.LockContext(ctx); err != nil {
		return "", protocol.LocalCommandNotCommand, err
	}
	defer r.mutationMu.Unlock()
	if err := r.checkQueuedSessionLocked(sessionID); err != nil {
		return "", protocol.LocalCommandNotCommand, err
	}
	// Only idle turns reach the queue. Pausing a live goal belongs to
	// ExecuteInteractiveCommandIfCurrent, outside the selection gate.
	if execute := r.services.Commands.ExecuteLocalCommand; execute != nil {
		out, status := execute(ctx, input)
		return out, status, nil
	}
	return "", protocol.LocalCommandNotCommand, nil
}

// Caller owns mutationMu. A competing run must never absorb queued input
// through Super Agent's separate background inbox.
func (r *Runtime) checkQueuedSessionLocked(sessionID string) error {
	r.mu.Lock()
	closed, idle := r.closed, r.turn.status == core.RunIdle
	r.mu.Unlock()
	if closed {
		return api.NewError(api.ErrorClosed, "queued_input", "runtime closed")
	}
	if !idle {
		return api.NewError(api.ErrorBusy, "queued_input", "another run is still active")
	}
	return r.checkDisplayedSession(&sessionID, "queued_input")
}

// Check the input before any session switch and on final admission.
func (r *Runtime) validateRunInput(ctx context.Context, input core.Input, operation string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(input.Text) == "" {
		return api.NewError(api.ErrorInvalidInput, operation, "empty input")
	}
	if len(input.Images) > MaxImageAttachments {
		return api.NewError(api.ErrorInvalidInput, operation, "too many image attachments")
	}
	return nil
}

// Caller holds mu while validating the current turn and selecting its ID.
func (r *Runtime) checkRunStartLocked(op string, steerTarget core.RunID) error {
	switch {
	case r.closed:
		return api.NewError(api.ErrorClosed, op, "closed")
	case r.cancelMutation != nil:
		return api.NewError(api.ErrorBusy, op, "runtime capability mutation in progress")
	case r.sessionRestoreFailed:
		return api.NewError(api.ErrorConflict, op, "previous session restoration failed")
	case steerTarget != "" && (steerTarget != r.turn.id || !r.turn.active()):
		return api.NewError(api.ErrorConflict, "steer_run", fmt.Sprintf("run %s is no longer active", steerTarget))
	}
	return nil
}

// startRunLocked preserves normal admission while the caller holds mutationMu.
func (r *Runtime) startRunLocked(ctx context.Context, input core.Input, scope *scopedSession, steerTarget core.RunID, admission *coordination.Admission) (foregroundTurn, error) {
	if err := r.validateRunInput(ctx, input, "start_run"); err != nil {
		return foregroundTurn{}, err
	}
	if scope != nil && r.services.Modes.Current != nil && !sessionModeRecoveryCommand(input.Text) {
		if err := scope.validateMode(r.services.Modes.Current()); err != nil {
			return foregroundTurn{}, err
		}
	}
	sessionID := r.CurrentSessionID()
	var runID core.RunID
	var claim func() error
	if admission != nil {
		// Recheck persisted demands against today's registry before claiming them.
		if admission.QueuedID != "" && r.IsSlashCommand(input.Text) {
			return foregroundTurn{}, api.NewError(api.ErrorInvalidInput, "queued_input", "a queued message cannot execute a control command")
		}
		if admission.SessionID != sessionID || !r.superAgent() {
			return foregroundTurn{}, api.NewError(api.ErrorConflict, "submit_background_demand", "session or mode changed; keep the draft and retry")
		}
		runID, claim = admission.QueuedID, admission.Claim
	}
	if len(input.Images) > 0 && !r.ImageAttachmentsEnabled() {
		return foregroundTurn{}, api.NewError(api.ErrorUnsupported, "start_run", "image attachments require a configured image understanding model")
	}
	r.mu.Lock()
	if err := r.checkRunStartLocked("start_run", steerTarget); err != nil {
		r.mu.Unlock()
		return foregroundTurn{}, err
	}
	if r.turn.status != core.RunIdle {
		busy := r.turn
		r.mu.Unlock()
		if claim == nil && r.superAgent() && !protocol.CoordinationFromContext(ctx).Notification {
			queued, err := r.background.QueueInput(ctx, input)
			return foregroundTurn{id: queued}, err
		}
		return busy, api.NewError(api.ErrorBusy, "start_run", fmt.Sprintf("run %s is %s", busy.id, busy.status))
	}
	r.nextRun++
	if runID == "" {
		runID = core.RunID(fmt.Sprintf("run_%d_%s", r.nextRun, uuid.NewString()))
	}
	r.mu.Unlock()
	submission := runSubmission{input: input, sessionID: sessionID}
	submission.pending, _ = r.runner.(submissionWriter)
	if claim != nil || protocol.IsGoalContinuation(ctx) {
		defer submission.close()
		var err error
		ctx, err = r.admitAutomatic(ctx, &submission, claim)
		if err != nil {
			return foregroundTurn{}, err
		}
	}
	return r.launchRun(ctx, runID, scope, &submission)
}

// Record and install the run before transferring the writer to its goroutine.
// On failure the caller still owns the writer and the draft.
func (r *Runtime) launchRun(ctx context.Context, runID core.RunID, scope *scopedSession, submission *runSubmission) (foregroundTurn, error) {
	// Registration precedes Running: steering must not publish into the
	// previous run's recording destination while this run is starting.
	if err := r.beginRecordedRun(runID); err != nil {
		return foregroundTurn{}, err
	}
	if err := ctx.Err(); err != nil {
		r.releaseRecordedRun(runID)
		return foregroundTurn{}, err
	}
	// Allocate the requested identity after recording succeeds so a failed
	// admission leaves the draft retryable.
	if submission.input.EnsureSessionIdentity && submission.sessionID == "" && r.services.Sessions.EnsureSessionIdentity != nil {
		submission.sessionID = r.services.Sessions.EnsureSessionIdentity()
		r.bindRecordedRun(runID)
	}
	r.contextView.invalidate()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.releaseRecordedRun(runID)
		return foregroundTurn{}, api.NewError(api.ErrorClosed, "start_run", "closed")
	}
	// Install the projection before exposing Running or starting preparation.
	r.runs.PrepareRun(runID, submission.input.Source, submission.sessionID)
	executionCtx := ctx
	if detached, _ := ctx.Value(detachedRunKey{}).(bool); detached {
		executionCtx = context.WithoutCancel(ctx)
	}
	runCtx, cancel := context.WithCancel(core.WithRunSource(executionCtx, submission.input.Source))
	execution := &runExecution{
		ctx: runCtx, cancel: cancel, lease: runcontrol.NewLease(),
		settled: make(chan struct{}), cancelPublished: make(chan struct{}), done: make(chan struct{}),
		scope: scope, admissionContext: executionCtx,
		selectsSession: scope != nil || selectsSession(slash.Split(submission.input.Text)),
	}
	turn := foregroundTurn{id: runID, status: core.RunRunning, execution: execution}
	r.turn = turn
	r.mu.Unlock()

	// Transfer the reservation by value. The deferred rollback above now
	// owns nothing and cannot race the executor's cleanup.
	go r.run(turn, *submission)
	submission.release = nil
	return turn, nil
}

// Only an automatic turn can retry writer contention before publishing
// a run. Its role must still match after the writer refreshes the session.
func (r *Runtime) admitAutomatic(ctx context.Context, submission *runSubmission, claim func() error) (context.Context, error) {
	operation := "coordinator"
	if claim == nil {
		operation = "continue_goal"
	}
	ctx, err := submission.begin(ctx)
	switch {
	case errors.Is(err, protocol.ErrSessionWriteBusy), errors.Is(err, filelock.ErrWorkspaceBusy):
		return ctx, api.NewError(api.ErrorBusy, operation, err.Error())
	case errors.Is(err, protocol.ErrSessionWriteConflict) && r.services.Sessions.ResumeSession != nil:
		if err := r.services.Sessions.ResumeSession(submission.sessionID); err != nil {
			return ctx, err
		}
		return ctx, api.NewError(api.ErrorConflict, operation, "session was refreshed")
	case err != nil:
		return ctx, err
	case protocol.TaskRoleFromContext(ctx) != r.currentTaskRole():
		return ctx, api.NewError(api.ErrorConflict, operation, protocol.ErrTaskRoleChanged.Error())
	}
	if claim != nil {
		if err := claim(); err != nil {
			return ctx, api.NewError(api.ErrorBusy, "coordinator_claim", err.Error())
		}
	}
	return ctx, nil
}

func (r *Runtime) SteerRun(ctx context.Context, runID core.RunID, input core.Input) error {
	return r.steerRun(ctx, runID, nil, input)
}

// SteerRunIfCurrent binds an interactive draft to the session on screen and
// captures its active run before releasing the session selection lock.
func (r *Runtime) SteerRunIfCurrent(ctx context.Context, sessionID string, input core.Input) error {
	return r.steerRun(ctx, "", &sessionID, input)
}

func (r *Runtime) steerRun(ctx context.Context, runID core.RunID, expected *string, input core.Input) error {
	target, err := r.routeSteer(ctx, runID, expected, input)
	if err != nil || target == "" {
		return err
	}
	return r.deliverSteer(ctx, target, input)
}

// Select a concrete turn while admission is gated. Super Agent inbox input
// is handled here and has no remaining steering target.
func (r *Runtime) routeSteer(ctx context.Context, runID core.RunID, expected *string, input core.Input) (core.RunID, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Only a named run can wait for another admission without changing targets.
	if runID != "" {
		if err := r.mutationMu.LockContext(ctx); err != nil {
			return "", err
		}
	} else if !r.mutationMu.TryLock() {
		return "", api.NewError(api.ErrorBusy, "steer_run", "runtime operation in progress")
	}
	defer r.mutationMu.Unlock()
	if err := r.checkDisplayedSession(expected, "steer_run"); err != nil {
		return "", err
	}
	inbox := r.superAgent() && !r.IsSlashCommand(input.Text)
	if runID == "" && (!inbox || expected != nil) {
		r.mu.Lock()
		turn := r.turn
		closed := r.closed
		r.mu.Unlock()
		if closed {
			return "", api.NewError(api.ErrorClosed, "steer_run", "closed")
		}
		if !turn.active() {
			return "", api.NewError(api.ErrorNotFound, "steer_run", "no active run")
		}
		runID = turn.id
	}
	if inbox {
		_, err := r.startRunLocked(ctx, input, nil, runID, nil)
		return "", err
	}
	return runID, nil
}

// Host capability checks and attachment I/O can outlive the selected turn.
func (r *Runtime) deliverSteer(ctx context.Context, runID core.RunID, input core.Input) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(input.Images) > MaxImageAttachments {
		return api.NewError(api.ErrorInvalidInput, "steer_run", "too many image attachments")
	}
	if len(input.Images) > 0 && !r.ImageAttachmentsEnabled() {
		return api.NewError(api.ErrorUnsupported, "steer_run", "image attachments require a configured image understanding model")
	}
	r.mu.Lock()
	turn, closed := r.turn, r.closed
	r.mu.Unlock()
	switch {
	case closed:
		return api.NewError(api.ErrorClosed, "steer_run", "closed")
	case turn.id == "":
		return api.NewError(api.ErrorNotFound, "steer_run", "no active run")
	case runID != turn.id:
		return api.NewError(api.ErrorConflict, "steer_run", fmt.Sprintf("run %s is not active; current run is %s", runID, turn.id))
	case turn.status != core.RunRunning:
		return api.NewError(api.ErrorConflict, "steer_run", fmt.Sprintf("run is %s", turn.status))
	}
	steer := r.services.Commands.Steer
	steerImages := r.services.Commands.SteerImages
	lease := turn.execution.lease
	runCtx := turn.execution.ctx
	if steer == nil {
		return api.NewError(api.ErrorUnsupported, "steer_run", "runner does not support steering")
	}
	steerCtx, cancelSteer := context.WithCancel(ctx)
	stopRunCancel := context.AfterFunc(runCtx, cancelSteer)
	defer func() {
		stopRunCancel()
		cancelSteer()
	}()
	var steerErr error
	if !lease.Guard(func() {
		// Steered attachments are delivered through image_understand.
		steerCtx = protocol.WithExecutionIdentity(steerCtx, protocol.ExecutionIdentity{RunID: string(runID)})
		input, finish, err := r.stageImageAttachments(steerCtx, input)
		defer finish(false)
		if err != nil {
			steerErr = err
			return
		}
		message := protocol.InputWithImageAttachments(input.Text, input.Images, false)
		if len(input.Images) > 0 && steerImages != nil {
			steerErr = steerImages(steerCtx, message, input.Images)
		} else {
			steerErr = steer(steerCtx, message)
		}
		if steerErr == nil {
			finish(true)
			r.publishAcceptedInput(steerCtx, runID, input, true)
		}
	}) {
		return api.NewError(api.ErrorConflict, "steer_run", fmt.Sprintf("run %s is no longer active", runID))
	}
	return steerErr
}

func (r *Runtime) CancelRun(ctx context.Context, runID core.RunID) error {
	_, err := r.CancelRunWithResult(ctx, runID)
	return err
}

func (r *Runtime) DecideApproval(ctx context.Context, approvalID string, decision core.ApprovalDecision) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.ensureOpen(); err != nil {
		return err
	}
	return r.approvals.Decide(approvalID, decision)
}

func (r *Runtime) AnswerQuestion(ctx context.Context, questionID string, reply protocol.QuestionReply) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.ensureOpen(); err != nil {
		return err
	}
	return r.questions.Answer(questionID, reply)
}

// Close stops the active run and releases all runtime-owned resources. It must
// be called by the application lifecycle, not synchronously from Runner or
// command callbacks.
func (r *Runtime) Close() error {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.closed = true
		cancelMutation := r.cancelMutation
		claimed := r.turn.claimTerminal(core.RunCancelled)
		turn := r.turn
		r.mu.Unlock()
		if cancelMutation != nil {
			cancelMutation()
		}
		if begin := r.services.Lifecycle.BeginShutdown; begin != nil {
			begin()
		}
		if claimed {
			turn.execution.stop()
		}
		// A scoped menu can hold the admission gate while it waits for this
		// run. The scheduler can be waiting for that same gate. Let both
		// controllers settle before joining either at the admission barrier.
		backgroundDone := make(chan struct{})
		go func() {
			r.background.Close()
			close(backgroundDone)
		}()
		if claimed {
			r.approvals.Close()
			r.questions.Close()
			r.publishCancellation(turn, "runtime closed")
		}
		if turn.execution != nil {
			<-turn.execution.done
		}
		if !claimed {
			r.approvals.Close()
			r.questions.Close()
		}
		<-backgroundDone

		// Once closed, later callers cannot start a mutation. Drain earlier
		// callers before invoking host shutdown hooks that can reenter us.
		r.mutationMu.Lock()
		r.mu.Lock()
		clear(r.sessionDrafts)
		r.mu.Unlock()
		r.mutationMu.Unlock()

		var connectorErr, hostErr, recordingErr error
		if r.connectors != nil {
			connectorErr = r.connectors.Close()
		}
		if closeHost := r.services.Lifecycle.Close; closeHost != nil {
			hostErr = closeHost()
		}

		// Wait for recorder setup and outstanding journal reads. Shutdown
		// hooks above are allowed to replay the final events.
		r.recordingMu.Lock()
		defer r.recordingMu.Unlock()
		if r.events != nil {
			r.events.Close()
		}
		if r.recorder != nil {
			recordingErr = r.recorder.Close()
		}
		r.closeErr = errors.Join(connectorErr, hostErr, protocol.MarkEvidenceIncomplete(recordingErr))
	})
	return r.closeErr
}
