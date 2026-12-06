package taskview

import (
	"slices"
	"testing"
	"time"

	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func TestAdmissionOnlyTaskKeepsDeliveryState(t *testing.T) {
	filter := api.SubagentFilter{SessionID: "session", Limit: 10}
	task := Admission{ID: "worker", SessionID: filter.SessionID, Status: "interrupted", Delivery: "failed", DeliveryError: "review timed out", DeliveryAttempts: 2, PendingInstructions: 1, BackgroundTokens: 931, Notified: true, SchedulingNote: "isolated checkout"}
	page, err := Project(filter, nil, nil, map[string]Admission{task.ID: task}, nil)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("task page = %+v, %v", page, err)
	}
	item := page.Items[0]
	if item.PendingInstructions != 1 || item.BackgroundTokens != 931 || item.DeliveryError != task.DeliveryError || item.DeliveryAttempts != 2 {
		t.Fatalf("missing task details: %+v", item)
	}
	if !item.Background || !item.BeforeAttempt || item.Delivery != task.Delivery || item.Notified != task.Notified || item.SchedulingNote != task.SchedulingNote {
		t.Fatalf("admission state lost: delivery=%q, notified=%v, note=%q", item.Delivery, item.Notified, item.SchedulingNote)
	}
}

func TestRecordedRunningAttemptGetsLiveEndTime(t *testing.T) {
	start := time.Unix(10, 0)
	end := start.Add(time.Minute)
	saved := api.SubagentSummary{ID: "worker", Recorded: true, Status: "running", LatestAttempt: &api.SubagentAttemptSummary{
		ID: "attempt", Seq: 1, Status: "running", StartedAt: start,
	}}
	live := core.SubAgentView{ID: saved.ID, AttemptID: "attempt", AttemptSeq: 1, Status: "completed", StartedAt: start, FinishedAt: &end, UpdatedAt: end}
	page, err := Project(api.SubagentFilter{SessionID: "session", Limit: 1}, []api.SubagentSummary{saved}, []core.SubAgentView{live}, nil, nil)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("project = %+v, %v", page, err)
	}
	attempt := page.Items[0].LatestAttempt
	if attempt.Status != "completed" || !attempt.EndedAt.Equal(end) || !saved.LatestAttempt.EndedAt.IsZero() {
		t.Fatalf("projected attempt = %+v, original = %+v", attempt, saved.LatestAttempt)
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
			if item.Background != (tc.want == "completed") || item.Status != tc.want || item.LatestAttempt.ID != "second" || item.LatestAttempt.Status != "completed" || item.Result != "done" {
				t.Fatalf("unexpected task: %+v, attempt: %+v", item, item.LatestAttempt)
			}
		})
	}
}

func TestEndedInterruptedAttemptIsNotReopenedByLiveSnapshot(t *testing.T) {
	end := time.Unix(50, 0)
	saved := api.SubagentSummary{ID: "child", Status: "interrupted", Recorded: true, LatestAttempt: &api.SubagentAttemptSummary{ID: "a", Seq: 1, Status: "interrupted", EndedAt: end}}
	live := core.SubAgentView{ID: "child", AttemptID: "a", AttemptSeq: 1, Status: "running", Active: true, UpdatedAt: end.Add(-time.Second)}
	page, err := Project(api.SubagentFilter{Limit: 1}, []api.SubagentSummary{saved}, []core.SubAgentView{live}, nil, nil)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	item := page.Items[0]
	if item.Status != "interrupted" || item.LatestAttempt.Status != "interrupted" || !item.LatestAttempt.EndedAt.Equal(end) {
		t.Fatalf("finished attempt reopened: %+v", item.LatestAttempt)
	}
}

func TestResumedAttemptListsItsCurrentSkills(t *testing.T) {
	saved := api.SubagentSummary{ID: "child", Status: "completed", Recorded: true, RunCount: 1, Skills: []string{"first-skill"}, LatestAttempt: &api.SubagentAttemptSummary{ID: "first", Seq: 1, Status: "completed"}}
	for _, skills := range [][]string{{"second-skill"}, nil} {
		live := core.SubAgentView{ID: "child", AttemptID: "second", AttemptSeq: 2, Active: true, Status: "running", Skills: skills}
		page, err := Project(api.SubagentFilter{Limit: 1}, []api.SubagentSummary{saved}, []core.SubAgentView{live}, nil, nil)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("page=%+v err=%v", page, err)
		}
		if got := page.Items[0].Skills; !slices.Equal(got, skills) {
			t.Errorf("resumed attempt lists %v, want %v", got, skills)
		}
	}
}

func TestSameAttemptOlderEventDoesNotReorderUpdatedTasks(t *testing.T) {
	base := time.Unix(100, 0)
	saved := []api.SubagentSummary{
		{ID: "child", Recorded: true, Status: "running", UpdatedAt: base.Add(2 * time.Minute), LatestAttempt: &api.SubagentAttemptSummary{ID: "a", Seq: 1, Status: "running"}},
		{ID: "other", Recorded: true, Status: "running", UpdatedAt: base.Add(time.Minute)},
	}
	live := core.SubAgentView{ID: "child", AttemptID: "a", AttemptSeq: 1, Status: "running", Phase: "reading", UpdatedAt: base}
	page, err := Project(api.SubagentFilter{Limit: 2, PrioritizeActive: true}, saved, []core.SubAgentView{live}, nil, nil)
	if err != nil || len(page.Items) != 2 || page.Items[0].ID != "child" || !page.Items[0].UpdatedAt.Equal(saved[0].UpdatedAt) || page.Items[0].Phase != "reading" {
		t.Fatalf("latest checkpoint order or live phase lost: %+v, %v", page, err)
	}
}

func TestUnavailableTaskKeepsStorageErrorDuringProjection(t *testing.T) {
	saved := api.SubagentSummary{ID: "child", SessionID: "parent", Status: "unavailable", Error: "invalid child manifest"}
	filter := api.SubagentFilter{SessionID: "parent", Status: "unavailable", Limit: 10}
	for _, tc := range []struct {
		name      string
		live      core.SubAgentView
		admission Admission
	}{
		{"running attempt", core.SubAgentView{ID: "child", AttemptID: "a", AttemptSeq: 1, Status: "running"}, Admission{ID: "child", AttemptID: "a", AttemptSeq: 1, Status: "running"}},
		{"queued event", core.SubAgentView{ID: "child", Status: "queued"}, Admission{}},
		{"cancelled admission", core.SubAgentView{}, Admission{ID: "child", Status: "interrupted", Error: "cancelled"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var views []core.SubAgentView
			if tc.live.ID != "" {
				views = append(views, tc.live)
			}
			admissions := map[string]Admission{}
			if tc.admission.ID != "" {
				admissions[tc.admission.ID] = tc.admission
			}
			page, err := Project(filter, []api.SubagentSummary{saved}, views, admissions, nil)
			if err != nil || len(page.Items) != 1 || page.Items[0].Error != saved.Error || page.Items[0].LatestAttempt != nil {
				t.Fatalf("unavailable task = %+v, %v", page, err)
			}
		})
	}
}

func TestResumedTaskSearchUsesCurrentPrompt(t *testing.T) {
	saved := api.SubagentSummary{ID: "worker", Recorded: true, RunCount: 1, Prompt: "first instruction", LatestAttempt: &api.SubagentAttemptSummary{ID: "first", Seq: 1}}
	live := core.SubAgentView{ID: "worker", AttemptID: "second", AttemptSeq: 2, Status: "running", Prompt: "current instruction"}
	for query, count := range map[string]int{"current": 1, "first": 0} {
		page, err := Project(api.SubagentFilter{Query: query, Limit: 5}, []api.SubagentSummary{saved}, []core.SubAgentView{live}, nil, nil)
		if err != nil || page.Total != count {
			t.Errorf("query=%q count=%d want=%d error=%v", query, page.Total, count, err)
		}
	}
}

func TestLaterQueueSurvivesLateCancellationOfOlderQueue(t *testing.T) {
	start := time.Unix(100, 0)
	old := core.SubAgentView{ID: "worker", Status: "interrupted", Prompt: "old", StartedAt: start, UpdatedAt: start.Add(2 * time.Second)}
	next := core.SubAgentView{ID: "worker", Status: "queued", Active: true, Prompt: "new", StartedAt: start.Add(time.Second), UpdatedAt: start.Add(time.Second)}
	for _, views := range [][]core.SubAgentView{{old, next}, {next, old}} {
		page, err := Project(api.SubagentFilter{Limit: 1}, nil, views, nil, nil)
		if err != nil || len(page.Items) != 1 || !page.Items[0].BeforeAttempt || page.Items[0].Status != "queued" || page.Items[0].Prompt != next.Prompt {
			t.Errorf("overlapping queue receipts: %+v, %v", page, err)
		}
	}
}

func TestStaleRunningEventDoesNotHideQueueAfterSavedCompletion(t *testing.T) {
	end := time.Unix(100, 0)
	saved := api.SubagentSummary{ID: "child", Status: "completed", Recorded: true, UpdatedAt: end, LatestAttempt: &api.SubagentAttemptSummary{ID: "first", Seq: 1, Status: "completed", EndedAt: end}}
	start := core.SubAgentView{ID: "child", AttemptID: "first", AttemptSeq: 1, Status: "running", Active: true, UpdatedAt: end.Add(-time.Second)}
	queue := core.SubAgentView{ID: "child", Status: "queued", Active: true, Prompt: "resume", StartedAt: end.Add(time.Second), UpdatedAt: end.Add(time.Second)}
	page, err := Project(api.SubagentFilter{Limit: 1}, []api.SubagentSummary{saved}, []core.SubAgentView{start, queue}, nil, nil)
	if err != nil || len(page.Items) != 1 || !page.Items[0].BeforeAttempt || page.Items[0].Prompt != queue.Prompt || page.Items[0].LatestAttempt.Status != "completed" {
		t.Fatalf("missing queued resume after committed completion: %+v, %v", page, err)
	}
}
