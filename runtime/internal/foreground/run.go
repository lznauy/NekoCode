package foreground

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"nekocode/mode"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
	"nekocode/runtime/internal/runhost"
	"nekocode/runtime/internal/scheduler"
	"nekocode/util/filelock"
	"nekocode/util/modelbudget"
)

type submissionWriter interface {
	BeginSubmission(context.Context, string) (context.Context, func(), error)
}

type runHost struct {
	*runhost.Host
	runtime *Runtime
	lease   *runcontrol.Lease
}

func (r *Runtime) newRunHost(id core.RunID, lease *runcontrol.Lease, images []core.ImageAttachment) runHost {
	services := runhost.Services{Events: r.events, Approvals: r.approvals, Questions: r.questions,
		Step: r.publishStep, BeginWaiting: r.beginWaiting, Resume: r.resumeRun}
	return runHost{Host: runhost.New(&services, id, lease, images), runtime: r, lease: lease}
}

func (r *Runtime) run(turn foregroundTurn, input core.Input, sessionID string) {
	runID, execution := turn.id, turn.execution
	lease := execution.lease
	ctx := execution.ctx
	ctx = protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{RunID: string(runID)})
	stopMetricsUpdates := func() {}
	withMetrics := false
	goalHost, supportsGoal := r.runner.(interface{ PendingGoalRun(string) bool })
	interactiveGoal := supportsGoal && execution.finishSession == nil && input.ScheduleGoalContinuations && !protocol.CoordinationFromContext(ctx).Notification
	var checkGoal bool
	var goalRole protocol.TaskRoleScope
	if interactiveGoal {
		ctx = protocol.WithGoalScheduling(ctx)
	}
	defer func() {
		stopMetricsUpdates()
		r.invalidateContext()
		if recovered := recover(); recovered != nil {
			r.finishRun(runID, "", fmt.Errorf("runtime: run %s panicked: %v", runID, recovered), withMetrics)
		}
		if checkGoal {
			r.mu.Lock()
			checkGoal = r.turn.status == core.RunDone && r.turn.id == runID
			r.mu.Unlock()
		}
		execution.withMetrics = withMetrics
		close(execution.settled)
		r.endRun(turn)
		if checkGoal {
			r.continueGoal(execution.admissionContext, runID, sessionID, input.Source, goalRole, goalHost.PendingGoalRun)
		}
	}()

	// Drafts stay with their caller on rejection. Connectors hand over one-shot
	// downloads as soon as StartRun returns a run ID, before writer admission.
	originalImages := input.Images
	accepted := false
	defer func() {
		if !accepted {
			for _, img := range originalImages {
				if img.DiscardOnReject && img.Release != nil {
					img.Release()
				}
			}
		}
	}()

	releaseWrite := execution.releaseWriter
	releaseWriter := func() {
		if releaseWrite != nil {
			releaseWrite()
			releaseWrite = nil
		}
	}
	defer releaseWriter()
	finish := func(output string, err error, metrics bool) {
		if errors.Is(err, protocol.ErrTaskRoleChanged) {
			if changed, ok := ctx.Value(coordinatorRoleChangeKey{}).(*atomic.Bool); ok {
				changed.Store(true)
			}
		}
		// A terminal event can immediately trigger a submission in another
		// process. Publish it after the committed session is available.
		releaseWriter()
		r.finishRun(runID, output, err, metrics)
	}
	if writer, ok := r.runner.(submissionWriter); ok && releaseWrite == nil && !r.commands.Contains(input.Text) {
		admitted, release, err := writer.BeginSubmission(ctx, input.Text)
		if err != nil {
			finish("", err, false)
			return
		}
		releaseWrite = release
		ctx = admitted
	}

	// Connector-downloaded images move into session attachment storage before
	// anything consumes them. This is file I/O, so it deliberately runs here —
	// in the run goroutine, outside StartRun's mutation lock — rather than
	// blocking capability changes (model/config switches) on large copies.
	input, finishAttachments, attachmentErr := r.stageImageAttachments(ctx, input)
	defer func() {
		if !accepted {
			finishAttachments(false)
		}
	}()
	if attachmentErr != nil {
		finish("", attachmentErr, false)
		return
	}
	host := r.newRunHost(runID, lease, input.Images)
	source := input.Source
	if protocol.IsGoalContinuation(ctx) {
		source = core.SourceRef{Kind: "goal_continuation"}
	} else if source.Kind == "" {
		source = core.SourceRef{Kind: "runtime"}
	}
	if !lease.Guard(func() {
		r.events.Publish(core.Event{RunID: runID, SessionID: sessionID, Type: core.EventRunStarted, Source: source})
	}) {
		return
	}
	if handled, err := r.handleRuntimeCommand(ctx, input, host); handled {
		finish("", err, false)
		return
	}

	agentInput := input.Text
	if !protocol.IsGoalContinuation(ctx) {
		var proceed bool
		var err error
		agentInput, proceed, err = r.handleBotCommand(ctx, runID, input.Text, host)
		if !proceed {
			finish("", err, false)
			return
		}
	}
	if resolve := r.services.Modes.Resolve; resolve != nil {
		snapshot, err := resolve(input.Text)
		if err != nil {
			finish("", err, false)
			return
		}
		if err := validateSessionRunMode(ctx, snapshot.ID); err != nil {
			finish("", err, false)
			return
		}
		ctx = mode.WithSnapshot(ctx, snapshot)
		if snapshot.ID == mode.SuperAgent {
			if !r.superAgent() {
				finish("", api.NewError(api.ErrorUnsupported, "start_run", "Super Agent execution requires Modes.Current to select Super Agent"), false)
				return
			}
			release, err := r.background.Acquire(r.CurrentSessionID())
			if release != nil {
				defer release()
			}
			if err != nil && !errors.Is(err, filelock.ErrSessionActive) {
				finish("", err, false)
				return
			}
		}
	} else if current := r.services.Modes.Current; current != nil {
		// A restored selection also needs its execution policy, even when
		// the host exposes mode selection as read-only.
		if id := current(); id != "" && id != mode.Standard {
			finish("", api.NewError(api.ErrorUnsupported, "start_run", fmt.Sprintf("interaction mode %q requires Modes.Resolve", id)), false)
			return
		}
	}
	if !lease.Guard(func() {
		// A turn supersedes the waiting foreground goal when it is accepted
		// in that session. A scoped run may temporarily select another session.
		if foreground, scoped := ctx.Value(sessionRunKey{}).(string); !scoped || sessionID == foreground {
			r.mu.Lock()
			r.goalTurn = runID
			r.mu.Unlock()
		}
		if !protocol.IsGoalContinuation(ctx) {
			r.publishAcceptedInput(ctx, runID, input)
			accepted = true
			finishAttachments(true)
		}
	}) {
		return
	}

	withMetrics = true
	stopMetricsUpdates = r.startMetricsUpdates(runID, lease)
	agentInput += input.ModelPromptSuffix
	agentInput = protocol.InputWithImageAttachments(agentInput, input.Images, r.VisionEnabled())
	if modelbudget.FromContext(ctx) != nil {
		ctx = modelbudget.WithHandoffSettlement(ctx, r.background.ReleaseIdleHandoffs)
	}
	result, err := r.runner.Run(ctx, agentInput, host)
	checkGoal = interactiveGoal && err == nil && ctx.Err() == nil && goalHost.PendingGoalRun(string(runID))
	if checkGoal {
		goalRole = r.currentTaskRole()
	}
	if checkGoal && sessionID == "" {
		// The first goal command may create the session after run admission.
		// Capture its identity while this run still owns the foreground.
		sessionID = r.CurrentSessionID()
	}
	finish(result, err, true)
}

// publishAcceptedInput records only inputs that continue to the agent. Runtime
// and bot commands are control-plane operations: their system response is
// visible, but the command text is not projected as a conversation message.
func (r *Runtime) publishAcceptedInput(ctx context.Context, runID core.RunID, input core.Input) {
	snapshot, _ := mode.FromContext(ctx)
	r.events.Publish(core.Event{
		RunID: runID, Type: core.EventInputAccepted, Source: input.Source,
		Payload: core.MessagePayload{
			InteractionMode: snapshot,
			Role:            "user", Content: acceptedInputContent(ctx, input.Text),
			Source: input.Source, Sender: input.Sender,
			Images: protocol.ValidImageAttachments(input.Text, input.Images),
		},
	})
}

// IsSlashCommand checks both registries without executing a command or opening a picker.
func (r *Runtime) IsSlashCommand(input string) bool {
	if !protocol.IsSlashCommandInput(input) {
		return false
	}
	if r.commands.Contains(input) {
		return true
	}
	if lookup := r.services.Commands.IsSlashCommand; lookup != nil {
		return lookup(input)
	}
	// Custom command handlers without a lookup keep their existing control
	// admission rules, including hidden commands that a menu cannot list.
	return r.services.Commands.ExecuteCommand != nil
}

func (r *Runtime) handleBotCommand(ctx context.Context, runID core.RunID, input string, host runHost) (string, bool, error) {
	if r.IsSlashCommand(input) {
		fields := strings.Fields(input)
		var busy bool
		switch strings.ToLower(fields[0]) {
		case "/goal":
			if len(fields) > 1 && !protocol.IsGoalPauseCommand(input) {
				var err error
				busy, err = r.background.GoalBusy(r.CurrentSessionID())
				if err != nil {
					return "", false, err
				}
			}
		case "/help", "/tasks", "/sessions", "/new", "/mode", "/model", "/reasoning", "/rewind":
			// These controls are available during background work.
		case "/worktree":
			safe := len(fields) == 1 || fields[1] == "list" || fields[1] == "diff" || (fields[1] == "apply" && len(fields) == 3)
			busy = !safe && r.background.Busy()
		default:
			busy = r.background.Busy()
		}
		if busy {
			return "", false, fmt.Errorf("background tasks are active; finish or cancel them before control commands")
		}
	}
	if r.services.Commands.ExecuteCommand == nil {
		return input, true, nil
	}
	sessionID := ""
	if r.services.Sessions.CurrentSessionID != nil {
		sessionID = r.services.Sessions.CurrentSessionID()
	}
	previousMode := r.InteractionMode().Selected
	result, err := r.services.Commands.ExecuteCommand(ctx, input, host)
	if r.services.Modes.Current != nil && r.InteractionMode().Selected != previousMode {
		r.publishInteractionModeChanged()
	}
	if err != nil {
		return "", false, err
	}
	if result.Output != "" {
		runhost.System(host.Host, result.Output, core.SourceRef{Kind: "bot"})
	}
	if r.services.Sessions.CurrentSessionID != nil {
		nextSessionID := r.services.Sessions.CurrentSessionID()
		// Only announce a real switch to another non-empty session (e.g.
		// /sessions <id>). Commands like /model leave the session empty via
		// saveSession's no-message cleanup; announcing that would wipe the
		// command's own system output from the UI.
		if nextSessionID != "" && nextSessionID != sessionID {
			host.lease.Guard(func() {
				r.events.Publish(core.Event{
					RunID: runID, Type: core.EventSessionChanged, Source: core.SourceRef{Kind: "bot"},
					Payload: r.sessionChangedPayload("resume", nextSessionID, true),
				})
			})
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

func (r *Runtime) handleRuntimeCommand(ctx context.Context, input core.Input, host runHost) (bool, error) {
	response, handled, err := r.commands.Execute(ctx, input.Text)
	if !handled {
		return false, nil
	}
	if err != nil {
		response = err.Error()
	}
	runhost.System(host.Host, response, core.SourceRef{Kind: "runtime"})
	return true, err
}

func (r *Runtime) publishStep(runID core.RunID, step protocol.StepEvent) {
	r.publishStepForSession(runID, step, r.CurrentSessionID())
}

func (r *Runtime) publishTaskStep(recordingID core.RunID, step protocol.StepEvent, sessionID string) {
	event, _ := runhost.StepEvent(core.RunID("task_"+step.SubAgentID), step, sessionID)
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
	if refresh && !strings.HasPrefix(string(runID), "task_") {
		r.publishMetrics(runID)
	}
}

func acceptedInputContent(ctx context.Context, text string) string {
	if protocol.CoordinationFromContext(ctx).Notification {
		return "后台任务已返回结果，正在验收。"
	}
	return RedactInputText(text)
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
