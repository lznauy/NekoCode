package scheduler

import (
	"cmp"
	"slices"

	modelbudget "nekocode/agent/budget"
	"nekocode/protocol"
	backgroundstate "nekocode/runtime/internal/background/state"
)

type Review struct {
	*backgroundstate.Task
	Sequence uint64
	Reserved bool                // A live worker or queue publisher still holds the attempt.
	Budget   *modelbudget.Budget // Identity only. Distinct admissions may share this live budget.
}

func (e Review) BudgetAvailable() bool {
	return e.BudgetBinding == "" || e.Budget != nil
}

func (e Review) Ready(session string) bool {
	return e.Task != nil && e.SessionID == session && !e.Reserved && e.Activity().AwaitingNotification() && e.BudgetAvailable()
}

// ReviewQueue keeps only the scheduling facts needed after eligibility checks.
type ReviewQueue []reviewCandidate

type reviewCandidate struct {
	id, group string
	sequence  uint64
	budget    *modelbudget.Budget
}

// Runtime dispatch and UI updates stay immediate. Explicit complete/continue
// handoffs can wait for their batch; errors and blocked/decision requests flush
// ready results. User inputs bypass batching.
func EligibleReviews(order []string, lookup func(string) Review, session string, scope protocol.TaskRoleScope) ReviewQueue {
	var ready ReviewQueue
	pending, urgent := map[string]bool{}, map[string]bool{}
	for _, id := range order {
		e := lookup(id)
		if e.Task == nil || e.SessionID != session || !scope.AllowsReport(e.Owner) {
			continue
		}
		if e.ReviewPolicy == protocol.ReviewBatch && (e.Reserved || protocol.TaskActive(e.Status)) {
			pending[e.GroupID] = true
		}
		if protocol.TaskAwaitingInteraction(e.Status) {
			urgent[e.GroupID] = true
		}
		if !e.Ready(session) {
			continue
		}
		ready = append(ready, reviewCandidate{id, e.GroupID, e.Sequence, e.Budget})
		if e.ReviewPolicy != protocol.ReviewBatch || !BatchableHandoff(e.Task) {
			urgent[e.GroupID] = true
		}
	}
	return slices.DeleteFunc(ready, func(c reviewCandidate) bool {
		return pending[c.group] && !urgent[c.group]
	})
}

// Next orders eligible work only when claiming it. Recovered receipts have
// sequence zero and retain their durable order, including ties across groups.
func (ready ReviewQueue) Next() ([]string, string) {
	if len(ready) == 0 {
		return nil, ""
	}
	slices.SortStableFunc(ready, func(a, b reviewCandidate) int { return cmp.Compare(a.sequence, b.sequence) })
	// Apply the cap after selecting the first plan and live budget. Reports
	// from other connections stay pending without taking a slot in this turn.
	const limit = 16
	first := ready[0]
	ids := make([]string, 0, min(limit, len(ready)))
	for _, c := range ready {
		if c.group == first.group && c.budget == first.budget {
			ids = append(ids, c.id)
			if len(ids) == limit {
				break
			}
		}
	}
	return ids, first.group
}

// Explicit scheduling metadata replaces inference from the report's domain
// content. Text-only execution results are delivered immediately.
func BatchableHandoff(task *backgroundstate.Task) bool {
	if task.Error != "" || task.Review == nil {
		return false
	}
	r := task.Review
	if protocol.ValidateHandoff(r.Outcome, r.NextAction, r.Unfinished) != nil {
		return false
	}
	switch r.Outcome {
	case "continue":
		return task.Status == "partial"
	case "complete":
		return task.Status == "completed"
	default:
		return false
	}
}
