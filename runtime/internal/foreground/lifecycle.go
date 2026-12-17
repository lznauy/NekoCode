package foreground

import (
	"context"

	modelbudget "nekocode/agent/budget"
	"nekocode/protocol"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
)

// Runtime.mu protects the current turn. A terminal turn keeps its slot until
// publication, recording and session restoration finish. Only then can another
// run start. While idle, id identifies the last turn and execution is nil.
type foregroundTurn struct {
	id        core.RunID
	status    core.RunStatus
	execution *runExecution
}

func (t foregroundTurn) active() bool {
	return t.status == core.RunRunning || t.status == core.RunWaitingApproval || t.status == core.RunWaitingQuestion
}

// The caller that wins this transition owns the terminal event.
func (t *foregroundTurn) claimTerminal(status core.RunStatus) bool {
	if !t.active() {
		return false
	}
	t.status = status
	return true
}

type runExecution struct {
	ctx              context.Context
	cancel           context.CancelFunc
	lease            *runcontrol.Lease
	admissionContext context.Context

	scope          *scopedSession
	selectsSession bool // session navigation or restoration outside the admission lock

	// The runner writes the final facts before closing settled. A cancelling
	// caller waits on settled, publishes the event, then closes cancelPublished.
	// The runner closes done after all session and recording cleanup.
	terminal           core.RunStatus
	roleChanged        bool
	withMetrics        bool
	evidenceIncomplete bool
	settled            chan struct{}
	cancelPublished    chan struct{}
	done               chan struct{}
}

func (e *runExecution) stop() {
	e.lease.Deactivate()
	e.cancel()
}

func (r *Runtime) beginWaiting(runID core.RunID, status core.RunStatus) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.turn.id != runID || r.turn.status != core.RunRunning {
		return false
	}
	r.turn.status = status
	return true
}

func (r *Runtime) resumeRun(runID core.RunID, waitingStatus core.RunStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed && r.turn.id == runID && r.turn.status == waitingStatus {
		r.turn.status = core.RunRunning
	}
}

func (r *Runtime) finishRun(runID core.RunID, output string, err error) {
	payload := core.RunResult{Output: output, EvidenceIncomplete: protocol.EvidenceIncomplete(err)}
	eventType := core.EventRunDone
	status := core.RunDone
	if err != nil {
		eventType = core.EventRunFailed
		status = core.RunFailed
		payload.Error = err.Error()
	}

	r.mu.Lock()
	if r.turn.id != runID {
		r.mu.Unlock()
		return
	}
	execution := r.turn.execution
	if payload.EvidenceIncomplete {
		execution.evidenceIncomplete = true
	}
	if !r.turn.claimTerminal(status) {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()

	if protocol.OnlyFailure(err, modelbudget.ErrTokenLimit) {
		payload.StopReason = "token_limit"
	}
	if protocol.OnlyFailure(err, modelbudget.ErrExhausted) {
		payload.StopReason = "call_budget"
		if budget := modelbudget.FromContext(execution.ctx); budget != nil {
			snapshot := budget.Snapshot()
			payload.ExecutionBudget = &snapshot
		}
	}
	if protocol.OnlyIncompleteResponse(err) {
		payload.StopReason = "incomplete"
	}
	execution.stop()
	_ = execution.lease.Wait(context.Background())
	r.approvals.RejectRun(runID)
	r.questions.RejectRun(runID)
	if execution.withMetrics {
		r.contextView.invalidate()
		r.publishContext(runID)
		r.publishMetrics(runID)
	}
	r.publishRunTerminal(core.Event{RunID: runID, Type: eventType, Source: core.SourceRef{Kind: "bot"}, Payload: payload})
}

func (r *Runtime) publishCancellation(turn foregroundTurn, message string) {
	execution := turn.execution
	_ = execution.lease.Wait(context.Background())
	// A registration admitted just before deactivation can miss the initial
	// rejection. After the lease drains no further registrations can arrive.
	r.approvals.RejectRun(turn.id)
	r.questions.RejectRun(turn.id)
	<-execution.settled
	if execution.withMetrics {
		r.publishMetrics(turn.id)
	}
	r.publishRunTerminal(core.Event{
		RunID: turn.id, Type: core.EventRunCancelled, Source: core.SourceRef{Kind: "runtime"},
		Payload: core.RunResult{Error: message, EvidenceIncomplete: execution.evidenceIncomplete},
	})
	close(execution.cancelPublished)
}

// endRun returns the terminal status that won before releasing the slot.
func (r *Runtime) endRun(turn foregroundTurn) core.RunStatus {
	defer r.background.Signal()
	runID, execution := turn.id, turn.execution
	r.mu.Lock()
	status, closed := r.turn.status, r.closed
	r.mu.Unlock()
	if status == core.RunCancelled {
		<-execution.cancelPublished
	}
	if !closed && execution.scope != nil {
		fellBack, err := r.finishScopedSession(execution.scope)
		if err != nil {
			r.events.Publish(core.Event{RunID: runID, Type: core.EventSystemMessage, Source: core.SourceRef{Kind: "runtime"}, Payload: core.MessagePayload{Role: "system", Content: "session restoration reported an error: " + err.Error()}})
		} else if fellBack {
			r.events.Publish(core.Event{RunID: runID, Type: core.EventSystemMessage, Source: core.SourceRef{Kind: "runtime"}, Payload: core.MessagePayload{Role: "system", Content: "previous session could not be restored; started a fresh session"}})
		}
	}
	r.releaseRecordedRun(runID)

	r.mu.Lock()
	defer r.mu.Unlock()
	// Keep the last ID available to status and cancellation queries after cleanup.
	r.turn = foregroundTurn{id: runID, status: core.RunIdle}
	execution.terminal = status
	close(execution.done)
	return status
}
