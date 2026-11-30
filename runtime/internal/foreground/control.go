package foreground

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"nekocode/mode"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
	"nekocode/util/filelock"
)

const redactedSecret = "[redacted]"

// RedactInputText masks connector credentials before persistence or display.
func RedactInputText(input string) string {
	fields := strings.Fields(strings.TrimSpace(input))
	if len(fields) >= 3 &&
		strings.EqualFold(strings.TrimPrefix(fields[0], "/"), "plugin") &&
		strings.EqualFold(fields[1], "install") {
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
	if len(fields) < 4 || !strings.EqualFold(strings.TrimPrefix(fields[0], "/"), "connect") {
		return input
	}
	switch {
	case strings.EqualFold(fields[2], "token"):
		return strings.Join(append(fields[:3], redactedSecret), " ")
	case strings.EqualFold(fields[2], "add"):
		keep := 3
		if len(fields) >= 5 {
			keep = 4
		}
		return strings.Join(append(fields[:keep], redactedSecret), " ")
	default:
		return input
	}
}

type detachedRunKey struct{}

// WithDetachedRun keeps StartRun admission bound to ctx, but gives an accepted
// run its own cancellation lifetime. The runtime still cancels it on abort or
// shutdown. Ordinary StartRun callers retain their existing cancellation semantics.
func WithDetachedRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, detachedRunKey{}, true)
}

func (r *Runtime) StartRun(ctx context.Context, input core.Input) (core.RunID, error) {
	return r.startCurrentRun(ctx, input, nil, nil)
}

// StartRunIfCurrent admits a queued message only in the session that owns it.
func (r *Runtime) StartRunIfCurrent(ctx context.Context, sessionID string, input core.Input) (core.RunID, error) {
	return r.startCurrentRun(ctx, input, func() error { return r.checkQueuedSessionLocked(sessionID) }, nil)
}

// StartConnectorRun binds an incoming message to its receiving session while
// preserving normal Super Agent inbox admission during an active turn.
func (r *Runtime) StartConnectorRun(ctx context.Context, sessionID string, input core.Input) (core.RunID, error) {
	return r.startCurrentRun(ctx, input, func() error { return r.checkDisplayedSession(&sessionID, "connector_input") }, nil)
}

func (r *Runtime) startCurrentRun(ctx context.Context, input core.Input, checkSession, claim func() error) (core.RunID, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := r.mutationMu.LockContext(ctx); err != nil {
		return "", err
	}
	defer r.mutationMu.Unlock()
	if checkSession != nil {
		if err := checkSession(); err != nil {
			return "", err
		}
	}
	return r.startRunLocked(ctx, input, nil, "", claim)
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
	out, status := r.ExecuteLocalCommand(ctx, input)
	return out, status, nil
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

// startRunLocked preserves normal admission while the caller holds mutationMu.
func (r *Runtime) startRunLocked(ctx context.Context, input core.Input, finishSession func() (bool, error), steerTarget core.RunID, claim func() error) (core.RunID, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(input.Text) == "" {
		return "", api.NewError(api.ErrorInvalidInput, "start_run", "empty input")
	}
	if len(input.Images) > MaxImageAttachments {
		return "", api.NewError(api.ErrorInvalidInput, "start_run", "too many image attachments")
	}
	if ctx.Value(sessionRunKey{}) != nil && r.services.Modes.Current != nil && !sessionModeRecoveryCommand(input.Text) {
		if err := validateSessionRunMode(ctx, r.services.Modes.Current()); err != nil {
			return "", err
		}
	}
	if sessionID, ok := ctx.Value(coordination.DemandSessionKey{}).(string); ok {
		if sessionID != r.CurrentSessionID() || r.services.Modes.Current == nil || r.services.Modes.Current() != mode.SuperAgent {
			return "", api.NewError(api.ErrorConflict, "submit_background_demand", "session or mode changed; keep the draft and retry")
		}
	}
	if len(input.Images) > 0 && !r.ImageAttachmentsEnabled() {
		return "", api.NewError(api.ErrorUnsupported, "start_run", "image attachments require a configured image understanding model")
	}
	sessionID := r.CurrentSessionID()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return "", api.NewError(api.ErrorClosed, "start_run", "closed")
	}
	if r.mutating {
		r.mu.Unlock()
		return "", api.NewError(api.ErrorBusy, "start_run", "runtime capability mutation in progress")
	}
	if r.sessionRestoreFailed {
		r.mu.Unlock()
		return "", api.NewError(api.ErrorConflict, "start_run", "previous session restoration failed")
	}
	if steerTarget != "" && (steerTarget != r.turn.id ||
		!r.turn.active()) {
		r.mu.Unlock()
		return "", api.NewError(api.ErrorConflict, "steer_run", fmt.Sprintf("run %s is no longer active", steerTarget))
	}
	if r.turn.status != core.RunIdle {
		runID := r.turn.id
		status := r.turn.status
		r.mu.Unlock()
		if r.services.Modes.Current != nil && r.services.Modes.Current() == mode.SuperAgent && !protocol.CoordinationFromContext(ctx).Notification && ctx.Value(coordination.QueuedRunKey{}) == nil {
			return r.background.QueueInput(ctx, input)
		}
		return runID, api.NewError(api.ErrorBusy, "start_run", fmt.Sprintf("run %s is %s", runID, status))
	}
	workspaceTurn := r.services.Modes.Current != nil && r.services.Modes.Current() == mode.Standard && !protocol.IsSlashCommandInput(input.Text)
	if workspaceTurn {
		if r.background.HasWorkspaceWriter() {
			r.mu.Unlock()
			return "", api.NewError(api.ErrorBusy, "start_run", "shared workspace writer is active; use Plan/Super Agent or wait for it to finish")
		}
	}
	r.nextRun++
	runID := core.RunID(fmt.Sprintf("run_%d_%s", r.nextRun, uuid.NewString()))
	if queued, ok := ctx.Value(coordination.QueuedRunKey{}).(core.RunID); ok {
		runID = queued
	}
	r.mu.Unlock()
	var workspaceLease *filelock.WorkspaceLease
	if workspaceTurn {
		var err error
		workspaceLease, err = r.background.WorkspaceLease(ctx, sessionID, "")
		if errors.Is(err, filelock.ErrWorkspaceBusy) {
			return "", api.NewError(api.ErrorBusy, "start_run", err.Error())
		}
		if err != nil {
			return "", err
		}
		defer func() {
			if workspaceLease != nil {
				workspaceLease.Close()
			}
		}()
	}
	// Automatic turns can retry an occupied writer only before publishing a
	// run. Their executor inherits this reservation for the entire turn.
	var reserved func()
	if claim != nil || protocol.IsGoalContinuation(ctx) {
		operation := "coordinator"
		if claim == nil {
			operation = "continue_goal"
		}
		if writer, ok := r.runner.(submissionWriter); ok {
			admitted, release, err := writer.BeginSubmission(workspaceLease.Context(ctx), input.Text)
			if errors.Is(err, protocol.ErrSessionWriteBusy) || errors.Is(err, filelock.ErrWorkspaceBusy) {
				return "", api.NewError(api.ErrorBusy, operation, err.Error())
			}
			if errors.Is(err, protocol.ErrSessionWriteConflict) && r.services.Sessions.ResumeSession != nil {
				if err = r.services.Sessions.ResumeSession(sessionID); err != nil {
					return "", err
				}
				// Recheck the refreshed goal, mode and role on the next admission.
				return "", api.NewError(api.ErrorConflict, operation, "session was refreshed")
			}
			if err != nil {
				return "", err
			}
			ctx, reserved = admitted, release
			defer func() {
				if reserved != nil {
					reserved()
				}
			}()
		}
		if expected := protocol.TaskRoleFromContext(ctx); expected != r.currentTaskRole() {
			return "", api.NewError(api.ErrorConflict, operation, protocol.ErrTaskRoleChanged.Error())
		}
	}
	if claim != nil {
		if err := claim(); err != nil {
			return "", api.NewError(api.ErrorBusy, "coordinator_claim", err.Error())
		}
	}
	// Registration precedes Running: steering must not publish into the
	// previous run's recording destination while this run is starting.
	if err := r.beginRecordedRun(runID); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		r.releaseRecordedRun(runID)
		return "", err
	}
	// Allocate the first TUI session only after admission can commit. A busy
	// workspace or a recording failure must leave the displayed draft retryable.
	if input.Source.Kind == "tui" && sessionID == "" && r.services.Sessions.EnsureSessionIdentity != nil {
		sessionID = r.services.Sessions.EnsureSessionIdentity()
		r.bindRecordedRun(runID)
	}
	r.invalidateContext()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.releaseRecordedRun(runID)
		return "", api.NewError(api.ErrorClosed, "start_run", "closed")
	}
	// Install the projection before exposing Running or starting preparation.
	r.runs.PrepareRun(runID, input.Source, sessionID)
	executionCtx := ctx
	if detached, _ := ctx.Value(detachedRunKey{}).(bool); detached {
		executionCtx = context.WithoutCancel(ctx)
	}
	runCtx, cancel := context.WithCancel(core.WithRunSource(executionCtx, input.Source))
	execution := &runExecution{
		ctx: runCtx, cancel: cancel, lease: runcontrol.NewLease(),
		settled: make(chan struct{}), cancelPublished: make(chan struct{}), done: make(chan struct{}),
		workspaceLease: workspaceLease, releaseWriter: reserved,
		finishSession: finishSession, admissionContext: executionCtx,
		selectsSession: finishSession != nil || (protocol.IsSlashCommandInput(input.Text) && selectsSession(strings.Fields(input.Text))),
	}
	workspaceLease, reserved = nil, nil
	turn := foregroundTurn{id: runID, status: core.RunRunning, execution: execution}
	r.turn = turn
	r.mu.Unlock()

	go r.run(turn, input, sessionID)
	return runID, nil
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
	if err := ctx.Err(); err != nil {
		return err
	}
	if !r.mutationMu.TryLock() {
		return api.NewError(api.ErrorBusy, "steer_run", "runtime operation in progress")
	}
	if expected != nil {
		if err := r.checkDisplayedSession(expected, "steer_run"); err != nil {
			r.mutationMu.Unlock()
			return err
		}
		r.mu.Lock()
		runID = r.turn.id
		active := r.turn.active()
		r.mu.Unlock()
		if !active {
			r.mutationMu.Unlock()
			return api.NewError(api.ErrorNotFound, "steer_run", "no active run")
		}
	}
	super := r.services.Modes.Current != nil && r.services.Modes.Current() == mode.SuperAgent
	if super && !protocol.IsSlashCommandInput(input.Text) {
		defer r.mutationMu.Unlock()
		_, err := r.startRunLocked(ctx, input, nil, runID, nil)
		return err
	}
	r.mutationMu.Unlock()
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
	if r.closed {
		r.mu.Unlock()
		return api.NewError(api.ErrorClosed, "steer_run", "closed")
	}
	if runID == "" {
		runID = r.turn.id
	}
	if runID == "" || r.turn.id == "" {
		r.mu.Unlock()
		return api.NewError(api.ErrorNotFound, "steer_run", "no active run")
	}
	if runID != r.turn.id {
		currentRun := r.turn.id
		r.mu.Unlock()
		return api.NewError(api.ErrorConflict, "steer_run", fmt.Sprintf("run %s is not active; current run is %s", runID, currentRun))
	}
	if r.turn.status != core.RunRunning {
		status := r.turn.status
		r.mu.Unlock()
		return api.NewError(api.ErrorConflict, "steer_run", fmt.Sprintf("run is %s", status))
	}
	steer := r.services.Commands.Steer
	steerImages := r.services.Commands.SteerImages
	lease := r.turn.execution.lease
	runCtx := r.turn.execution.ctx
	r.mu.Unlock()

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
		input.Images = protocol.ValidImageAttachments(input.Text, input.Images)
		adopted, finish, err := r.stageImageAttachments(steerCtx, input)
		if err != nil {
			finish(false)
			steerErr = err
			return
		}
		input = adopted
		message := protocol.InputWithImageAttachments(input.Text, input.Images, false)
		if len(input.Images) > 0 && steerImages != nil {
			steerErr = steerImages(steerCtx, message, input.Images)
		} else {
			steerErr = steer(steerCtx, message)
		}
		finish(steerErr == nil)
		if steerErr == nil {
			r.events.Publish(core.Event{
				RunID:  runID,
				Type:   core.EventInputAccepted,
				Source: input.Source,
				Payload: core.MessagePayload{
					Steering: true,
					Role:     "user",
					Content:  RedactInputText(input.Text),
					Source:   input.Source,
					Sender:   input.Sender,
					Images:   protocol.ValidImageAttachments(input.Text, input.Images),
				},
			})
		}
	}) {
		return api.NewError(api.ErrorConflict, "steer_run", fmt.Sprintf("run %s is no longer active", runID))
	}
	if steerErr != nil {
		return steerErr
	}
	return nil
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
		var errs []error
		r.mu.Lock()
		r.closed = true
		claimed := r.turn.claimTerminal(core.RunCancelled)
		turn := r.turn
		r.mu.Unlock()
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

		// Admission is closed. Drain any earlier mutation or recorder setup
		// before releasing the application resources they use.
		r.mutationMu.Lock()
		defer r.mutationMu.Unlock()
		r.recordingMu.Lock()
		defer r.recordingMu.Unlock()
		r.mu.Lock()
		clear(r.sessionDrafts)
		r.mu.Unlock()
		if r.connectors != nil {
			if err := r.connectors.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if r.services.Lifecycle.Close != nil {
			if err := r.services.Lifecycle.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if r.events != nil {
			r.events.Close()
		}
		if r.recorder != nil {
			if err := r.recorder.Close(); err != nil {
				errs = append(errs, protocol.MarkEvidenceIncomplete(err))
			}
		}
		r.closeErr = errors.Join(errs...)
	})
	return r.closeErr
}
