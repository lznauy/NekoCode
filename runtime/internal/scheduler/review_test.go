package scheduler

import (
	"slices"
	"testing"

	"nekocode/protocol"
	backgroundstate "nekocode/runtime/internal/background/state"
)

func TestReviewQueueUsesOneLookupAndKeepsRecoveredOrder(t *testing.T) {
	order := []string{"resumed", "first", "other", "second"}
	calls := 0
	ready := EligibleReviews(order, func(id string) Review {
		calls++
		task := &backgroundstate.Task{ID: id, SessionID: "s", GroupID: "a", Status: "completed"}
		if id == "other" {
			task.GroupID = "b"
		}
		r := Review{Task: task}
		if id == "resumed" {
			r.Sequence = 3
		}
		return r
	}, "s", protocol.TaskRoleScope{})
	ids, group := ready.Next()
	if calls != len(order) || group != "a" || !slices.Equal(ids, []string{"first", "second", "resumed"}) {
		t.Fatalf("lookups=%d group=%q ids=%v", calls, group, ids)
	}
}
