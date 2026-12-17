package foreground

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/mode"
	"nekocode/internal/filelock"
	"nekocode/internal/slash"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
	"nekocode/runtime/internal/runhost"
	"nekocode/runtime/internal/scheduler"
)

type submissionWriter interface {
	BeginSubmission(context.Context, string) (context.Context, func(), error)
}

// Automatic turns acquire the writer before they can claim work. For an
// interactive turn the run goroutine does it after resolving local commands.
// A successful writer can have nothing to release.
type runSubmission struct {
	input     core.Input
	sessionID string
	pending   submissionWriter
	release   func()
}

func (s *runSubmission) begin(ctx context.Context) (context.Context, error) {
	if s.pending == nil {
		return ctx, nil
	}
	admitted, release, err := s.pending.BeginSubmission(ctx, s.input.Text)
	if err != nil {
		return ctx, err
	}
	s.pending, s.release = nil, release
	return admitted, nil
}

func (s *runSubmission) close() {
	if release := s.release; release != nil {
		s.release = nil
		release()
	}
}

// Once a run has an ID it owns any one-shot downloads. The accepted
// attachments are already handled by staging. Drafts stay with the caller.
func (s *runSubmission) releaseDownloads(accepted bool) {
	for _, img := range s.input.Images {
		if img.DiscardOnReject && img.Release != nil && (!accepted || !img.BoundTo(s.input.Text)) {
			img.Release()
		}
	}
}

func (r *Runtime) newRunHost(id core.RunID, lease *runcontrol.Lease, images []core.ImageAttachment) *runhost.Host {
	return runhost.New(&runhost.Services{
		Events: r.events, Approvals: r.approvals, Questions: r.questions,
		Step: r.publishStep, BeginWaiting: r.beginWaiting, Resume: r.resumeRun,
		Tasks: r.background, CurrentSessionID: r.CurrentSessionID, SuperAgent: r.superAgent,
	}, id, lease, images)
}

// A terminal event can immediately trigger another submission. Return the
// writer and settle the input first, including on errors and panics.
func (r *Runtime) run(turn foregroundTurn, submission runSubmission) {
	var next func()
	defer func() {
		r.contextView.invalidate()
		if recovered := recover(); recovered != nil {
			r.finishRun(turn.id, "", fmt.Errorf("runtime: run %s panicked: %v", turn.id, recovered))
		}
		close(turn.execution.settled)
		if r.endRun(turn) == core.RunDone && next != nil {
			next()
		}
	}()

	output, next, err := r.executeTurn(turn, &submission)
	turn.execution.roleChanged = errors.Is(err, protocol.ErrTaskRoleChanged)
	r.finishRun(turn.id, output, err)
}

// A successful agent response may request a continuation. Only the turn that
// wins terminal publication can run it after the foreground slot is free.
func (r *Runtime) executeTurn(turn foregroundTurn, submission *runSubmission) (string, func(), error) {
	sessionID, input := submission.sessionID, submission.input
	runID, execution := turn.id, turn.execution
	lease := execution.lease
	ctx := protocol.WithExecutionIdentity(execution.ctx, protocol.ExecutionIdentity{RunID: string(runID)})
	goalHost, supportsGoal := r.runner.(interface{ PendingGoalRun(string) bool })
	interactiveGoal := supportsGoal && execution.scope == nil && input.ScheduleGoalContinuations && !protocol.CoordinationFromContext(ctx).Notification
	if interactiveGoal {
		ctx = protocol.WithGoalScheduling(ctx)
	}

	accepted := false
	defer func() { submission.releaseDownloads(accepted) }()
	defer submission.close()
	args, connectorCommand := r.connectors.Command(input.Text)
	if !connectorCommand {
		var err error
		ctx, err = submission.begin(ctx)
		if err != nil {
			return "", nil, err
		}
	}

	// Copy downloads outside the admission lock before any consumer sees them.
	input, finishAttachments, attachmentErr := r.stageImageAttachments(ctx, input)
	defer finishAttachments(false)
	if attachmentErr != nil {
		return "", nil, attachmentErr
	}
	host := r.newRunHost(runID, lease, input.Images)
	continuation := protocol.IsGoalContinuation(ctx)
	source := input.Source
	if continuation {
		source = core.SourceRef{Kind: "goal_continuation"}
	} else if source.Kind == "" {
		source = core.SourceRef{Kind: "runtime"}
	}
	if !lease.Guard(func() {
		r.events.Publish(core.Event{RunID: runID, SessionID: sessionID, Type: core.EventRunStarted, Source: source})
	}) {
		return "", nil, context.Canceled
	}
	if connectorCommand {
		response, err := r.connectors.Execute(ctx, args)
		if err != nil {
			response = err.Error()
		}
		runhost.System(host, response, core.SourceRef{Kind: "runtime"})
		return "", nil, err
	}

	agentInput := input.Text
	if !continuation {
		var proceed bool
		var err error
		agentInput, proceed, err = r.handleBotCommand(ctx, input.Text, host)
		if !proceed {
			return "", nil, err
		}
	}
	ctx, releaseMode, err := r.resolveRunMode(ctx, input.Text, execution.scope)
	if releaseMode != nil {
		defer releaseMode()
	}
	if err != nil {
		return "", nil, err
	}
	if !lease.Guard(func() {
		// A turn supersedes the waiting foreground goal when it is accepted
		// in that session. A scoped run may temporarily select another session.
		if execution.scope == nil || sessionID == execution.scope.foreground {
			r.mu.Lock()
			r.goalTurn = runID
			r.mu.Unlock()
		}
		if !continuation {
			r.publishAcceptedInput(ctx, runID, input, false)
			accepted = true
			finishAttachments(true)
		}
	}) {
		return "", nil, context.Canceled
	}

	execution.withMetrics = true
	defer r.startMetricsUpdates(runID, lease)()
	agentInput += input.ModelPromptSuffix
	agentInput = protocol.InputWithImageAttachments(agentInput, input.Images, r.VisionEnabled())
	if modelbudget.FromContext(ctx) != nil {
		ctx = modelbudget.WithHandoffSettlement(ctx, r.background.ReleaseIdleHandoffs)
	}
	result, err := r.runner.Run(ctx, agentInput, host)
	if interactiveGoal && err == nil && ctx.Err() == nil && goalHost.PendingGoalRun(string(runID)) {
		// Capture the role and any newly allocated session while we own the writer.
		role := r.currentTaskRole()
		if sessionID == "" {
			sessionID = r.CurrentSessionID()
		}
		source := input.Source
		return result, func() {
			r.continueGoal(execution.admissionContext, runID, sessionID, source, role, goalHost.PendingGoalRun)
		}, nil
	}
	return result, nil, err
}

// resolveRunMode runs only after commands have had a chance to change the mode.
// The caller holds a Super Agent reservation through the agent turn.
func (r *Runtime) resolveRunMode(ctx context.Context, text string, scope *scopedSession) (context.Context, func(), error) {
	modes := r.services.Modes
	if modes.Resolve == nil {
		// A restored selection still needs its execution policy.
		if modes.Current != nil {
			if id := modes.Current(); id != "" && id != mode.Standard {
				return ctx, nil, api.NewError(api.ErrorUnsupported, "start_run", fmt.Sprintf("interaction mode %q requires Modes.Resolve", id))
			}
		}
		return ctx, nil, nil
	}
	snapshot, err := modes.Resolve(text)
	if err != nil {
		return ctx, nil, err
	}
	if err := scope.validateMode(snapshot.ID); err != nil {
		return ctx, nil, err
	}
	ctx = mode.WithSnapshot(ctx, snapshot)
	if snapshot.ID != mode.SuperAgent {
		return ctx, nil, nil
	}
	if !r.superAgent() {
		return ctx, nil, api.NewError(api.ErrorUnsupported, "start_run", "Super Agent execution requires Modes.Current to select Super Agent")
	}
	release, err := r.background.Acquire(r.CurrentSessionID())
	if errors.Is(err, filelock.ErrSessionActive) {
		err = nil
	}
	return ctx, release, err
}

// publishAcceptedInput records only inputs that continue to the agent. Runtime
// and bot commands are control-plane operations: their system response is
// visible, but the command text is not projected as a conversation message.
func (r *Runtime) publishAcceptedInput(ctx context.Context, runID core.RunID, input core.Input, steering bool) {
	msg := core.MessagePayload{
		Role: "user", Steering: steering, Content: RedactInputText(input.Text),
		Source: input.Source, Sender: input.Sender, Images: input.Images,
	}
	if !steering {
		msg.InteractionMode, _ = mode.FromContext(ctx)
		if protocol.CoordinationFromContext(ctx).Notification {
			msg.Content = "后台任务已返回结果，正在验收。"
		}
	}
	r.events.Publish(core.Event{RunID: runID, Type: core.EventInputAccepted, Source: input.Source, Payload: msg})
}

// IsSlashCommand checks connector and host commands without executing a command or opening a picker.
func (r *Runtime) IsSlashCommand(input string) bool {
	_, connector := r.connectors.Command(input)
	return connector || isBotCommand(r.services.Commands, input)
}

func isBotCommand(commands api.CommandsServices, input string) bool {
	if !protocol.IsSlashCommandInput(input) {
		return false
	}
	if commands.IsSlashCommand != nil {
		return commands.IsSlashCommand(input)
	}
	// Custom command handlers without a lookup keep their existing control
	// admission rules, including hidden commands that a menu cannot list.
	return commands.ExecuteCommand != nil
}

func (r *Runtime) handleBotCommand(ctx context.Context, input string, host *runhost.Host) (string, bool, error) {
	if isBotCommand(r.services.Commands, input) {
		policy := slash.PolicyFor(slash.Split(input))
		var busy bool
		switch policy.Background {
		case slash.CheckGoal:
			if protocol.IsGoalPauseCommand(input) {
				break
			}
			var err error
			busy, err = r.background.GoalBusy(r.CurrentSessionID())
			if err != nil {
				return "", false, err
			}
		case slash.RequireIdle:
			busy = r.background.Busy()
		}
		if busy {
			return "", false, fmt.Errorf("background tasks are active; finish or cancel them before control commands")
		}
	}
	if r.services.Commands.ExecuteCommand == nil {
		return input, true, nil
	}
	sessionID := r.selectedSessionID()
	current := r.services.Modes.Current
	var previousMode mode.ID
	if current != nil {
		previousMode = current()
	}
	result, err := r.services.Commands.ExecuteCommand(ctx, input, host)
	if current != nil {
		if id := current(); id != previousMode {
			r.events.Publish(interactionModeEvent(id))
		}
	}
	if err != nil {
		return "", false, err
	}
	if result.Output != "" {
		runhost.System(host, result.Output, core.SourceRef{Kind: "bot"})
	}
	if r.services.Sessions.CurrentSessionID != nil {
		nextSessionID := r.services.Sessions.CurrentSessionID()
		// Only announce a real switch to another non-empty session (e.g.
		// /sessions <id>). Commands like /model leave the session empty via
		// saveSession's no-message cleanup; announcing that would wipe the
		// command's own system output from the UI.
		if nextSessionID != "" && nextSessionID != sessionID {
			r.mu.Lock()
			delete(r.sessionDrafts, nextSessionID)
			r.mu.Unlock()
			runhost.SessionChanged(host, nextSessionID)
		}
	}
	switch result.Action {
	case api.CommandIgnored:
		return input, true, nil
	case api.CommandContinue:
		if strings.TrimSpace(result.AgentInput) != "" {
			return result.AgentInput, true, nil
		}
		return input, true, nil
	default:
		return "", false, nil
	}
}

func (r *Runtime) publishStep(runID core.RunID, step protocol.StepEvent) {
	r.publishStepForSession(runID, step, r.CurrentSessionID())
}

func (r *Runtime) publishTaskStep(recordingID core.RunID, step protocol.StepEvent, sessionID string) {
	event, _ := runhost.StepEvent(core.TaskRunID(step.SubAgentID), step, sessionID)
	if event.Type != "" {
		event.SessionID = sessionID
		r.events.PublishTaskStep(event, recordingID)
	}
}

func (r *Runtime) publishStepForSession(runID core.RunID, step protocol.StepEvent, sessionID string) {
	event, refresh := runhost.StepEvent(runID, step, sessionID)
	if event.Type == "" {
		return
	}
	if step.SubAgentID != "" {
		event.SessionID = sessionID
	}
	r.events.Publish(event)
	if refresh && !runID.IsBackground() {
		r.publishMetrics(runID)
	}
}

// Recheck identity and goal state inside normal admission. A competing user
// action wins the mutation gate; it can resume the persisted goal later.
func (r *Runtime) continueGoal(ctx context.Context, previous core.RunID, sessionID string, source core.SourceRef, role protocol.TaskRoleScope, pending func(string) bool) {
	delay := scheduler.RetryMin
	for {
		err := func() error {
			r.mutationMu.Lock()
			defer r.mutationMu.Unlock()
			r.mu.Lock()
			sameTurn := !r.closed && r.goalTurn == previous
			idle := r.turn.status == core.RunIdle
			r.mu.Unlock()
			if !sameTurn || ctx.Err() != nil {
				return nil
			}
			// Scoped runs restore the selected session and role before going idle.
			if !idle {
				return api.NewError(api.ErrorBusy, "continue_goal", "another operation is active")
			}
			if sessionID != r.CurrentSessionID() || role != r.currentTaskRole() || (r.services.Modes.Current != nil && r.services.Modes.Current() != mode.Standard) || !pending(string(previous)) {
				return nil
			}
			busy, err := r.background.GoalBusy(sessionID)
			if err != nil {
				return err
			}
			if busy {
				return api.NewError(api.ErrorBusy, "continue_goal", "another operation is active")
			}
			goalCtx := protocol.WithTaskRole(protocol.WithGoalContinuation(ctx), role)
			_, err = r.startRunLocked(goalCtx, core.Input{Text: "Continue the active session goal from the last verified result.", Source: source, ScheduleGoalContinuations: true}, nil, "", nil)
			return err
		}()
		if err == nil {
			return
		}
		var problem *api.ProtocolError
		retry := errors.As(err, &problem) && (problem.Code == api.ErrorBusy ||
			problem.Code == api.ErrorConflict && problem.Operation == "continue_goal")
		if !retry || delay == scheduler.RetryMin {
			r.events.Publish(core.Event{SessionID: sessionID, Type: core.EventSystemMessage, Source: core.SourceRef{Kind: "runtime"}, Payload: core.MessagePayload{Role: "system", Content: "Goal continuation deferred: " + err.Error()}})
		}
		if !retry {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-r.background.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, scheduler.RetryMax)
	}
}
