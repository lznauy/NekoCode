package taskview

import (
	"testing"
	"time"

	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func TestAdmissionOnlyTaskKeepsDeliveryState(t *testing.T) {
	filter := api.SubagentFilter{SessionID: "session", Limit: 10}
	task := Admission{ID: "worker", SessionID: filter.SessionID, Status: "interrupted", Delivery: "stopped", Notified: true, SchedulingNote: "isolated checkout"}
	page, err := Project(filter, nil, nil, map[string]Admission{task.ID: task}, nil)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("task page = %+v, %v", page, err)
	}
	item := page.Items[0]
	if item.Delivery != task.Delivery || item.Notified != task.Notified || item.SchedulingNote != task.SchedulingNote {
		t.Fatalf("admission state lost: delivery=%q, notified=%v, note=%q", item.Delivery, item.Notified, item.SchedulingNote)
	}
}

func TestQueueWaitAndRecordedResumeOrdering(t *testing.T) {
	committed := time.Unix(100, 500)
	saved := api.SubagentSummary{
		ID: "worker", SessionID: "session", Recorded: true, RunCount: 2, UpdatedAt: committed,
		Status: "completed", Result: "done", LatestAttempt: &api.SubagentAttemptSummary{ID: "second", Seq: 2, Status: "completed"},
	}
	admissions := map[string]Admission{"worker": {ID: "worker", SessionID: "session", AttemptID: "second", Status: "completed"}}
	for _, tc := range []struct {
		name, state, want string
		start             time.Time
	}{
		{"cancelled_before_remote_resume", "interrupted", "completed", committed.Add(-time.Nanosecond)},
		{"queued_before_remote_resume", "queued", "completed", committed.Add(-time.Nanosecond)},
		{"foreground_resume_after_remote_completion", "queued", "queued", committed.Add(time.Nanosecond)},
		{"foreground_cancel_after_remote_completion", "interrupted", "interrupted", committed.Add(time.Nanosecond)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := core.SubAgentView{ID: "worker", SessionID: "session", Status: tc.state, Active: tc.state == "queued", StartedAt: tc.start, UpdatedAt: committed.Add(time.Second)}
			page, err := Project(api.SubagentFilter{SessionID: "session", Limit: 5}, []api.SubagentSummary{saved}, []core.SubAgentView{local}, admissions, nil)
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("project: %+v, %v", page, err)
			}
			item := page.Items[0]
			if item.Status != tc.want || item.LatestAttempt.ID != "second" || item.LatestAttempt.Status != "completed" || item.Result != "done" {
				t.Fatalf("unexpected task: %+v, attempt: %+v", item, item.LatestAttempt)
			}
		})
	}
}
