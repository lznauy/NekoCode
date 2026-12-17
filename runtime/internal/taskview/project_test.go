package taskview

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func TestAdmissionOnlyTaskKeepsDeliveryState(t *testing.T) {
	filter := api.SubagentFilter{SessionID: "session", Limit: 10}
	task := Admission{After: []string{"source"}, ID: "worker", SessionID: filter.SessionID, Status: "interrupted", Delivery: "failed", DeliveryError: "review timed out", DeliveryAttempts: 2, PendingInstructions: 1, BackgroundTokens: 931, Notified: true, SchedulingNote: "isolated checkout"}
	page, err := Project(filter, nil, nil, map[string]*Admission{task.ID: &task}, nil)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("task page = %+v, %v", page, err)
	}
	item := page.Items[0]
	task.After[0] = "changed"
	if !slices.Equal(item.After, []string{"source"}) {
		t.Fatalf("lost or aliased dependencies: %v", item.After)
	}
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
	admissions := map[string]*Admission{"worker": {ID: "worker", SessionID: "session", AttemptID: "second", Status: "completed"}}
	for _, tc := range []struct {
		name, state, want string
		start             time.Time
	}{
		{"cancelled_before_remote_resume", "interrupted", "completed", committed.Add(-time.Nanosecond)},
		{"queued_before_remote_resume", "queued", "completed", committed.Add(-time.Nanosecond)},
		{"foreground_resume_after_remote_completion", "queued", "queued", committed.Add(time.Nanosecond)},
		{"waiting_on_dependencies_after_completion", "waiting_dependencies", "waiting_dependencies", committed.Add(time.Nanosecond)},
		{"foreground_cancel_after_remote_completion", "interrupted", "interrupted", committed.Add(time.Nanosecond)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := core.SubAgentView{ID: "worker", SessionID: "session", Status: tc.state, Active: protocol.TaskQueued(tc.state), StartedAt: tc.start, UpdatedAt: committed.Add(time.Second)}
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
			admissions := map[string]*Admission{}
			if tc.admission.ID != "" {
				admissions[tc.admission.ID] = &tc.admission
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

func TestPendingInteractionsReachFirstTaskPage(t *testing.T) {
	items := make([]api.SubagentSummary, 1002)
	for i := range items {
		items[i] = api.SubagentSummary{ID: fmt.Sprintf("task-%04d", i), Status: "running", CreatedAt: time.Unix(int64(i), 0), UpdatedAt: time.Unix(int64(2000-i), 0)}
	}
	items[1000].Status = "waiting_approval"
	items[1001].Status = "waiting_question"
	for _, active := range []bool{false, true} {
		f := api.SubagentFilter{PrioritizeActive: active, Limit: 1000}
		page, err := Project(f, items, nil, nil, nil)
		if err != nil || len(page.Items) != 1000 || page.Total != 1002 || !page.HasMore {
			t.Fatalf("invalid page: total=%d err=%v", page.Total, err)
		}
		n := 0
		for _, row := range page.Items {
			if row.Status == "waiting_approval" || row.Status == "waiting_question" {
				n++
			}
		}
		t.Logf("prioritize_active=%t first page decisions=%d/2", active, n)
		if active && (page.Items[0].ID != items[1000].ID || page.Items[1].ID != items[1001].ID) || !active && n != 0 {
			t.Fatalf("unexpected leading rows: %s, %s", page.Items[0].ID, page.Items[1].ID)
		}
		f.Offset = page.NextOffset
		last, err := Project(f, items, nil, nil, nil)
		if err != nil || len(last.Items) != 2 || last.HasMore {
			t.Fatalf("invalid final page: %+v, %v", last, err)
		}
		for _, row := range last.Items {
			if slices.ContainsFunc(page.Items, func(other api.SubagentSummary) bool { return other.ID == row.ID }) {
				t.Fatalf("duplicate task across pages: %s", row.ID)
			}
		}
	}
}

func TestGroupBeforePaginationAndAttemptScopedHandoffs(t *testing.T) {
	f := api.SubagentFilter{SessionID: "s", GroupID: "plan", Limit: 1, PrioritizeActive: true}
	saved := []api.SubagentSummary{
		{ID: "a", GroupID: "plan-extra", Status: "waiting_approval"},
		{ID: "b", GroupID: "plan", Recorded: true, Status: "completed", RunCount: 2, LatestAttempt: &api.SubagentAttemptSummary{ID: "current", Seq: 2}},
	}
	a := Admission{ID: "b", SessionID: "s", GroupID: "plan", AttemptID: "current", AttemptSeq: 2, Status: "completed", AttemptReport: protocol.AttemptReport{ResultRef: "ref", ReportedFiles: []string{"src/a.go"}, ReportedFileCount: 1}}
	admissions := map[string]*Admission{"b": &a, "c": {ID: "c", GroupID: "plan", Status: "queued"}}
	read := func() api.SubagentSummary {
		t.Helper()
		p, err := Project(f, saved, nil, admissions, nil)
		if err != nil || p.Total != 2 || len(p.Items) != 1 {
			t.Fatalf("page=%+v err=%v", p, err)
		}
		return p.Items[0]
	}
	if item := read(); item.ID != "c" || !item.BeforeAttempt {
		t.Fatal(item)
	}
	f.Offset = 1
	if item := read(); item.ID != "b" || item.ResultRef != "ref" || !slices.Equal(item.ReportedFiles, a.ReportedFiles) {
		t.Fatal(item)
	}
	a.AttemptID = "prior"
	a.AttemptSeq = 1
	if item := read(); item.ResultRef != "" || len(item.ReportedFiles) != 0 {
		t.Fatal(item)
	}
	a.AttemptID = ""
	a.Status = "queued"
	f.Offset = 0
	if item := read(); item.ID != "b" || !item.BeforeAttempt || item.ResultRef != "" || len(item.ReportedFiles) != 0 {
		t.Fatal(item)
	}
}

func TestAttentionTracksCurrentAttemptBeforePaging(t *testing.T) {
	f := api.SubagentFilter{SessionID: "s", GroupID: "plan", AttentionOnly: true, Limit: 1}
	saved := []api.SubagentSummary{
		{ID: "other", GroupID: "other", Status: "waiting_question"},
		{ID: "ready", GroupID: "plan", Status: "completed", Delivery: "pending"},
		{ID: "live", GroupID: "plan", Status: "running"},
		{ID: "ask", GroupID: "plan", Status: "waiting_approval"},
		{ID: "work", GroupID: "plan", Recorded: true, Status: "partial", RunCount: 2, LatestAttempt: &api.SubagentAttemptSummary{ID: "new", Seq: 2}},
	}
	entry := Admission{ID: "work", GroupID: "plan", Status: "partial", AttemptID: "new", AttemptSeq: 2, AttemptReport: protocol.AttemptReport{HandoffOutcome: "decision", NextAction: "Choose a target"}}
	read := func() api.SubagentPage {
		t.Helper()
		p, err := Project(f, saved, nil, map[string]*Admission{"work": &entry}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := read(); p.Total != 2 || len(p.Items) != 1 || p.Items[0].Attention != "waiting_approval" || !p.HasMore {
		t.Fatal(p)
	}
	f.Offset = 1
	if p := read(); len(p.Items) != 1 || p.Items[0].Attention != "decision" || p.Items[0].NextAction != entry.NextAction {
		t.Fatal(p)
	}
	entry.Delivery = "failed"
	if p := read(); len(p.Items) != 1 || p.Items[0].Attention != "delivery_failed" {
		t.Fatal(p)
	}
	entry.AttemptID = "old"
	entry.AttemptSeq = 1
	if p := read(); p.Total != 1 || len(p.Items) != 0 {
		t.Fatal(p)
	}
	f.Offset = 0
	saved[3].Status = "running"
	entry.AttemptID, entry.AttemptSeq, entry.Delivery = "new", 2, "delivered"
	for outcome, want := range map[string]int{"continue": 0, "blocked": 1, "decision": 1, "": 0} {
		entry.HandoffOutcome = outcome
		if p := read(); p.Total != want {
			t.Fatalf("%q %+v", outcome, p)
		}
	}
}

func TestAttentionDistinguishesExceptionsFromRoutineWork(t *testing.T) {
	for _, s := range []string{"waiting_question", "waiting_approval", "failed", "blocked", "unavailable"} {
		if got := (api.SubagentSummary{Status: s}).AttentionReason(); got != s {
			t.Errorf("%s: %q", s, got)
		}
	}
	for _, s := range []string{"queued", "waiting_dependencies", "running", "completed", "partial", "interrupted"} {
		if got := (api.SubagentSummary{Status: s}).AttentionReason(); got != "" {
			t.Errorf("%s: %q", s, got)
		}
	}
}

func TestAttentionDetailRequiresExactSessionGroupAndRole(t *testing.T) {
	owner := protocol.RoleIdentity{ID: "reader", Revision: "v1"}
	f := api.SubagentFilter{SessionID: "s", DetailSessionID: "s", DetailTaskID: "worker", GroupID: "A", AttentionOnly: true, Limit: 1, RoleScope: protocol.TaskRoleScope{Role: owner}}
	item := api.SubagentSummary{ID: "worker", SessionID: "s", GroupID: "A", Status: "running", Owner: owner}
	for _, change := range []string{"", "session", "group", "role", "id"} {
		row := item
		switch change {
		case "session":
			row.SessionID = "another"
		case "group":
			row.GroupID = "B"
		case "role":
			row.Owner.Revision = "v2"
		case "id":
			row.ID = "another"
		}
		p, err := Project(f, []api.SubagentSummary{row}, nil, nil, nil)
		if err != nil || p.Total != 0 || len(p.Items) != 0 || (p.ResolvedDetail != nil) != (change == "") {
			t.Fatalf("%q: %+v %v", change, p, err)
		}
	}
}

func TestGroupReviewPrecedesFiltersAndExcludesStaleOrForeignEvidence(t *testing.T) {
	owner := protocol.RoleIdentity{ID: "coordinator", Revision: "1"}
	f := api.SubagentFilter{SessionID: "s", GroupID: "group", RoleScope: protocol.TaskRoleScope{Role: owner}, Limit: 1, AttentionOnly: true}
	saved := []api.SubagentSummary{}
	entries := map[string]*Admission{}
	for _, id := range []string{"checked", "missing", "foreign", "other", "stale", "active"} {
		item := api.SubagentSummary{ID: id, SessionID: "s", GroupID: "group", Owner: owner, Title: "same", Recorded: true, RunCount: 2, Status: "completed", LatestAttempt: &api.SubagentAttemptSummary{ID: "latest", Seq: 2}}
		switch id {
		case "other":
			item.GroupID = "B"
		case "foreign":
			item.Owner.Revision = "2"
		case "active":
			item.Status = "running"
		}
		saved = append(saved, item)
		a := Admission{ID: id, SessionID: "s", Owner: item.Owner, GroupID: item.GroupID, AttemptID: "latest", AttemptSeq: 2, Status: item.Status, Isolation: "worktree", AttemptReport: protocol.AttemptReport{Evidence: protocol.ReportedEvidence{Passed: 2, Failed: 1, Files: 3, Risks: 1}}}
		if id == "missing" {
			a.Evidence = protocol.ReportedEvidence{Gaps: 1}
			a.Delivery = "pending"
		}
		if id == "stale" {
			a.AttemptID = "prior"
			a.AttemptSeq = 1
		}
		entries[id] = &a
	}
	want := protocol.GroupReview{GroupID: "group", Tasks: 4, Active: 1, WithoutChecks: 2, PendingDelivery: 1, IsolatedFileTasks: 1, ReportedEvidence: protocol.ReportedEvidence{Passed: 2, Failed: 1, Files: 3, Risks: 1, Gaps: 1}}
	p, err := Project(f, saved, nil, entries, nil)
	if err != nil || p.GroupReview == nil || *p.GroupReview != want || p.Total != 1 || len(p.Items) != 1 || p.Items[0].Attention != "check_failed" {
		t.Fatalf("page=%+v group=%+v err=%v", p, p.GroupReview, err)
	}
	f.Query = "absent"
	p, err = Project(f, saved, nil, entries, nil)
	if err != nil || p.Total != 0 || p.GroupReview == nil || *p.GroupReview != want {
		t.Fatalf("empty search lost group: %+v %v", p, err)
	}
}

func TestRequestRowsPrecedePaginationAndPreserveTaskScope(t *testing.T) {
	items := []api.SubagentSummary{
		{SessionID: "s", ID: "a", GroupID: "group", GroupTitle: "原始需求", Background: true, Status: "completed"},
		{SessionID: "s", ID: "b", GroupID: "other", Background: true, Status: "queued", Title: "Second"},
		{SessionID: "s", ID: "c", GroupID: "group", Background: true, Status: "waiting_question"},
		{SessionID: "s", ID: "solo", Status: "running"},
	}
	f := api.SubagentFilter{SessionID: "s", GroupRequests: true, PrioritizeActive: true, Limit: 1}
	page, err := Project(f, items, nil, nil, nil)
	if err != nil || len(page.Items) != 1 || page.Total != 3 || !page.HasMore {
		t.Fatalf("root: %+v %v", page, err)
	}
	row := page.Items[0]
	if row.GroupSize != 2 || row.GroupDone != 1 || row.Title != "原始需求" || row.ID != "" || !row.AwaitingInteraction() || row.Background {
		t.Fatalf("request %+v", row)
	}
	f.Offset = 1
	page, _ = Project(f, items, nil, nil, nil)
	if page.Items[0].GroupID != "other" || page.Items[0].GroupSize != 1 {
		t.Fatal(page.Items)
	}
	f.Offset = 2
	page, _ = Project(f, items, nil, nil, nil)
	if page.Items[0].ID != "solo" || page.Items[0].GroupSize != 0 {
		t.Fatal(page.Items)
	}
	f.Offset = 0
	f.GroupID = "group"
	page, _ = Project(f, items, nil, nil, nil)
	if page.Total != 2 || page.Items[0].ID != "c" || page.Items[0].GroupSize != 0 {
		t.Fatal(page.Items)
	}
	f.GroupID = ""
	f.AttentionOnly = true
	page, _ = Project(f, items, nil, nil, nil)
	if page.Total != 1 || page.Items[0].ID != "c" {
		t.Fatal(page.Items)
	}
	f.AttentionOnly = false
	f.GroupRequests = false
	page, _ = Project(f, items, nil, nil, nil)
	if page.Total != 4 || page.Items[0].ID != "c" {
		t.Fatal("default API was grouped")
	}
}

func TestCountAfterPageFillsPreservesGroupsAndResolvedDetails(t *testing.T) {
	// Only cross-session reads can request a zero-row projection.
	f := api.SubagentFilter{SessionID: "s", GroupRequests: true}
	items := []api.SubagentSummary{
		{ID: "one", SessionID: "s", GroupID: "request", Background: true, Status: "completed"},
		{ID: "two", SessionID: "s", GroupID: "request", Background: true, Status: "completed"},
		{ID: "solo", SessionID: "s", Status: "completed"},
	}
	page, err := Project(f, items, nil, nil, nil)
	if err != nil || page.Total != 2 || len(page.Items) != 0 || !page.HasMore {
		t.Fatalf("count grouped page=%+v: %v", page, err)
	}
	f.AttentionOnly, f.DetailSessionID, f.DetailTaskID = true, "s", "two"
	page, err = Project(f, items, nil, nil, nil)
	if err != nil || page.Total != 0 || page.ResolvedDetail == nil || page.ResolvedDetail.ID != "two" {
		t.Fatalf("resolved detail=%+v: %v", page, err)
	}
}

func TestRequestProgressKeepsChecksSeparateFromInteraction(t *testing.T) {
	f := api.SubagentFilter{SessionID: "s", GroupRequests: true, Limit: 10}
	items := []api.SubagentSummary{
		{SessionID: "s", GroupID: "g", Background: true, ID: "first", Status: "completed", AttemptReport: protocol.AttemptReport{Evidence: protocol.ReportedEvidence{Failed: 1}}},
		{SessionID: "s", GroupID: "g", Background: true, ID: "next", Status: "completed"},
	}
	for _, status := range []string{"completed", "running", "waiting_approval", "partial", "failed"} {
		items[1].Status = status
		page, err := Project(f, items, nil, nil, nil)
		if err != nil || len(page.Items) != 1 {
			t.Fatal(page, err)
		}
		row := page.Items[0]
		if row.AwaitingInteraction() != (status == "waiting_approval") || (row.Attention == "check_failed") != (status == "completed") {
			t.Fatalf("%s: %+v", status, row)
		}
		if status == "running" && row.Status != "running" {
			t.Fatal(row)
		}
	}
}

func TestRequestTitleStableAcrossWorkerPriorityChanges(t *testing.T) {
	items := []api.SubagentSummary{
		{GroupID: "g", SessionID: "s", Background: true, ID: "first", Title: "Initial review", CreatedAt: time.Unix(1, 0), Status: "completed"},
		{GroupID: "g", SessionID: "s", Background: true, ID: "second", Title: "Check results", CreatedAt: time.Unix(2, 0), Status: "running"},
	}
	filter := api.SubagentFilter{SessionID: "s", GroupRequests: true, PrioritizeActive: true, Limit: 10}
	for _, want := range []string{"Initial review", "Review changes"} {
		page, err := Project(filter, items, nil, nil, nil)
		if err != nil || len(page.Items) != 1 || page.Items[0].Title != want {
			t.Fatal(page, err)
		}
		items[1].GroupTitle = "Review changes"
	}
}

func TestRequestDeliveryAndScope(t *testing.T) {
	for _, tc := range []struct {
		delivery, attention, status string
		notRun                      int
	}{
		{"delivered", "", "completed", 0},
		{"delivered", "", "completed", 1},
		{"stopped", "", "completed", 0},
		{"failed", "", "failed", 0},
		{"pending", "", "completed", 0},
	} {
		item := api.SubagentSummary{ID: "worker", SessionID: "s", GroupID: "g", Background: true, Status: "completed", Delivery: tc.delivery, AttemptReport: protocol.AttemptReport{HandoffOutcome: "complete", Evidence: protocol.ReportedEvidence{Passed: 1, Gaps: 1, NotRun: tc.notRun}}}
		page, err := Project(api.SubagentFilter{SessionID: "s", GroupRequests: true, Limit: 5}, []api.SubagentSummary{item}, nil, nil, nil)
		if err != nil || len(page.Items) != 1 {
			t.Fatal(err, page)
		}
		row := page.Items[0]
		if row.Status != tc.status || row.Attention != tc.attention || tc.delivery != "delivered" && row.Delivery != tc.delivery {
			t.Fatalf("%+v -> %+v", tc, row)
		}
	}
}

func TestNewAttemptDoesNotInheritHistoricalReport(t *testing.T) {
	saved := api.SubagentSummary{ID: "worker", SessionID: "session", Recorded: true, RunCount: 1, Status: "failed", Result: "old", Error: "old error", AttemptReport: protocol.AttemptReport{ResultRef: "old-ref", Evidence: protocol.ReportedEvidence{Failed: 1}, ReportedFiles: []string{"old.go"}, ReportedFileCount: 1, SameIssuesAttempts: 2, HandoffOutcome: "blocked", NextAction: "old action"}, LatestAttempt: &api.SubagentAttemptSummary{ID: "old", Seq: 1, Status: "failed"}}
	saved.Delivery, saved.DeliveryError, saved.Notified = "failed", "old delivery failure", true
	live := core.SubAgentView{ID: saved.ID, AttemptID: "new", AttemptSeq: 2, Active: true, Status: "running"}
	entry := Admission{ID: saved.ID, SessionID: "session", AttemptID: "new", AttemptSeq: 2, Running: true, Status: "running"}
	for _, background := range []bool{false, true} {
		var admissions map[string]*Admission
		var views []core.SubAgentView
		if background {
			admissions = map[string]*Admission{saved.ID: &entry}
		} else {
			views = []core.SubAgentView{live}
		}
		page, err := Project(api.SubagentFilter{SessionID: "session", Limit: 1}, []api.SubagentSummary{saved}, views, admissions, nil)
		if err != nil || len(page.Items) != 1 {
			t.Fatal(err, page)
		}
		got := page.Items[0]
		if got.Delivery != "" || got.Notified || got.DeliveryError != "" || got.Attention != "" {
			t.Errorf("background=%t: previous delivery leaked into new attempt: %+v", background, got)
		}
		if got.LatestAttempt.ID != "new" || got.Result != "" || got.Error != "" || got.ResultRef != "" || got.Evidence.Failed != 0 || got.ReportedFileCount != 0 || len(got.ReportedFiles) != 0 || got.NextAction != "" || got.SameIssuesAttempts != 0 || got.HandoffOutcome != "" {
			t.Errorf("background=%t: stale report %+v", background, got)
		}
	}
}

func TestQueuedResumePreservesHistoryWithoutProjectingOldReport(t *testing.T) {
	saved := api.SubagentSummary{SessionID: "s", ID: "t", GroupID: "g", Recorded: true, Status: "completed", Result: "previous", AttemptReport: protocol.AttemptReport{ResultRef: "old", ReportedFiles: []string{"old.go"}, Evidence: protocol.ReportedEvidence{Failed: 1}}, LatestAttempt: &api.SubagentAttemptSummary{ID: "old", Status: "completed", Result: "previous"}}
	for _, status := range []string{"queued", "interrupted", "blocked"} {
		entry := Admission{ID: "t", SessionID: "s", GroupID: "g", Status: status}
		page, err := Project(api.SubagentFilter{SessionID: "s", GroupID: "g", Limit: 1}, []api.SubagentSummary{saved}, nil, map[string]*Admission{"t": &entry}, nil)
		if err != nil || len(page.Items) != 1 {
			t.Fatal(err, page)
		}
		item := page.Items[0]
		if item.CurrentAttempt() != nil || item.LatestAttempt == nil || item.LatestAttempt.Result != "previous" || item.ResultRef != "" || item.Result != "previous" || len(item.ReportedFiles) != 0 || page.GroupReview.Failed != 0 || item.Evidence.Failed != 0 {
			t.Fatal(status, item, page.GroupReview)
		}
	}
}

func TestAdmissionRequiresMatchingAttemptForReport(t *testing.T) {
	for _, tc := range []struct {
		id       string
		seq      int
		accepted bool
	}{{"current", 0, true}, {"current", 1, false}, {"current", 3, false}, {"other", 0, false}, {"other", 2, false}, {"current", 2, true}} {
		item := api.SubagentSummary{Status: "completed", RunCount: 2, LatestAttempt: &api.SubagentAttemptSummary{ID: "current", Seq: 2, Status: "completed"}}
		entry := Admission{Status: item.Status, AttemptID: tc.id, AttemptSeq: tc.seq, Delivery: "pending", AttemptReport: protocol.AttemptReport{ResultRef: "ref"}}
		entry.apply(&item, nil)
		if (item.ResultRef == "ref") != tc.accepted || (item.Delivery == "pending") != tc.accepted {
			t.Errorf("attempt %+v: ref=%q delivery=%q", tc, item.ResultRef, item.Delivery)
		}
	}
}

func TestConflictingLiveIdentityCannotHideRecordedAttempt(t *testing.T) {
	saved := api.SubagentSummary{ID: "worker", Recorded: true, Status: "running", LatestAttempt: &api.SubagentAttemptSummary{ID: "current", Seq: 2, Status: "running"}}
	current := core.SubAgentView{ID: saved.ID, AttemptID: "current", AttemptSeq: 2, Status: "completed"}
	other := core.SubAgentView{ID: saved.ID, AttemptID: "other", AttemptSeq: 2, Status: "failed"}
	for _, views := range [][]core.SubAgentView{{other, current}, {current, other}} {
		page, err := Project(api.SubagentFilter{SessionID: "session", Limit: 1}, []api.SubagentSummary{saved}, views, nil, nil)
		if err != nil || len(page.Items) != 1 || page.Items[0].Status != "completed" {
			t.Fatalf("first event %q: %+v, %v", views[0].AttemptID, page.Items, err)
		}
	}
}

func TestSchedulerIdentitySelectsLiveAttemptRegardlessOfArrival(t *testing.T) {
	entry := Admission{ID: "task", SessionID: "s", AttemptID: "current", AttemptSeq: 2, Status: "running", Running: true}
	current := core.SubAgentView{ID: "task", AttemptID: "current", AttemptSeq: 2, Status: "waiting_approval", Active: true}
	other := core.SubAgentView{ID: "task", AttemptID: "other", AttemptSeq: 2, Status: "failed", UpdatedAt: time.Unix(20, 0)}
	for _, views := range [][]core.SubAgentView{{other, current}, {current, other}} {
		page, err := Project(api.SubagentFilter{SessionID: "s", Limit: 1}, nil, views, map[string]*Admission{"task": &entry}, nil)
		if err != nil || len(page.Items) != 1 || page.Items[0].Status != "waiting_approval" || !page.Items[0].Background || page.Items[0].LatestAttempt.ID != "current" {
			t.Fatalf("first %s: %+v err=%v", views[0].AttemptID, page.Items, err)
		}
	}
}

func TestForeignSessionCannotProvideLiveTaskOwner(t *testing.T) {
	role := protocol.RoleIdentity{ID: "reader", Revision: "a"}
	filter := api.SubagentFilter{SessionID: "here", RoleScope: protocol.TaskRoleScope{Role: role}, Limit: 5}
	entry := Admission{ID: "task", SessionID: "elsewhere", Owner: role, AttemptID: "a", AttemptSeq: 1, Status: "running"}
	live := core.SubAgentView{ID: "task", SessionID: "here", AttemptID: "a", AttemptSeq: 1, Status: "running"}
	page, err := Project(filter, nil, []core.SubAgentView{live}, map[string]*Admission{"task": &entry}, nil)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("unbound live task visible: %+v, %v", page.Items, err)
	}
}

func TestProjectChecksDeletionOncePerObservedTask(t *testing.T) {
	saved := []api.SubagentSummary{{ID: "history", Recorded: true}, {ID: "removed", Recorded: true}}
	views := []core.SubAgentView{{ID: "removed", AttemptID: "a", AttemptSeq: 1, Status: "running"}, {ID: "removed", Status: "queued"}}
	entries := map[string]*Admission{"removed": {ID: "removed", AttemptID: "a", AttemptSeq: 1, Status: "running"}}
	checks := 0
	page, err := Project(api.SubagentFilter{SessionID: "s", Limit: 10}, saved, views, entries, func(session, id string) bool {
		checks++
		if session != "s" || id != "removed" {
			t.Fatalf("unexpected lookup %s/%s", session, id)
		}
		return true
	})
	if err != nil || checks != 1 || len(page.Items) != 1 || page.Items[0].ID != "history" {
		t.Fatalf("checks=%d page=%+v err=%v", checks, page.Items, err)
	}
}

func TestNewAttemptDropsPriorEvidence(t *testing.T) {
	item := api.SubagentSummary{ID: "task", Status: "queued", BeforeAttempt: true, Attention: "repeated_issues", Result: "old result", Error: "old error"}
	item.AttemptReport = protocol.AttemptReport{ReportedFiles: []string{"old.go"}, ResultRef: "old", SameIssuesAttempts: 2}
	item.Phase, item.QueueReason, item.Prompt = "waiting", "capacity", "old"
	item.Delivery, item.DeliveryError, item.DeliveryAttempts, item.Notified = "failed", "unreachable", 2, true
	item.StartAttempt(&api.SubagentAttemptSummary{ID: "new", Seq: 2, Status: "running", Prompt: "new request"})
	if item.Prompt != "new request" || item.Status != "running" || item.Phase != "" || item.QueueReason != "" {
		t.Errorf("attempt and task disagree: prompt=%q status=%s phase=%q reason=%q", item.Prompt, item.Status, item.Phase, item.QueueReason)
	}
	if item.Delivery != "" || item.DeliveryError != "" || item.DeliveryAttempts != 0 || item.Notified || item.AttentionReason() != "" {
		t.Errorf("new attempt inherited delivery=%q, attention=%s", item.Delivery, item.AttentionReason())
	}
	if item.CurrentAttempt() == nil || item.RunCount != 2 || item.Attention != "" || item.Result != "" || item.Error != "" || item.ResultRef != "" || item.SameIssuesAttempts != 0 || len(item.ReportedFiles) != 0 {
		t.Fatalf("stale state on new attempt: %+v", item)
	}
}

func TestAdmissionOwnsDeliveryBeforeCheckpoint(t *testing.T) {
	entry := Admission{ID: "worker", AttemptID: "new", AttemptSeq: 2, Status: "completed", Prompt: "second request", Result: "success", Delivery: "failed", DeliveryError: "network", DeliveryAttempts: 2}
	page, err := Project(api.SubagentFilter{SessionID: "s", Limit: 1}, nil, nil, map[string]*Admission{entry.ID: &entry}, nil)
	if err != nil || len(page.Items) != 1 {
		t.Fatal(err, page)
	}
	row := page.Items[0]
	current := row.CurrentAttempt()
	if current == nil || current.Result != entry.Result || row.Result != current.Result || current.Prompt != entry.Prompt || row.Prompt != current.Prompt || row.Status != entry.Status {
		t.Fatalf("scheduler attempt and summary disagree: %+v", row)
	}
	if row.Delivery != entry.Delivery || row.DeliveryError != entry.DeliveryError || row.DeliveryAttempts != 2 || row.Attention != "delivery_failed" {
		t.Fatalf("lost current delivery failure: %+v", row)
	}
}

func TestRecordedResumeExcludesArchivedReport(t *testing.T) {
	for _, status := range []string{"queued", "waiting_dependencies", "running", "waiting_approval", "waiting_question", "blocked", "interrupted"} {
		t.Run(status, func(t *testing.T) {
			saved := api.SubagentSummary{ID: "worker", SessionID: "s", GroupID: "g", Status: status, Recorded: true,
				BeforeAttempt: status == "interrupted" || status == "blocked",
				LatestAttempt: &api.SubagentAttemptSummary{ID: "old", Seq: 1, Result: "archive"},
				AttemptReport: protocol.AttemptReport{ResultRef: "old-ref", ReportedFiles: []string{"old.go"}, ReportedFileCount: 1, Evidence: protocol.ReportedEvidence{Passed: 1, Files: 1}}}
			page, err := Project(api.SubagentFilter{SessionID: "s", GroupID: "g", Limit: 1}, []api.SubagentSummary{saved}, nil, nil, nil)
			if err != nil || len(page.Items) != 1 || page.GroupReview == nil {
				t.Fatal(err, page)
			}
			item := page.Items[0]
			if saved.CurrentReport().ResultRef != "" || item.ResultRef != "" || len(item.ReportedFiles) != 0 || item.ReportedFileCount != 0 || item.Evidence != (protocol.ReportedEvidence{}) || page.GroupReview.ReportedEvidence != (protocol.ReportedEvidence{}) {
				t.Errorf("stale ref=%q group passes=%d files=%d", item.ResultRef, page.GroupReview.Passed, page.GroupReview.Files)
			}
			if item.LatestAttempt == nil || item.LatestAttempt.Result != "archive" || saved.ResultRef != "old-ref" {
				t.Fatal("archived attempt changed")
			}
		})
	}
}

func TestRequestReviewCountsMatchWorkerStates(t *testing.T) {
	items := []api.SubagentSummary{
		{SessionID: "s", GroupID: "g", ID: "ready", Background: true, Status: "completed", Delivery: "claimed"},
		{SessionID: "s", GroupID: "g", ID: "queued", Background: true, Status: "waiting_dependencies"},
		{SessionID: "s", GroupID: "g", ID: "failed", Background: true, Status: "failed", Delivery: "failed"},
	}
	f := api.SubagentFilter{SessionID: "s", GroupID: "g", Limit: 1}
	page, err := Project(f, items, nil, nil, nil)
	if err != nil || page.GroupReview == nil || page.GroupReview.Active != 1 || page.GroupReview.PendingDelivery != 1 || page.GroupReview.FailedDelivery != 1 {
		t.Fatalf("counts before pagination: %+v, %v", page.GroupReview, err)
	}
	f.GroupID, f.GroupRequests = "", true
	page, err = Project(f, items, nil, nil, nil)
	if err != nil || len(page.Items) != 1 || page.Items[0].Status != "waiting_dependencies" || page.Items[0].Delivery != "failed" {
		t.Fatalf("active dependency wait was hidden by a sibling failure: %+v, %v", page.Items, err)
	}
	page, err = Project(f, items[:1], nil, nil, nil)
	if err != nil || len(page.Items) != 1 || page.Items[0].Delivery != "pending" {
		t.Fatalf("claimed review no longer shown as pending: %+v, %v", page.Items, err)
	}
}

func TestProjectedPageOwnsRecordedLists(t *testing.T) {
	for _, detail := range []bool{false, true} {
		saved := []api.SubagentSummary{
			{SessionID: "s", ID: "a", Status: "completed", Attention: "stale", Recorded: true, Skills: []string{"skill"}, After: []string{"pre"}, AttemptReport: protocol.AttemptReport{ReportedFiles: []string{"file"}}, LatestAttempt: &api.SubagentAttemptSummary{ID: "one", Result: "saved"}},
			{SessionID: "s", ID: "b", Status: "failed"},
		}
		f := api.SubagentFilter{SessionID: "s", Limit: 1, AttentionOnly: detail, DetailSessionID: "s", DetailTaskID: "a"}
		page, err := Project(f, saved, nil, nil, nil)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("page=%+v err=%v", page, err)
		}
		row := &page.Items[0]
		if detail {
			row = page.ResolvedDetail
		}
		if row == nil || row.ID != "a" {
			t.Fatal("missing completed row")
		}
		if row.Attention != "" || saved[0].Attention != "stale" || saved[1].Attention != "" || saved[0].ID != "a" {
			t.Fatal("filtering or preview mutated a saved task")
		}
		row.Skills[0], row.After[0], row.ReportedFiles[0], row.LatestAttempt.Result = "edited", "edited", "edited", "edited"
		if saved[0].Skills[0] != "skill" || saved[0].After[0] != "pre" || saved[0].ReportedFiles[0] != "file" || saved[0].LatestAttempt.Result != "saved" {
			t.Errorf("detail=%t: page changed source lists", detail)
		}
		if cap(page.Items) != len(page.Items) {
			t.Errorf("page exposes extra rows through reslicing: cap=%d", cap(page.Items))
		}
	}
}

func BenchmarkProjectTaskPage(b *testing.B) {
	items := make([]api.SubagentSummary, 256)
	for i := range items {
		items[i] = api.SubagentSummary{SessionID: "s", ID: fmt.Sprint(i), Recorded: true, Status: "completed", Background: true, GroupID: fmt.Sprint(i / 8), LatestAttempt: &api.SubagentAttemptSummary{ID: "run", Seq: 1}}
	}
	for _, grouped := range []bool{false, true} {
		b.Run(fmt.Sprintf("grouped=%t", grouped), func(b *testing.B) {
			filter := api.SubagentFilter{SessionID: "s", Limit: 10, GroupRequests: grouped, PrioritizeActive: true}
			b.ReportAllocs()
			for b.Loop() {
				p, err := Project(filter, items, nil, nil, nil)
				if err != nil || len(p.Items) != 10 {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestProjectedSearchUsesDisplayedPrompt(t *testing.T) {
	prefix := strings.Repeat("x", promptPreviewLimit-1)
	prompt := prefix + "界hidden"
	saved := []api.SubagentSummary{{ID: "task", Prompt: prompt, LatestAttempt: &api.SubagentAttemptSummary{Prompt: prompt}}}
	filter := api.SubagentFilter{Limit: 1, Query: "hidden"}
	if page, err := Project(filter, saved, nil, nil, nil); err != nil || page.Total != 0 {
		t.Fatalf("matched undisplayed text: %+v %v", page, err)
	}
	filter.Query = "xxx"
	page, err := Project(filter, saved, nil, nil, nil)
	if err != nil || len(page.Items) != 1 || page.Items[0].Prompt != prefix || page.Items[0].LatestAttempt.Prompt != prefix || saved[0].LatestAttempt.Prompt != prompt {
		t.Fatalf("preview boundary: %+v %v", page, err)
	}
}

func TestProjectedAttemptReportJSON(t *testing.T) {
	report := protocol.AttemptReport{SameIssuesAttempts: 2, Evidence: protocol.ReportedEvidence{Passed: 1}, HandoffOutcome: "complete", NextAction: "review", ResultRef: "ref", ReportedFiles: []string{"one.go"}, ReportedFileCount: 1}
	item := api.SubagentSummary{SessionID: "s", ID: "t", Status: "completed", AttemptReport: report}
	page, err := Project(api.SubagentFilter{SessionID: "s", Limit: 1}, []api.SubagentSummary{item}, nil, nil, nil)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("project = %+v, %v", page, err)
	}
	data, err := json.Marshal(page.Items[0])
	if err != nil {
		t.Fatal(err)
	}
	// Hosts read report fields at the top level of the row.
	var got protocol.AttemptReport
	if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, report) {
		t.Fatalf("flat report in %s: %+v, %v", data, got, err)
	}
}

func TestRejectedAdmissionCannotMarkLiveAttemptBackground(t *testing.T) {
	saved := api.SubagentSummary{SessionID: "s", ID: "task", GroupID: "g", Recorded: true, RunCount: 1, LatestAttempt: &api.SubagentAttemptSummary{ID: "first", Seq: 1}}
	live := core.SubAgentView{SessionID: "s", ID: "task", AttemptID: "second", AttemptSeq: 2, Status: "running"}
	for _, tc := range []struct {
		group    string
		seq      int
		accepted bool
	}{{"other", 2, false}, {"g", 1, false}, {"g", 2, true}, {"g", 0, true}} {
		entry := Admission{SessionID: "s", ID: "task", GroupID: tc.group, AttemptID: "second", AttemptSeq: tc.seq, Status: "running", Delivery: "pending"}
		page, err := Project(api.SubagentFilter{SessionID: "s", Limit: 1}, []api.SubagentSummary{saved}, []core.SubAgentView{live}, map[string]*Admission{"task": &entry}, nil)
		if err != nil || len(page.Items) != 1 {
			t.Fatal(err, page)
		}
		item := page.Items[0]
		if item.Background != tc.accepted || (item.Delivery == "pending") != tc.accepted || item.LatestAttempt.ID != "second" {
			t.Errorf("group=%s seq=%d: background=%t delivery=%q", tc.group, tc.seq, item.Background, item.Delivery)
		}
	}
}
