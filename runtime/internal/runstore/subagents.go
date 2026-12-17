package runstore

import (
	"cmp"
	"slices"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

// Older event journals may omit session IDs. Use them when both sides have one.
func sameTaskSession(a, b string) bool {
	return a == "" || b == "" || a == b
}

func (r *runRecord) recordSubagent(ev core.Event) {
	p, ok := ev.Payload.(core.SubAgentPayload)
	if !ok {
		return
	}
	p.SessionID = cmp.Or(p.SessionID, ev.SessionID)
	p.Status = p.StatusFor(ev.Type)
	view := r.subagentForEvent(p, ev.Type, ev.Time)
	if view == nil {
		return
	}
	if p.Prompt != "" {
		view.Prompt = protocol.SubagentTextPreview(p.Prompt, 1024)
	}
	if p.Phase != "" {
		view.Phase = protocol.SubagentTextPreview(p.Phase, 1024)
	}
	view.Active = ev.Type != core.EventSubAgentEnded
	view.UpdatedAt, view.Status = ev.Time, p.Status
	if view.Active {
		r.refreshChildWait(view, ev.Time)
	} else {
		at := ev.Time
		view.FinishedAt = &at
		if p.Summary.StopReason != "" {
			view.Summary = p.Summary
		}
	}
	if ev.RunID == core.TaskRunID(p.ID) || ev.RunID.IsTaskScope() {
		r.updateBackgroundRun(view, ev.Time)
	}
	if !view.Active || ev.RunID.IsBackground() {
		r.refreshParentWait()
	}
}

func (r *runRecord) subagentForEvent(p core.SubAgentPayload, kind core.EventType, at time.Time) *core.SubAgentView {
	i, found := r.subagentSlot(p)
	agents := r.snapshot.SubAgents
	if kind == core.EventSubAgentUpdated && protocol.TaskQueued(p.Status) {
		// Only an active receipt can advance from waiting to queued.
		if !found || !protocol.TaskQueued(agents[i].Status) {
			return nil
		}
	}
	if found {
		if !agents[i].Active && (kind == core.EventSubAgentUpdated || kind == core.EventSubAgentStarted && p.AttemptID != "") {
			return nil
		}
	} else {
		// A late phase or start cannot create another live execution.
		if i < len(agents) && kind != core.EventSubAgentEnded {
			return nil
		}
		r.snapshot.SubAgents = slices.Insert(agents, i, core.SubAgentView{ID: p.ID, StartedAt: at, Summary: p.Summary})
	}
	view := &r.snapshot.SubAgents[i]
	if view.SessionID == "" {
		view.SessionID = p.SessionID
	}
	if kind == core.EventSubAgentStarted {
		if protocol.TaskQueued(view.Status) && !protocol.TaskQueued(p.Status) {
			view.StartedAt = at
		}
		view.FinishedAt = nil
		if found {
			view.Summary = protocol.RunSummary{}
		}
	}
	if kind == core.EventSubAgentStarted || !found {
		view.Profile, view.Color = p.Profile, p.Color
		view.Skills = append([]string(nil), p.Skills...)
	}
	if p.AttemptID != "" {
		view.AttemptID = p.AttemptID
	}
	if p.AttemptSeq > 0 {
		view.AttemptSeq = p.AttemptSeq
	}
	return view
}

// The last entry owns the background run. When the journal lacks an earlier
// start, insert its end before newer attempts without consuming their receipt.
func (r *runRecord) subagentSlot(p core.SubAgentPayload) (int, bool) {
	agents := r.snapshot.SubAgents
	insert, queued := len(agents), -1
	for i := len(agents) - 1; i >= 0; i-- {
		view := &agents[i]
		if view.ID != p.ID || !sameTaskSession(view.SessionID, p.SessionID) {
			continue
		}
		if view.AttemptID == p.AttemptID {
			if p.AttemptID == "" && protocol.TaskQueued(p.Status) && !view.Active {
				continue
			}
			return i, true
		}
		if p.AttemptSeq > 0 && view.AttemptSeq > p.AttemptSeq {
			insert = i
		}
		if queued < 0 && view.AttemptID == "" && view.Active && protocol.TaskQueued(view.Status) {
			queued = i
		}
	}
	if queued >= 0 && insert == len(agents) {
		return queued, true
	}
	return insert, false
}

// Background runs have no foreground run_done frame. A delayed end may
// settle its own tools, but only the current view can settle the run.
func (r *runRecord) updateBackgroundRun(view *core.SubAgentView, at time.Time) {
	if view != &r.snapshot.SubAgents[len(r.snapshot.SubAgents)-1] {
		if !view.Active && (view.AttemptID != "" || !sameTaskSession(view.SessionID, r.snapshot.SessionID)) {
			r.interruptTools(at, view.SessionID, view.AttemptID)
		}
		return
	}
	if view.SessionID != "" {
		r.snapshot.SessionID = view.SessionID
	}
	if view.Active {
		if r.snapshot.FinishedAt != nil {
			r.snapshot.Status, r.snapshot.StartedAt, r.snapshot.FinishedAt = core.RunRunning, view.StartedAt, nil
		}
		return
	}
	switch view.Status {
	case "completed", "partial":
		r.finish(core.RunDone, at, view.SessionID)
	case "interrupted", "not_started":
		r.finish(core.RunCancelled, at, view.SessionID)
	case "failed", "blocked":
		r.finish(core.RunFailed, at, view.SessionID)
	}
}

func (r *runRecord) upsertApproval(view core.ApprovalView) {
	view = view.Clone()
	for i := range r.snapshot.Approvals {
		if r.snapshot.Approvals[i].ID == view.ID {
			r.snapshot.Approvals[i] = view
			return
		}
	}
	r.snapshot.Approvals = append(r.snapshot.Approvals, view)
}

func (r *runRecord) upsertQuestion(view core.QuestionView) {
	view = view.Clone()
	for i := range r.snapshot.Questions {
		if r.snapshot.Questions[i].ID == view.ID {
			r.snapshot.Questions[i] = view
			return
		}
	}
	r.snapshot.Questions = append(r.snapshot.Questions, view)
}

func (r *runRecord) refreshWaits(owner string, at time.Time) {
	// A request with a known owner cannot change any sibling's status.
	for i := range r.snapshot.SubAgents {
		agent := &r.snapshot.SubAgents[i]
		if owner == "" || owner == agent.ID {
			r.refreshChildWait(agent, at)
		}
	}
	r.refreshParentWait()
}

func (r *runRecord) refreshChildWait(agent *core.SubAgentView, at time.Time) {
	if !agent.Active || protocol.TaskQueued(agent.Status) {
		return
	}
	if status := string(r.waitStatus(agent)); status != agent.Status {
		agent.Status, agent.UpdatedAt = status, at
	}
}

func (r *runRecord) refreshParentWait() {
	if !terminal(r.snapshot.Status) {
		r.snapshot.Status = r.waitStatus(nil)
	}
}

// A foreground run waits for any of its children. A background run only
// waits for the latest execution. Approvals have priority over questions.
func (r *runRecord) waitStatus(agent *core.SubAgentView) core.RunStatus {
	session, attempt := r.snapshot.SessionID, agent
	if agent != nil {
		session = agent.SessionID
	} else if agents := r.snapshot.SubAgents; r.snapshot.ID.IsBackground() && len(agents) > 0 {
		attempt = &agents[len(agents)-1]
	}
	matches := func(owner, sessionID, attemptID string) bool {
		if !sameTaskSession(session, sessionID) {
			return false
		}
		if attempt == nil && owner != "" {
			return r.foregroundWaitActive(owner, sessionID, attemptID)
		}
		return (agent == nil || agent.ID == owner) && (attemptID == "" || attempt == nil || attemptID == attempt.AttemptID)
	}
	for i := range r.snapshot.Approvals {
		a := &r.snapshot.Approvals[i]
		if a.Status == core.ApprovalPending && matches(a.SubAgentID, a.SessionID, a.AttemptID) {
			return core.RunWaitingApproval
		}
	}
	for i := range r.snapshot.Questions {
		q := &r.snapshot.Questions[i]
		if q.Status == core.QuestionPending && matches(q.SubAgentID, q.SessionID, q.AttemptID) {
			return core.RunWaitingQuestion
		}
	}
	return core.RunRunning
}

// A foreground host may ask on behalf of a child without reporting its
// lifecycle. Ignore only waits known to belong to a settled execution.
func (r *runRecord) foregroundWaitActive(owner, session, attempt string) bool {
	for i := len(r.snapshot.SubAgents) - 1; i >= 0; i-- {
		v := &r.snapshot.SubAgents[i]
		if v.ID == owner && sameTaskSession(session, v.SessionID) && (attempt == "" || attempt == v.AttemptID) {
			return v.Active
		}
	}
	return true
}
