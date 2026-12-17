package foreground

import (
	"context"
	"errors"

	"nekocode/agent/mode"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
)

func (r *Runtime) currentTaskRole() protocol.TaskRoleScope {
	if current := r.services.Sessions.TaskRoleScope; current != nil {
		return current()
	}
	return protocol.TaskRoleScope{}
}

// Read application configuration before taking the background lock: config
// callbacks may take application locks also used by task admission.
func (r *Runtime) backgroundScheduling() int {
	const defaultConcurrency = 8
	limit := defaultConcurrency
	if view := r.services.Config.ConfigView; view != nil {
		if configured := view().MaxConcurrentSubagents; configured > 0 {
			limit = configured
		}
	}
	return limit
}

// Only a failed admission can be retried automatically. Once a run started,
// a missing completion receipt requires inspection to avoid replaying work.
func (r *Runtime) runCoordinator(ctx, lifetime context.Context, input core.Input, admission coordination.Admission) (coordination.Outcome, error) {
	if admission.Claim == nil {
		return coordination.Rejected, api.NewError(api.ErrorInvalidInput, "coordinator", "missing task claim")
	}
	turn, err := r.startCurrentRun(ctx, input, nil, &admission)
	if err != nil {
		var failure *api.ProtocolError
		if errors.As(err, &failure) && (failure.Code == api.ErrorBusy || failure.Code == api.ErrorConflict) {
			return coordination.Retry, err
		}
		return coordination.Rejected, err
	}
	// The run owns this receipt until done closes. History can already be
	// pruned or superseded by a subsequent execution of the same demand.
	execution := turn.execution
	select {
	case <-execution.done:
		if execution.roleChanged {
			return coordination.Retry, protocol.ErrTaskRoleChanged
		}
		if execution.terminal == core.RunDone {
			return coordination.Completed, nil
		}
		return coordination.Interrupted, nil
	case <-lifetime.Done():
		return coordination.Interrupted, lifetime.Err()
	}
}

// SubmitBackgroundDemand keeps the UI's selected session and mode bound to
// admission, even when a session switch wins the mutation lock first.
func (r *Runtime) SubmitBackgroundDemand(ctx context.Context, sessionID string, input core.Input) (core.RunID, error) {
	turn, err := r.startCurrentRun(ctx, input, nil, &coordination.Admission{SessionID: sessionID})
	return turn.id, err
}

func (r *Runtime) taskHost() coordination.Host {
	sessions := r.services.Sessions
	return coordination.Host{
		Storage: coordination.TaskStorage{
			StatePath: sessions.BackgroundStatePath,
			Deleted:   sessions.SubagentDeleted,
			Usage:     sessions.SubagentUsage,
			Delete:    sessions.DeleteSubagent,
		},
		SuperAgent:     r.superAgent,
		IsSlashCommand: r.IsSlashCommand,
		Gate:           r.mutationMu,
		Approvals:      r.approvals,
		Questions:      r.questions,
		Session:        r.CurrentSessionID,
		Role:           r.currentTaskRole,
		Notify:         r.Notify,
		EnsureOpen:     r.ensureOpen,
		Idle: func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return !r.closed && r.turn.status == core.RunIdle && r.cancelMutation == nil
		},
		Scheduling:     r.backgroundScheduling,
		PublishStep:    r.publishTaskStep,
		RunCoordinator: r.runCoordinator,
		BeginRecording: r.beginTaskRecording,
		StopForeground: r.stopForegroundForTasks,
	}
}

func (r *Runtime) beginTaskRecording(id core.RunID, session string) func() {
	r.mu.Lock()
	recorder := r.recorder
	r.mu.Unlock()
	if recorder == nil {
		return nil
	}
	if err := recorder.BeginRun(id, session); err != nil {
		r.Notify("Cannot archive background execution: " + err.Error())
	}
	return func() { r.releaseRecordedRun(id) }
}

func (r *Runtime) stopForegroundForTasks(session string) (func(), error) {
	if session != r.CurrentSessionID() || !r.superAgent() {
		return nil, nil
	}
	turn, active, err := r.beginCancel("")
	if err != nil || !active {
		return nil, err
	}
	turn.execution.stop()
	return func() {
		r.approvals.RejectRun(turn.id)
		r.questions.RejectRun(turn.id)
		go r.publishCancellation(turn, "stopped all tasks")
	}, nil
}

func (r *Runtime) superAgent() bool {
	modes := r.services.Modes
	return modes.Resolve != nil && modes.Current != nil && modes.Current() == mode.SuperAgent
}

// TaskControlScope binds host task queries and cancellation to the active role.
func (r *Runtime) TaskControlScope() protocol.TaskRoleScope { return r.currentTaskRole() }
