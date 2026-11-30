package foreground

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"nekocode/mode"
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
func (r *Runtime) backgroundScheduling() (limit int, foregroundWriter bool) {
	const defaultConcurrency = 8
	limit = defaultConcurrency
	if view := r.services.Config.ConfigView; view != nil {
		if configured := view().MaxConcurrentSubagents; configured > 0 {
			limit = configured
		}
	}
	r.mu.Lock()
	busy := r.turn.status != core.RunIdle
	r.mu.Unlock()
	foregroundWriter = busy && r.services.Modes.Current != nil && r.services.Modes.Current() == mode.Standard
	return
}

type coordinatorRoleChangeKey struct{}

// Only a failed admission can be retried automatically. Once a run started,
// a missing completion receipt requires inspection to avoid replaying work.
func (r *Runtime) runCoordinator(ctx, lifetime context.Context, input core.Input, claim func() error) (coordination.Outcome, error) {
	var roleChanged atomic.Bool
	ctx = context.WithValue(ctx, coordinatorRoleChangeKey{}, &roleChanged)
	runID, err := r.startCurrentRun(ctx, input, nil, claim)
	if err != nil {
		var failure *api.ProtocolError
		if errors.As(err, &failure) && (failure.Code == api.ErrorBusy || failure.Code == api.ErrorConflict) {
			return coordination.Retry, err
		}
		return coordination.Rejected, err
	}
	if err := r.waitActiveRun(lifetime, runID); err != nil {
		return coordination.Interrupted, err
	}
	if roleChanged.Load() {
		return coordination.Retry, protocol.ErrTaskRoleChanged
	}
	if view, ok := r.LookupRun(runID); ok && view.Status == core.RunDone {
		return coordination.Completed, nil
	}
	return coordination.Interrupted, nil
}

// SubmitBackgroundDemand keeps the UI's selected session and mode bound to
// admission, even when a session switch wins the mutation lock first.
func (r *Runtime) SubmitBackgroundDemand(ctx context.Context, sessionID string, input core.Input) (core.RunID, error) {
	return r.StartRun(context.WithValue(ctx, coordination.DemandSessionKey{}, sessionID), input)
}

func (h runHost) SubmitBackground(ctx context.Context, work protocol.BackgroundWork) (protocol.BackgroundReceipt, error) {
	snapshot, ok := mode.FromContext(ctx)
	if !ok || snapshot.ID != mode.SuperAgent {
		return protocol.BackgroundReceipt{}, fmt.Errorf("background tasks require Super Agent mode")
	}
	if _, err := mode.Validate(snapshot); err != nil {
		return protocol.BackgroundReceipt{}, err
	}
	if work.SessionID != h.runtime.CurrentSessionID() || work.ID == "" || work.Run == nil {
		return protocol.BackgroundReceipt{}, fmt.Errorf("invalid background execution identity")
	}
	var receipt protocol.BackgroundReceipt
	var err error
	if !h.lease.Guard(func() { receipt, err = h.runtime.background.Submit(ctx, work) }) {
		return receipt, fmt.Errorf("coordinator run is no longer active")
	}
	return receipt, err
}
func (h runHost) PendingBackgroundPlan(groupID string) int {
	return h.runtime.background.PendingPlan(h.runtime.CurrentSessionID(), groupID)
}

func (h runHost) CancelBackground(ctx context.Context, id string) error {
	return h.runtime.background.CancelBackgroundTask(ctx, h.runtime.CurrentSessionID(), id)
}

// This is a trusted assembly interface; parent is supplied by the Bot, never
// model arguments. Shared-result readers additionally restrict explicit refs.
func (h runHost) ReadBackgroundResult(ctx context.Context, parent string, q protocol.ResultQuery) (protocol.ResultPage, error) {
	return h.runtime.background.ReadBackgroundResult(ctx, parent, q)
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
		SuperAgent:          r.superAgent,
		WorkspaceRoot:       r.services.Tools.WorkspaceRoot,
		WorkspaceWriteRoots: r.services.Tools.WorkspaceWriteRoots,
		Gate:                r.mutationMu,
		Approvals:           r.approvals,
		Questions:           r.questions,
		Session:             r.CurrentSessionID,
		Role:                r.currentTaskRole,
		Notify:              r.Notify,
		EnsureOpen:          r.ensureOpen,
		Idle: func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return !r.closed && r.turn.status == core.RunIdle && !r.mutating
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

func (r *Runtime) stopForegroundForTasks(session string) (core.RunID, func(), error) {
	if session != r.CurrentSessionID() || !r.superAgent() {
		return "", nil, nil
	}
	turn, active, err := r.beginCancel("")
	if err != nil || !active {
		return "", nil, err
	}
	turn.execution.stop()
	return turn.id, func() {
		r.approvals.RejectRun(turn.id)
		r.questions.RejectRun(turn.id)
		go r.publishCancellation(turn, "stopped all tasks")
	}, nil
}

func (r *Runtime) superAgent() bool {
	return r.services.Modes.Current != nil && r.services.Modes.Current() == mode.SuperAgent
}
