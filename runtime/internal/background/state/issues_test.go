package state

import (
	"nekocode/protocol"
	"testing"
)

func TestIssueComparisonTracksScopeAndAdjacentAttempts(t *testing.T) {
	r := &protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: "continue", Unfinished: []string{"finish A", "finish B"}, VerificationGaps: []string{"missing fixture"}, Checks: []protocol.TaskReviewCheck{{Name: "build", Status: "failed", Scope: "src/a", Evidence: "log1"}}}}
	first := IssueDigest(r)
	r.Summary = "new progress"
	r.Checks[0].Evidence = "log2"
	r.Unfinished = []string{"finish B", "finish A", "finish B"}
	if first == "" || first != IssueDigest(r) {
		t.Fatal("order, duplicates or logs changed the open issues")
	}
	r.Checks[0].Scope = "src/b"
	if first == IssueDigest(r) {
		t.Fatal("distinct scopes conflated")
	}
	row := Task{Review: r, Status: "partial", AttemptID: "A", AttemptSeq: 1}
	row.RecordIssues(first)
	row.AttemptID, row.AttemptSeq = "B", 2
	row.RecordIssues(first)
	row.RecordIssues(first)
	if row.SameIssuesAttempts() != 2 {
		t.Fatalf("replaying a receipt changed count: %+v", row.Issues)
	}
	row.AttemptID, row.AttemptSeq = "C", 3
	if row.SameIssuesAttempts() != 0 {
		t.Fatal("prior count leaked to new attempt")
	}
	row.RecordIssues(IssueDigest(r))
	if row.SameIssuesAttempts() != 0 {
		t.Fatal("retained previous scope")
	}
	row.AttemptID, row.AttemptSeq = "D", 5
	row.RecordIssues(IssueDigest(r))
	if row.SameIssuesAttempts() != 0 {
		t.Fatal("bridged missing attempt")
	}
	row.Status = "interrupted"
	row.RecordIssues(first)
	if row.Issues != (IssueHistory{}) {
		t.Fatal("interrupted attempt left a comparison point")
	}
}

func TestProseDoesNotEstablishRepeatedChecks(t *testing.T) {
	r := &protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: "continue", Unfinished: []string{"pending"}, VerificationGaps: []string{"missing"}}}
	if IssueDigest(r) != "" {
		t.Fatal("compared prose")
	}
}

func TestUnboundIssueHistoryIsNotCurrent(t *testing.T) {
	task := Task{Status: "partial", Review: &protocol.TaskReview{}, Issues: IssueHistory{Count: 2}}
	if task.SameIssuesAttempts() != 0 {
		t.Fatal("unbound history became a repeat warning")
	}
}
