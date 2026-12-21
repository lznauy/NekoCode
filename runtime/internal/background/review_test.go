package background

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundresult "nekocode/runtime/internal/background/result"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/taskview"
	"nekocode/runtime/internal/testsupport"
)

func TestBackgroundReviewBudgetMarksMissingContentAndKeepsInventory(t *testing.T) {
	b := &Service{entries: map[string]*backgroundEntry{}}
	body := strings.Repeat("证据🙂", 3000)
	for _, id := range []string{"A", "B", "C", "previous", "pending", "other"} {
		e := &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: id, SessionID: "session", GroupID: "group", Status: "completed", Result: body, AttemptID: "attempt-" + id}}
		if id == "previous" {
			e.SetDelivery("delivered")
		}
		if id == "pending" {
			e.Status = "waiting_dependencies"
		}
		if id == "other" {
			e.GroupID = "different-demand"
		}
		b.entries[id] = e
		b.order = append(b.order, id)
	}
	review := b.reviewLocked("session", "group", []string{"A", "B", "C"}, protocol.TaskRoleScope{})
	if review.PendingTasks != 1 || len(review.GroupTasks) != 2 || review.GroupTasks[0].ID != "previous" || review.GroupTasks[1].ID != "pending" {
		t.Fatalf("lost task inventory: %+v", review)
	}
	total := 0
	for _, result := range review.Results {
		total += len(result.Result)
		if !utf8.ValidString(result.Result) {
			t.Fatal("split a report inside a Unicode character")
		}
		if result.ResultComplete && result.Result != body {
			t.Fatal("marked truncated content complete")
		}
		if !result.ResultComplete && (result.ReadResult == nil || result.ReadResult.AttemptID != result.AttemptID) {
			t.Fatal("missing pinned first-page request for incomplete report")
		}
	}
	if total > 64<<10 || review.Results[2].ResultComplete {
		t.Fatal("combined report budget was ignored")
	}
	if b.entries["C"].Result != body {
		t.Fatal("handoff shortened persisted report")
	}
}

func TestBackgroundGroupFilesSurviveRecovery(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) { return nil, nil }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	body := "x" + strings.Repeat("证据🙂", backgroundresult.TextLimit/8)
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "large", SessionID: "session", GroupID: "group", Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Summary: body, Outcome: "complete",
			Checks:           []protocol.TaskReviewCheck{{Status: "failed", Evidence: body}, {Status: "not_run"}},
			VerificationGaps: []string{"no integration"}, Risks: []string{"risk"}, Files: []string{"one.go", strings.Repeat("x", 257), "three.go", "4", "5", "6", "7", "8", "9"}}}}, nil
	}})
	if err != nil {
		testutil.Cleanup(t, rt.Close)
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "large", "completed")
	testutil.Cleanup(t, rt.Close)
	recovered := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, recovered.Close)
	if err := recovered.background.load("session"); err != nil {
		t.Fatal(err)
	}
	page, err := recovered.Subagents(api.SubagentFilter{SessionID: "session", GroupID: "group", AttentionOnly: true, Limit: 1})
	if err != nil || page.GroupReview == nil || page.GroupReview.Failed != 1 || page.GroupReview.Files != 9 || len(page.Items) != 1 || page.Items[0].Attention != "check_failed" || page.Items[0].Status != "completed" {
		t.Fatalf("recovered exception page=%+v review=%+v err=%v", page, page.GroupReview, err)
	}
	b := recovered.background
	a := b.admissions("session", false)["large"]
	if a.Evidence.Failed != 1 || a.Evidence.NotRun != 1 || a.Evidence.Gaps != 1 || a.Evidence.Risks != 1 {
		t.Fatalf("truncated report lost canonical counts: %+v", a.Evidence)
	}
	if a.GroupID != "group" || a.ResultRef == "" || a.ReportedFileCount != 9 || len(a.ReportedFiles) != 7 || a.ReportedFiles[1] != "three.go" {
		t.Fatalf("recovered handoff group=%q files=%v count=%d", a.GroupID, a.ReportedFiles, a.ReportedFileCount)
	}
	a.ReportedFiles[0] = "changed"
	if b.admissions("session", false)["large"].ReportedFiles[0] != "one.go" {
		t.Fatal("list mutated stored review")
	}
}

func TestBackgroundStoredTruncationSurvivesRecoveryAndRequiresFullRead(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	body := "x" + strings.Repeat("证据🙂", backgroundresult.TextLimit/8)
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "large", SessionID: "session", GroupID: "group", Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Text: body}, nil
	}})
	if err != nil {
		testutil.Cleanup(t, rt.Close)
		t.Fatal(err)
	}
	waitBackgroundStatus(t, rt, "large", "completed")
	testutil.Cleanup(t, rt.Close)
	recovered := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, recovered.Close)
	if err := recovered.background.load("session"); err != nil {
		t.Fatal(err)
	}
	b := recovered.background
	b.mu.Lock()
	review := b.reviewLocked("session", "group", []string{"large"}, protocol.TaskRoleScope{})
	b.mu.Unlock()
	result := review.Results[0]
	if !result.ResultTruncated || result.ResultComplete || result.ReadResult == nil || !utf8.ValidString(result.Result) {
		t.Fatalf("stored preview masqueraded as complete report: complete=%v truncated=%v", result.ResultComplete, result.ResultTruncated)
	}
}

func TestBackgroundReviewKeepsUngroupedAndGroupedDemandReportsSeparate(t *testing.T) {
	notices := make(chan string, 2)
	rt := newTestRuntime(api.RunnerFunc(func(_ context.Context, input string, _ api.RunHost) (string, error) {
		notices <- input
		return "reviewed", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	b := rt.background
	b.mu.Lock()
	b.entries["A"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "A", SessionID: "session", Status: "completed", Result: "first demand"}}
	b.entries["B"] = &backgroundEntry{Task: backgroundstate.Task{ResultVersion: 1, ID: "B", SessionID: "session", GroupID: "second-demand", Status: "completed", Result: "second demand"}}
	b.order = []string{"A", "B"}
	b.mu.Unlock()
	b.Signal()
	for _, want := range []string{"A", "B"} {
		select {
		case input := <-notices:
			start := strings.Index(input, "\n{")
			if start < 0 {
				t.Fatal("missing review inventory")
			}
			var review backgroundresult.Notice
			if err := json.Unmarshal([]byte(input[start+1:]), &review); err != nil {
				t.Fatal(err)
			}
			if len(review.Results) != 1 || review.Results[0].ID != want || len(review.GroupTasks) != 0 {
				t.Fatalf("mixed unrelated demands: %+v", review)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("missing demand review")
		}
	}
}

// Exercise real receipt persistence, review delivery and task projection. Each
// iteration starts a new scheduler against the previous attempt's directory.
func TestRepeatedIssuesAcrossRestartAndSuccessfulVerification(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) { return nil, nil }
	for i, want := range []int{0, 2, 3, 0} {
		func() {
			notices := make(chan string, 2)
			rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, input string, host api.RunHost) (string, error) {
				select {
				case notices <- input:
				case <-ctx.Done():
				}
				return "reviewed", nil
			}), services)
			defer testutil.Cleanup(t, rt.Close)
			report := protocol.TaskReport{Outcome: "continue", NextAction: "check fixture", Unfinished: []string{"verify output"}, Summary: strings.Repeat("progress", 1500), Checks: []protocol.TaskReviewCheck{{Name: "suite", Status: "blocked", Scope: "module"}}}
			if i == 3 {
				report = protocol.TaskReport{Outcome: "complete", Summary: "verified", Checks: []protocol.TaskReviewCheck{{Name: "suite", Status: "passed", Scope: "module"}}}
			}
			_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "worker", SessionID: "session", GroupID: "plan", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
				return protocol.BackgroundResult{Review: &protocol.TaskReview{TaskReport: report}}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case input := <-notices:
				n := decodeBatchNotice(t, input)
				if len(n.Results) != 1 || n.Results[0].AttemptSeq != i+1 || n.Results[0].SameIssuesAttempts != want || strings.Contains(input, "Compare new evidence") != (want > 0) {
					t.Fatalf("attempt %d: %+v", i+1, n.Results)
				}
				if i < 3 && (n.Results[0].ReviewComplete || n.Results[0].ReadResult == nil || n.Results[0].Evidence.Blocked != 1 || n.Results[0].HandoffOutcome != "continue" && (n.Results[0].Review == nil || n.Results[0].Review.Outcome != "continue")) {
					t.Fatal("partial handoff lost verification or continuation guidance")
				}
				if i == 3 && (n.Results[0].ResumeID != "" || strings.Contains(input, "Run focused checks directly")) {
					t.Fatal("successful verification triggered more work")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("missing review")
			}
			waitBackgroundOwnerReleased(t, rt, "session")
			page, err := rt.Subagents(api.SubagentFilter{SessionID: "session", GroupID: "plan", Limit: 10})
			if err != nil || len(page.Items) != 1 || page.Items[0].SameIssuesAttempts != want || (page.Items[0].Attention == "repeated_issues") != (want > 0) {
				t.Fatalf("attempt %d page=%+v err=%v", i+1, page, err)
			}
			tasks, err := rt.BackgroundTasks("session")
			raw, marshalErr := json.Marshal(tasks)
			if err != nil || marshalErr != nil || len(tasks) != 1 || strings.Contains(string(raw), `"issue_history"`) {
				t.Fatal("internal comparison state exposed")
			}
		}()
	}
}

func TestGroupTitleFromLocalDemand(t *testing.T) {
	d := &backgroundstate.Demand{ID: "queued_request", SessionID: "session", Input: core.Input{Text: strings.Repeat("检查工作区", 100), ModelPromptSuffix: "private-suffix"}}
	entry := &backgroundEntry{Task: backgroundstate.Task{ID: "worker", SessionID: "session", GroupID: string(d.ID), Status: "queued", Prompt: "worker prompt"}}
	b := &Service{entries: map[string]*backgroundEntry{"worker": entry}, demands: map[core.RunID]*backgroundstate.Demand{d.ID: d}}
	read := func() string {
		page, err := taskview.Project(api.SubagentFilter{SessionID: "session", Limit: 10}, nil, nil, b.admissions("session", false), nil)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("page %+v %v", page, err)
		}
		wire, err := json.Marshal(page)
		if err != nil || strings.Contains(string(wire), "检查工作区") {
			t.Fatal("local title leaked into wire format")
		}
		return page.Items[0].GroupTitle
	}
	if title := read(); !strings.HasPrefix(title, "检查工作区") || len(title) > 512 || !utf8.ValidString(title) {
		t.Fatal(title)
	}
	d.Input.Text = "检查工作区"
	if title := read(); title != d.Input.Text {
		t.Fatal(title)
	}
	d.Owner.ID = "different"
	if read() != "" {
		t.Fatal("wrong role")
	}
	d.Owner.ID = ""
	d.SessionID = "other"
	if read() != "" {
		t.Fatal("wrong session")
	}
	delete(b.demands, d.ID)
	if read() != "" {
		t.Fatal("invented group name")
	}
}

func TestReviewUsesSameScopeForResultsAndInventory(t *testing.T) {
	scope := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "worker", Revision: "new"}, ReportRevisions: [2]string{"old"}}
	b := &Service{entries: map[string]*backgroundEntry{}, order: []string{"selected", "pending", "session", "group", "role", "missing"}}
	for _, id := range b.order[:5] {
		b.entries[id] = &backgroundEntry{Task: backgroundstate.Task{ID: id, SessionID: "s", GroupID: "g", Owner: scope.Role, Status: "completed"}}
	}
	b.entries["selected"].Owner.Revision = "old"
	b.entries["pending"].Status = "running"
	b.entries["session"].SessionID = "foreign"
	b.entries["group"].GroupID = "foreign"
	b.entries["role"].Owner.ID = "foreign"
	b.entries["role"].Status = "running"
	b.host.Role = func() protocol.TaskRoleScope { return scope }
	b.host.SuperAgent = func() bool { return true }
	if n := b.PendingPlan("s", "g"); n != 2 {
		t.Errorf("plan waits for %d tasks, want visible worker and visible report", n)
	}
	got := b.reviewLocked("s", "g", []string{"missing", "session", "selected", "role", "group"}, scope)
	if len(got.Results) != 1 || got.Results[0].ID != "selected" || len(got.GroupTasks) != 1 || got.GroupTasks[0].ID != "pending" || got.PendingTasks != 1 || got.GroupReview == nil || got.GroupReview.Tasks != 2 {
		t.Fatalf("unexpected scoped review: %+v", got)
	}
}

func TestBackgroundTasksReconcileSavedEvidence(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	state := backgroundstate.Snapshot{Tasks: []backgroundstate.Task{{
		ResultVersion: 1, ID: "worker", SessionID: "session", GroupID: "plan", Status: "completed", AttemptID: "attempt",
		ReviewComplete: true, Evidence: protocol.ReportedEvidence{Passed: 1},
		Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: "complete", Checks: []protocol.TaskReviewCheck{{Status: "failed"}}}},
	}}}
	if err := state.Save(services.Sessions.BackgroundStatePath("session")); err != nil {
		t.Fatal(err)
	}
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("reading evidence triggered a model call")
		return "", nil
	}), services)
	defer testutil.Cleanup(t, rt.Close)
	tasks, err := rt.BackgroundTasks("session")
	if err != nil || len(tasks) != 1 || tasks[0].Evidence != (protocol.ReportedEvidence{Failed: 1}) {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
}

func TestSnapshotStoresCountsOnlyForClippedReports(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	services.Modes.Current = func() mode.ID { return mode.Standard }
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) { return nil, nil }
	runner := api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("evidence projection started a model call")
		return "", nil
	})
	rt := newTestRuntime(runner, services)
	for _, id := range []string{"complete", "clipped"} {
		report := &protocol.TaskReview{TaskReport: protocol.TaskReport{
			Outcome: "complete", Summary: "review", Files: []string{"main.go"},
			Checks: []protocol.TaskReviewCheck{{Status: "passed"}, {Status: "failed"}},
		}}
		if id == "clipped" {
			report.Summary = strings.Repeat("review", 2000)
		}
		_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: id, SessionID: "session", GroupID: "plan",
			Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
				return protocol.BackgroundResult{Review: report}, nil
			}})
		if err != nil {
			testutil.Cleanup(t, rt.Close)
			t.Fatal(err)
		}
		waitBackgroundStatus(t, rt, id, "completed")
	}
	testutil.Cleanup(t, rt.Close)

	path := services.Sessions.BackgroundStatePath("session")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), `"reported_evidence":`); got != 1 {
		t.Fatalf("snapshot contains %d evidence totals, want only the clipped report's totals", got)
	}
	state, err := backgroundstate.Load(path, "session", backgroundstate.Recovery{})
	if err != nil || len(state.Tasks) != 2 {
		t.Fatalf("saved tasks=%d err=%v", len(state.Tasks), err)
	}
	want := protocol.ReportedEvidence{Files: 1, Passed: 1, Failed: 1}
	notice := backgroundresult.NewNotice("plan")
	for i := range state.Tasks {
		task := &state.Tasks[i]
		saved := want
		if task.ID == "complete" {
			saved = protocol.ReportedEvidence{}
		}
		if task.ReviewComplete != (task.ID == "complete") || task.Evidence != saved || task.EvidenceCounts() != want {
			t.Errorf("%s: complete=%t stored=%+v derived=%+v", task.ID, task.ReviewComplete, task.Evidence, task.EvidenceCounts())
		}
		notice.AddResult(task)
		notice.AddTask(task)
	}
	recovered := newTestRuntime(runner, services)
	defer testutil.Cleanup(t, recovered.Close)
	tasks, err := recovered.BackgroundTasks("session")
	if err != nil || len(tasks) != 2 || tasks[0].Evidence != want || tasks[1].Evidence != want {
		t.Fatalf("recovered tasks=%+v err=%v", tasks, err)
	}
	page, err := recovered.Subagents(api.SubagentFilter{SessionID: "session", GroupID: "plan", Limit: 1})
	total := protocol.ReportedEvidence{Files: 2, Passed: 2, Failed: 2}
	if err != nil || len(page.Items) != 1 || page.GroupReview == nil || page.GroupReview.ReportedEvidence != total || notice.GroupReview.ReportedEvidence != total {
		t.Fatalf("page=%+v notice=%+v err=%v", page.GroupReview, notice.GroupReview, err)
	}
}
