package taskview

import (
	"time"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func liveAttemptSummary(live core.SubAgentView) *api.SubagentAttemptSummary {
	ended := time.Time{}
	if live.FinishedAt != nil {
		ended = *live.FinishedAt
	}
	return &api.SubagentAttemptSummary{Summary: live.Summary, ID: live.AttemptID, Seq: live.AttemptSeq, Prompt: live.Prompt, Status: live.Status, StartedAt: live.StartedAt, EndedAt: ended}
}

// A persisted sequence cannot be replaced by a different identity at the
// same position. Both scheduler and live updates use this ordering.
func superseded(item *api.SubagentSummary, id string, seq int) bool {
	if prev := item.LatestAttempt; prev != nil {
		if id == prev.ID {
			return seq != prev.Seq
		}
		return seq <= prev.Seq
	}
	return item.Recorded && seq < item.RunCount
}

func committedSubagentStatus(status string) bool {
	return status == "completed" || status == "partial" || status == "failed"
}

// Select events against the original checkpoint and admission. Never use a
// partially projected row as the authority for a subsequent event.
type taskSources struct {
	saved          *api.SubagentSummary
	entry          *Admission
	attempt, queue *core.SubAgentView
}

func Project(filter api.SubagentFilter, recorded []api.SubagentSummary, liveViews []core.SubAgentView, admissions map[string]*Admission, deleted func(string, string) bool) (api.SubagentPage, error) {
	tasks := make(map[string]taskSources, len(recorded))
	for i := range recorded {
		tasks[recorded[i].ID] = taskSources{saved: &recorded[i]}
	}
	indexUpdates(tasks, filter, liveViews, admissions)
	items := make([]*api.SubagentSummary, 0, len(tasks))
	overlays := make([]api.SubagentSummary, 0, min(len(tasks), len(admissions)+len(liveViews)))
	for id, t := range tasks {
		// The session reader already checked recorded-only tasks. Borrow
		// those rows and materialize only overlays with new facts.
		row := t.saved
		if t.entry != nil || t.attempt != nil || t.queue != nil {
			if deleted != nil && deleted(filter.SessionID, id) {
				continue
			}
			item, ok := t.project(filter.SessionID, id)
			if !ok {
				continue
			}
			overlays = append(overlays, item)
			row = &overlays[len(overlays)-1]
		}
		if row != nil {
			items = append(items, row)
		}
	}
	return paginate(filter, items)
}

// Resolve identities against the original recorded rows before merging any updates.
func indexUpdates(tasks map[string]taskSources, filter api.SubagentFilter, liveViews []core.SubAgentView, admissions map[string]*Admission) {
	for id, entry := range admissions {
		if entry == nil || id != entry.ID || !filter.RoleScope.Allows(entry.Owner) || entry.SessionID != "" && filter.SessionID != "" && entry.SessionID != filter.SessionID {
			continue
		}
		t := tasks[id]
		// Reject foreign groups before the scheduler can break live event ties.
		if saved := t.saved; saved != nil && saved.GroupID != "" && entry.GroupID != "" && saved.GroupID != entry.GroupID {
			continue
		}
		t.entry = entry
		tasks[id] = t
	}
	for i := range liveViews {
		v := &liveViews[i]
		if v.Status == "not_started" || v.SessionID != "" && filter.SessionID != "" && v.SessionID != filter.SessionID {
			continue
		}
		t := tasks[v.ID]
		_, scheduled := admissions[v.ID]
		if !t.allowsLive(filter.RoleScope, scheduled, v.AttemptID) {
			continue
		}
		t.observe(v)
		tasks[v.ID] = t
	}
}

// A rejected admission cannot authorize a live update through an older
// checkpoint. An unscheduled attempt needs its own matching saved owner.
func (t taskSources) allowsLive(scope protocol.TaskRoleScope, scheduled bool, attemptID string) bool {
	if t.saved != nil && t.saved.Status == "unavailable" {
		return false
	}
	if scope == (protocol.TaskRoleScope{}) {
		return true
	}
	if scheduled {
		return t.entry != nil && t.entry.AttemptID == attemptID
	}
	return t.saved != nil && scope.Allows(t.saved.Owner) && (t.saved.LatestAttempt == nil || t.saved.LatestAttempt.ID == attemptID)
}

func (t *taskSources) observe(v *core.SubAgentView) {
	if v.AttemptID == "" {
		if !protocol.TaskQueued(v.Status) && v.Status != "interrupted" {
			return
		}
		if q := t.queue; q == nil || v.StartedAt.After(q.StartedAt) || v.StartedAt.Equal(q.StartedAt) && v.UpdatedAt.After(q.UpdatedAt) {
			t.queue = v
		}
		return
	}
	if saved := t.saved; saved != nil {
		if superseded(saved, v.AttemptID, v.AttemptSeq) {
			return
		}
		if last := saved.LatestAttempt; last != nil && last.Seq == v.AttemptSeq {
			if committedSubagentStatus(saved.Status) || last.Status == "interrupted" && !last.EndedAt.IsZero() {
				return
			}
		}
	}
	// Before the first checkpoint the scheduler can disambiguate equal sequences.
	if e := t.entry; e != nil && e.AttemptSeq > 0 && e.AttemptSeq == v.AttemptSeq {
		if e.AttemptID != "" && e.AttemptID != v.AttemptID && e.aheadOf(t.saved) {
			return
		}
	}
	if old := t.attempt; old == nil || v.AttemptSeq > old.AttemptSeq || v.AttemptSeq == old.AttemptSeq && v.AttemptID == old.AttemptID && v.UpdatedAt.After(old.UpdatedAt) {
		t.attempt = v
	}
}

func (t taskSources) project(session, id string) (api.SubagentSummary, bool) {
	var item api.SubagentSummary
	if t.saved != nil {
		item = *t.saved
	} else {
		item.ID, item.SessionID = id, session
		if t.entry != nil {
			item.Owner, item.Profile = t.entry.Owner, t.entry.Profile
		}
		if v := t.attempt; v != nil {
			item.Profile, item.CreatedAt = v.Profile, v.StartedAt
		} else if q := t.queue; q != nil {
			item.Profile, item.Skills, item.CreatedAt = q.Profile, q.Skills, q.StartedAt
		} else if t.entry == nil || t.entry.AttemptID == "" && !t.entry.beforeAttempt() {
			return item, false
		}
	}
	if v := t.attempt; v != nil {
		if saved := item.LatestAttempt; saved != nil && saved.ID == v.AttemptID {
			// Updating a recorded attempt must not mutate the checkpoint.
			last := *saved
			item.LatestAttempt = &last
			if v.UpdatedAt.After(item.UpdatedAt) {
				item.UpdatedAt = v.UpdatedAt
			}
			item.Status = v.Status
			last.Status, last.Summary = v.Status, v.Summary
			if v.FinishedAt != nil {
				last.EndedAt = *v.FinishedAt
			}
		} else {
			item.UpdatedAt, item.Skills = v.UpdatedAt, v.Skills
			item.StartAttempt(liveAttemptSummary(*v))
			// Only an accepted admission can mark this new attempt as background.
			item.Background = false
		}
		item.Phase = v.Phase
	}
	// Queue start, not a late cancellation, determines which resume is newer.
	if q := t.queue; q != nil && t.queueIsCurrent(&item) {
		queueSubmission(&item, q.Status, q.Prompt)
		item.Background, item.Phase, item.UpdatedAt = false, q.Phase, q.UpdatedAt
	}
	if t.entry != nil {
		t.entry.apply(&item, t.saved)
	}
	return item, true
}

func (t taskSources) queueIsCurrent(item *api.SubagentSummary) bool {
	if v := t.attempt; v != nil && (v.Active || !t.queue.UpdatedAt.After(v.UpdatedAt)) {
		return false
	}
	return item.LatestAttempt == nil || item.UpdatedAt.IsZero() || t.queue.StartedAt.After(item.UpdatedAt)
}
