package result

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"nekocode/protocol"
	backgroundstate "nekocode/runtime/internal/background/state"
)

func TestIncompleteStructuredReviewRequiresCanonicalRead(t *testing.T) {
	report := protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: "complete", Evidence: []string{strings.Repeat("decisive evidence ", 800)}}}
	preview, complete := ReviewPreview(report)
	b := NewNotice("group")
	b.AddResult(&backgroundstate.Task{ResultRef: "saved", ID: "task", AttemptID: "attempt", Status: "partial", Review: preview, ReviewComplete: complete, Result: "full findings; counterevidence: next request uses cache; actual checks blocked"})
	got := b.Results[0]
	if got.Result != "" || got.ResultComplete || got.ReadResult == nil || got.ReadResult.Ref != "saved" || got.ReadResult.AttemptID != "attempt" {
		t.Fatalf("incomplete report lost its canonical read: %+v", got)
	}
}

func TestBackgroundTextPrefixBounds(t *testing.T) {
	for _, limit := range []int{-10, -1, 0, 1, 2, 3, 4, 99} {
		got := protocol.SubagentTextPreview("证据🙂", limit)
		if limit <= 0 && got != "" {
			t.Fatalf("limit %d returned %q", limit, got)
		}
		if limit > 0 && len(got) > limit {
			t.Fatalf("limit %d returned %d bytes", limit, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("limit %d split UTF-8", limit)
		}
	}
}

func TestNoticeTextTruncationMatchesDeliveredBytes(t *testing.T) {
	b := NewNotice("group")
	full := "literal text" + truncatedSuffix
	b.AddResult(&backgroundstate.Task{ID: "one", ResultVersion: 1, Result: full, ResultRef: "stored"})
	first := b.Results[0]
	if !first.ResultComplete || first.ResultTruncated || first.ReadResult != nil {
		t.Errorf("literal suffix in full report treated as truncation: %+v", first)
	}
	b.AddResult(&backgroundstate.Task{ID: "two", ResultVersion: 1, Result: strings.Repeat("x", TextLimit)})
	b.AddResult(&backgroundstate.Task{ID: "three", ResultVersion: 1, Result: strings.Repeat("y", TextLimit), ResultRef: "third"})
	last := b.Results[2]
	if len(last.Result) >= TextLimit || !last.ResultTruncated || last.ResultComplete || last.ReadResult == nil || last.ReadResult.Ref != "third" {
		t.Errorf("budget-clipped result: bytes=%d truncated=%v complete=%v read=%+v", len(last.Result), last.ResultTruncated, last.ResultComplete, last.ReadResult)
	}
}

func TestNoticeRecognizesStoredPreviewWithoutTruncationFlag(t *testing.T) {
	b := NewNotice("group")
	b.AddResult(&backgroundstate.Task{ID: "legacy", Result: BoundedText(strings.Repeat("a", TextLimit+1))})
	got := b.Results[0]
	if got.ResultComplete || !got.ResultTruncated || got.ReadResult == nil {
		t.Error("stored preview was reported as complete")
	}
}

func TestNoticeSharesPinnedReportsWithoutDuplicateReads(t *testing.T) {
	for _, structured := range []bool{true, false} {
		task := backgroundstate.Task{ID: "one", AttemptID: "first", ResultRef: "pinned-first", Status: "completed", Result: "ok"}
		if structured {
			task.Review = &protocol.TaskReview{TaskReport: protocol.TaskReport{Summary: "done"}}
			task.ReviewComplete = true
		}
		b := NewNotice("plan")
		b.AddResult(&task)
		task.AttemptID, task.ResultRef = "second", "pinned-second"
		got := b.Results[0]
		if got.ResultRef != "pinned-first" || got.AttemptID != "first" || got.ReadResult != nil || strings.Count(b.Prompt(), "pinned-first") != 1 {
			t.Fatalf("notice did not preserve one reusable reference: %+v", got)
		}
	}
}

func TestOversizedReportKeepsOnlyWholeFileInventory(t *testing.T) {
	r := protocol.TaskReview{TaskReport: protocol.TaskReport{Summary: "done", Files: []string{"目录/交付.csv", "test.go"}, Evidence: []string{strings.Repeat("x", 10000)}}}
	p, complete := ReviewPreview(r)
	if complete || len(p.Files) != 2 || p.Files[0] != r.Files[0] || p.Files[1] != r.Files[1] {
		t.Fatalf("inventory lost: %+v", p)
	}
	p.Files[0] = "changed"
	if r.Files[0] == "changed" {
		t.Fatal("aliased file inventory")
	}
	r.Files = append(r.Files, strings.Repeat("界", structuredReviewBudget))
	p, complete = ReviewPreview(r)
	if complete || len(p.Files) != 0 {
		t.Fatal("partial inventory exposed")
	}
}

func TestNoticeReviewRetainsMissingChecksAndDeliveryBoundaries(t *testing.T) {
	b := NewNotice("A")
	checked := &backgroundstate.Task{ID: "worker", AttemptID: "attempt", Status: "completed", ReviewComplete: true, Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Checks: []protocol.TaskReviewCheck{{Status: "passed"}, {Status: "failed"}, {Status: "not_run"}, {Status: "blocked"}, {Status: "future"}}, Risks: []string{"risk"}}}}
	b.AddResult(checked)
	b.AddTask(checked)
	b.AddTask(&backgroundstate.Task{ID: "legacy", AttemptID: "old", Status: "completed", Review: checked.Review})
	b.AddTask(&backgroundstate.Task{ID: "failed", Status: "failed", Delivery: "failed"})
	b.AddTask(&backgroundstate.Task{ID: "queued", Status: "queued"})
	if prompt := b.Prompt(); strings.Contains(prompt, `"group_id"`) || strings.Count(prompt, `"plan_id"`) != 2 {
		t.Fatalf("expected one plan identity in both envelope and review: %s", prompt)
	}
	g := b.GroupReview
	if g == nil || g.Tasks != 4 || g.Active != 1 || g.Incomplete != 1 || g.PendingDelivery != 1 || g.FailedDelivery != 1 || g.WithoutChecks != 1 || g.Passed != 1 || g.Failed != 1 || g.NotRun != 1 || g.Blocked != 1 || g.Unknown != 1 || g.Risks != 1 {
		t.Fatalf("notice review=%+v", g)
	}
}

func TestInterruptedNoticeDoesNotPromiseSavedContext(t *testing.T) {
	n := Notice{GroupID: "plan", GroupTasks: []Task{{ID: "older", Status: "interrupted"}}}
	header := func() string {
		text := n.Prompt()
		return text[:strings.LastIndexByte(text, '\n')]
	}
	if strings.Contains(header(), "interrupted") {
		t.Fatal("old inventory triggered interruption guidance")
	}
	n.Results = []Result{{ID: "before-start", Status: "interrupted"}, {ID: "running", AttemptID: "a", Status: "interrupted"}}
	got := header()
	if strings.Contains(got, "retain saved context") || strings.Count(got, "resumable") != 1 || !strings.Contains(got, "authorization") {
		t.Fatalf("unexpected interruption advice: %s", got)
	}
	if PromptPlanID(n.Prompt()) != "plan" {
		t.Fatal("lost plan identity")
	}
}

func TestFollowUpGuidanceUsesOnlyCurrentResultsAndSurvivesBudget(t *testing.T) {
	b := NewNotice("group")
	b.AddTask(&backgroundstate.Task{ID: "old", Status: "completed", AttemptID: "previous", ReviewComplete: true, Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Checks: []protocol.TaskReviewCheck{{Status: "failed"}}}}})
	b.AddResult(&backgroundstate.Task{ID: "stopped", Status: "interrupted", ReviewComplete: true, Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: "continue", VerificationGaps: []string{"missing"}}}})
	interrupted := Notice{Results: []Result{{ID: "stopped", Status: "interrupted"}}}
	if got := b.followUpGuidance(); got != interrupted.followUpGuidance() {
		t.Fatalf("old or stopped work triggered repair: %s", got)
	}
	b.remaining = 0
	for _, outcome := range []string{"continue", "decision", "blocked"} {
		task := &backgroundstate.Task{ID: outcome, AttemptID: "attempt", ResultRef: "ref-" + outcome, Status: "partial", ReviewComplete: true, Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: outcome, NextAction: "untrusted worker text", Unfinished: []string{"remaining"}, Checks: []protocol.TaskReviewCheck{{Status: "blocked"}}}}}
		b.AddResult(task)
		r := b.Results[len(b.Results)-1]
		if r.HandoffOutcome != outcome || r.Review != nil || r.ReviewComplete || r.ReadResult == nil || r.ReadResult.Ref != task.ResultRef || r.Evidence.Blocked != 1 {
			t.Fatalf("lost bounded handoff: %+v", r)
		}
	}
	guidance := b.followUpGuidance()
	slices.Reverse(b.Results)
	if b.followUpGuidance() != guidance {
		t.Fatal("worker order changed the guidance")
	}
	text := b.Prompt()
	for _, hint := range []string{"Run focused checks directly", "task_result", `"handoff_outcome":"continue"`, `"handoff_outcome":"blocked"`, `"handoff_outcome":"decision"`} {
		if strings.Count(text, hint) != 1 {
			t.Fatalf("guidance %q missing or duplicated: %s", hint, text)
		}
	}
	if strings.Contains(text, "untrusted worker text") || PromptPlanID(text) != "group" {
		t.Fatal("worker text escaped budget or plan identity lost")
	}
}

func TestIsolatedFileGuidanceSurvivesTruncationWithoutClaimingIntegration(t *testing.T) {
	for _, isolation := range []string{"worktree", "snapshot", "shared"} {
		b := NewNotice("demand")
		b.remaining = 0
		b.AddResult(&backgroundstate.Task{ID: "worker", AttemptID: "attempt", Status: "completed", Isolation: isolation, ReviewComplete: true, Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: "complete", Files: []string{"report.txt"}}}})
		if strings.Contains(b.Prompt(), "worktree_diff") != (isolation != "shared") {
			t.Fatalf("wrong review guidance for %s", isolation)
		}
	}
}

func TestResumeHintUsesCurrentTaskNotAttempt(t *testing.T) {
	for _, outcome := range []string{"continue", "decision", "blocked", "complete"} {
		b := NewNotice("plan")
		b.remaining = 0
		b.AddResult(&backgroundstate.Task{ID: "task", AttemptID: "attempt", Status: "partial", Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: outcome}}})
		if (b.Results[0].ResumeID == "task") != (outcome == "continue") || strings.Contains(b.Prompt(), `"resume_id":"task"`) != (outcome == "continue") {
			t.Fatal(b.Results)
		}
	}
}

func TestNoticeOnlyAdvertisesDeliveredFormat(t *testing.T) {
	for _, tc := range []struct {
		name string
		task backgroundstate.Task
		want string
	}{
		{"structured with clipped text fallback", backgroundstate.Task{Review: &protocol.TaskReview{}, ReviewComplete: true, ResultTruncated: true}, "review_complete"},
		{"plain text", backgroundstate.Task{Result: "done"}, "result_complete"},
		{"partial review", backgroundstate.Task{Review: &protocol.TaskReview{}}, "read_result"},
		{"partial text", backgroundstate.Task{Result: "prefix", ResultTruncated: true}, "read_result"},
		{"oversized review", backgroundstate.Task{Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Summary: strings.Repeat("x", structuredReviewBudget+1)}}, ReviewComplete: true}, "read_result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.task.ID, tc.task.AttemptID, tc.task.ResultRef = "worker", "attempt", "pinned"
			b := NewNotice("plan")
			b.AddResult(&tc.task)
			prompt := b.Prompt()
			header := prompt[:strings.LastIndexByte(prompt, '\n')+1]
			if strings.Contains(header, "task_result") != (tc.want == "read_result") {
				t.Fatalf("read instructions disagree with delivered format: %s", header)
			}
			wire := prompt[len(header):]
			for _, key := range []string{"review_complete", "result_complete", "read_result"} {
				if strings.Contains(wire, `"`+key+`":`) != (key == tc.want) {
					t.Fatalf("unexpected format: %s", wire)
				}
			}
			if tc.task.Review != nil && strings.Contains(wire, "result_truncated") {
				t.Fatal("text clipping leaked into structured report")
			}
			if read := b.Results[0].ReadResult; tc.want == "read_result" && (read == nil || read.AttemptID != "attempt" || read.Ref != "pinned") {
				t.Fatal("read request must identify the pinned attempt")
			}
			if PromptPlanID(prompt) != "plan" || strings.Count(wire, "pinned") != 1 {
				t.Fatal(wire)
			}
		})
	}
}

func TestCloseoutGuidanceWaitsForWorkersAndReviews(t *testing.T) {
	for _, tc := range []struct {
		tasks, reviews int
		close          bool
	}{{0, 0, true}, {1, 0, false}, {0, 1, false}} {
		n := Notice{Results: []Result{{Status: "completed", Evidence: protocol.ReportedEvidence{Failed: 1}}}, PendingTasks: tc.tasks, PendingReviews: tc.reviews}
		got := n.Prompt()
		if strings.Contains(got, "optional polish") != tc.close || !strings.Contains(got, "missing verification") || !strings.Contains(got, "Run focused checks directly") {
			t.Fatalf("pending %d/%d: %s", tc.tasks, tc.reviews, got)
		}
	}
}

func TestCompletedSharedReportKeepsQuotesWithoutDemandingSeparateIntegration(t *testing.T) {
	b := NewNotice("group")
	line := "    return value  "
	b.AddResult(&backgroundstate.Task{ID: "owner", AttemptID: "one", Status: "completed", Isolation: "shared", ReviewComplete: true, Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Summary: "done", Outcome: "complete", Files: []string{"module.py"}, Evidence: []string{line}}}})
	text := b.Prompt()
	if strings.Contains(text, "Confirm integration separately") || strings.Contains(text, "/worktree") || !strings.Contains(text, line) || !strings.Contains(text, "owner checks") {
		t.Fatal(text)
	}
}

func TestPartialTextNeedsCoordinatorReview(t *testing.T) {
	for _, size := range []int{10, 50000} {
		b := NewNotice("group")
		b.AddResult(&backgroundstate.Task{ID: "task", AttemptID: "attempt", ResultRef: "saved", Status: "partial", Result: strings.Repeat("x", size)})
		if r := b.Results[0]; r.Status != "partial" || r.ResumeID != "" || (r.ReadResult == nil && r.Result == "") {
			t.Fatal("partial report unavailable or offered for automatic retry")
		}
	}
}

func TestDeliveryGuidanceFollowsCurrentPlan(t *testing.T) {
	for _, tc := range []struct {
		name           string
		tasks, reviews int
	}{
		{"settled", 0, 0}, {"worker pending", 1, 0}, {"notification pending", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := Notice{GroupID: "this-plan", PendingTasks: tc.tasks, PendingReviews: tc.reviews,
				Results: []Result{{ID: "done", Status: "completed", Result: "verified"}}}
			prompt := n.Prompt()
			header := prompt[:strings.LastIndexByte(prompt, '\n')+1]
			if strings.Contains(header, "pending_tasks") || strings.Contains(header, "pending_reviews") || !strings.Contains(header, "Omit plan_id") {
				t.Fatalf("notice asks the model to reconstruct plan state: %s", header)
			}
			t.Logf("instruction bytes=%d", len(header))
			settled := tc.tasks+tc.reviews == 0
			if strings.Contains(prompt, "deliver its full answer now") != settled ||
				strings.Contains(prompt, "Report only material progress") == settled ||
				strings.Contains(prompt, "yield for missing dependencies") == settled ||
				PromptPlanID(prompt) != "this-plan" {
				t.Fatal(prompt)
			}
		})
	}
}

func TestNoticePreservesAccompanyingTextOrRequestsFullReport(t *testing.T) {
	for _, body := range []string{"full findings", strings.Repeat("证据", 2000)} {
		report := protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: "complete", Summary: "short", AccompanyingText: body}}
		preview, complete := ReviewPreview(report)
		b := NewNotice("group")
		b.AddResult(&backgroundstate.Task{ID: "task", AttemptID: "attempt", ResultRef: "saved", Status: "completed", Review: preview, ReviewComplete: complete})
		got := b.Results[0]
		if len(body) < structuredReviewBudget {
			if !got.ReviewComplete || got.Review == nil || got.Review.AccompanyingText != body || got.Review.Summary != "short" || got.ReadResult != nil {
				t.Fatalf("missing submission text: %+v", got)
			}
		} else if got.ReviewComplete || got.ReadResult == nil || got.ReadResult.Ref != "saved" {
			t.Fatalf("missing read for oversized answer: %+v", got)
		}
	}
}

func TestContinueGuidanceRequiresOfferedResumeID(t *testing.T) {
	for _, attempt := range []string{"", "a2"} {
		b := NewNotice("group")
		task := &backgroundstate.Task{ID: "task", Status: "partial", AttemptID: attempt, AttemptSeq: 2, Review: &protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: "continue", Unfinished: []string{"todo"}}}}
		if attempt != "" {
			task.Issues = backgroundstate.IssueHistory{AttemptID: attempt, Sequence: 2, Count: 2}
		}
		b.AddResult(task)
		hint := b.followUpGuidance()
		if b.Results[0].ResumeID != "" || strings.Contains(hint, "resume_id") || b.Results[0].Review == nil || b.Results[0].Review.Outcome != "continue" {
			t.Errorf("attempt %q was offered a retry without an ID", attempt)
		}
	}
}

func TestSkippedReviewLeavesBudgetForExactFit(t *testing.T) {
	small := protocol.TaskReview{TaskReport: protocol.TaskReport{Summary: "ok"}}
	_, _, size := reviewPreview(small)
	b := NewNotice("group")
	b.remaining = size
	large := protocol.TaskReview{TaskReport: protocol.TaskReport{Summary: "too large", Outcome: "continue", Files: []string{"main.go"}}}
	b.AddResult(&backgroundstate.Task{ID: "large", AttemptID: "first", Status: "partial", Review: &large, ReviewComplete: true, ResultRef: "saved"})
	got := b.Results[0]
	if b.remaining != size || got.Review != nil || got.HandoffOutcome != "continue" || got.Evidence.Files != 1 || got.ReadResult == nil || got.ReadResult.Ref != "saved" || got.ReadResult.AttemptID != "first" {
		t.Fatalf("skipped review: %+v, remaining %d", got, b.remaining)
	}
	b.AddResult(&backgroundstate.Task{ID: "small", AttemptID: "second", Status: "completed", Review: &small, ReviewComplete: true})
	got = b.Results[1]
	if b.remaining != 0 || !got.ReviewComplete || got.Review == nil || got.Review.Summary != "ok" || got.ReadResult != nil {
		t.Fatalf("exact fit: %+v, remaining %d", got, b.remaining)
	}
}

func BenchmarkExhaustedNotice(b *testing.B) {
	r := &protocol.TaskReview{TaskReport: protocol.TaskReport{Summary: strings.Repeat("a", 4000), Checks: make([]protocol.TaskReviewCheck, 24)}}
	task := backgroundstate.Task{ID: "worker", AttemptID: "one", Status: "partial", Review: r, ReviewComplete: true, ResultRef: "ref"}
	b.ReportAllocs()
	for b.Loop() {
		n := NewNotice("plan")
		n.remaining = 0
		n.AddResult(&task)
	}
}

func TestCompleteReportOverridesStaleCounts(t *testing.T) {
	task := &backgroundstate.Task{ID: "worker", Status: "completed", AttemptID: "new", ReviewComplete: true,
		Evidence: protocol.ReportedEvidence{Passed: 1, Files: 2},
		Review:   &protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: "complete", Checks: []protocol.TaskReviewCheck{{Status: "failed"}}}}}
	want := protocol.ReportedEvidence{Failed: 1}
	for _, budget := range []int{noticeBudget, 0} {
		b := NewNotice("plan")
		b.remaining = budget
		b.AddResult(task)
		b.AddTask(task)
		if got := task.ReportPreview(); got.Evidence != want || got.ReportedFileCount != 0 || b.GroupReview.ReportedEvidence != want || !strings.Contains(b.Prompt(), "missing verification") {
			t.Errorf("budget=%d preview=%+v group=%+v", budget, got.Evidence, b.GroupReview.ReportedEvidence)
		}
	}
	task.ReviewComplete = false
	if got := task.ReportPreview().Evidence; got != task.Evidence {
		t.Errorf("incomplete preview lost saved counts: %+v", got)
	}
}

func TestNoticeKeepsObservedEditsWithoutReportedFiles(t *testing.T) {
	for _, budget := range []int{noticeBudget, 0} {
		b := NewNotice("group")
		b.remaining = budget
		stats := protocol.WorktreeChanges{State: "changed", Files: 3}
		if budget == 0 {
			stats.State = "pending" // saved before the state was renamed
		}
		b.AddResult(&backgroundstate.Task{ID: "worker", Status: "completed", Isolation: "worktree", ReviewComplete: true, Review: &protocol.TaskReview{WorktreeChanges: stats, TaskReport: protocol.TaskReport{Outcome: "complete"}}})
		got := b.Results[0]
		if got.Review != nil && got.Review.WorktreeChanges != stats || got.Review == nil && got.WorktreeChanges != stats || !strings.Contains(b.Prompt(), "worktree_diff") {
			t.Fatalf("lost observed edits at budget %d: %+v", budget, got)
		}
	}
}
