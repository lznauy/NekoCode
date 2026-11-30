package scheduler

import (
	"strings"

	"nekocode/protocol"
	"nekocode/runtime/internal/backgroundstate"
)

type Review struct {
	*backgroundstate.Task
	Running   bool
	HasBudget bool
}

func (e Review) Ready(session string) bool {
	return e.Task != nil && e.SessionID == session && !e.Running && !backgroundstate.Pending(e.Status) && !e.Notified && e.Delivery == "" && (e.BudgetBinding == "" || e.HasBudget)
}

// Runtime dispatch and UI updates stay immediate. Explicit complete/continue
// handoffs can wait for their batch; errors and blocked/decision requests flush
// ready results. User inputs bypass batching.
func SelectReviews(order []string, lookup func(string) Review, session string, scope protocol.TaskRoleScope) ([]string, string) {
	pending, urgent := map[string]bool{}, map[string]bool{}
	for _, id := range order {
		e := lookup(id)
		if e.Task == nil || e.SessionID != session || !scope.Allows(e.Owner) {
			continue
		}
		if e.ReviewPolicy == "batch" && backgroundstate.Pending(e.Status) {
			pending[e.GroupID] = true
		}
		if e.Status == "waiting_approval" || e.Status == "waiting_question" {
			urgent[e.GroupID] = true
		}
		if e.Ready(session) && (e.ReviewPolicy != "batch" || !BatchableHandoff(e.Task)) {
			urgent[e.GroupID] = true
		}
	}
	var ids []string
	group := ""
	for _, id := range order {
		e := lookup(id)
		if !e.Ready(session) || !scope.Allows(e.Owner) {
			continue
		}
		if e.ReviewPolicy == "batch" && BatchableHandoff(e.Task) && pending[e.GroupID] && !urgent[e.GroupID] {
			continue
		}
		if len(ids) > 0 && group != e.GroupID {
			continue
		}
		group = e.GroupID
		ids = append(ids, id)
		if len(ids) == 16 {
			break
		}
	}
	return ids, group
}

// Explicit scheduling metadata replaces inference from the report's domain
// content. Text-only execution results are delivered immediately.
func BatchableHandoff(task *backgroundstate.Task) bool {
	if task.Error != "" || task.Review == nil {
		return false
	}
	r := task.Review
	switch r.Outcome {
	case "continue":
		return task.Status == "partial" && strings.TrimSpace(r.NextAction) != ""
	case "complete":
		return task.Status == "completed"
	default:
		return false
	}
}
