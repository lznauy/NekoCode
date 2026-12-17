package protocol

// ReportedEvidence counts worker claims from one canonical handoff.
// Counts do not certify a check or establish workspace integration.
type ReportedEvidence struct {
	Files      int `json:"files,omitempty"`
	Passed     int `json:"passed,omitempty"`
	Failed     int `json:"failed,omitempty"`
	Blocked    int `json:"blocked,omitempty"`
	NotRun     int `json:"not_run,omitempty"`
	Unknown    int `json:"unknown,omitempty"`
	Gaps       int `json:"gaps,omitempty"`
	Risks      int `json:"risks,omitempty"`
	Unfinished int `json:"unfinished,omitempty"`
}

func (r *TaskReport) EvidenceCounts() ReportedEvidence {
	e := ReportedEvidence{Files: len(r.Files), Gaps: len(r.VerificationGaps), Risks: len(r.Risks), Unfinished: len(r.Unfinished)}
	for _, check := range r.Checks {
		switch check.Status {
		case "passed":
			e.Passed++
		case "failed":
			e.Failed++
		case "blocked":
			e.Blocked++
		case "not_run":
			e.NotRun++
		default:
			e.Unknown++
		}
	}
	return e
}

func (e ReportedEvidence) Checks() int { return e.Passed + e.Failed + e.Blocked + e.NotRun + e.Unknown }

func (e ReportedEvidence) HasVerificationGaps() bool {
	return e.Failed+e.Blocked+e.NotRun+e.Unknown+e.Gaps > 0
}

func (e ReportedEvidence) HasIsolatedFiles(isolation string) bool {
	return e.Files > 0 && (isolation == "worktree" || isolation == "snapshot")
}

// GroupReview covers all visible tasks in a single group before filtering and
// paging. Files are reported entries, including repeats across attempts of
// different tasks. Only the current attempt of each task contributes.
type GroupReview struct {
	GroupID           string `json:"group_id"`
	Tasks             int    `json:"tasks"`
	Active            int    `json:"active,omitempty"`
	Incomplete        int    `json:"incomplete,omitempty"`
	PendingDelivery   int    `json:"pending_delivery,omitempty"`
	FailedDelivery    int    `json:"failed_delivery,omitempty"`
	WithoutChecks     int    `json:"without_checks,omitempty"`
	IsolatedFileTasks int    `json:"isolated_file_tasks,omitempty"`
	ReportedEvidence
}

// TaskReviewOpen groups unclaimed and claimed reports for display and counts.
// Only the scheduler decides when a particular attempt can resume.
func TaskReviewOpen(delivery string) bool {
	return delivery == "pending" || delivery == "claimed"
}

// AddTask counts a visible task once, before pagination. An active task may
// still carry a historical report, which cannot contribute to this attempt.
func (g *GroupReview) AddTask(status, delivery, isolation string, e ReportedEvidence) {
	g.Tasks++
	if TaskActive(status) {
		g.Active++
		return
	}
	if status != "completed" {
		g.Incomplete++
	}
	switch {
	case TaskReviewOpen(delivery):
		g.PendingDelivery++
	case delivery == "failed":
		g.FailedDelivery++
	}
	if (status == "completed" || status == "partial") && e.Checks() == 0 {
		g.WithoutChecks++
	}
	if e.HasIsolatedFiles(isolation) {
		g.IsolatedFileTasks++
	}
	g.Files += e.Files
	g.Passed += e.Passed
	g.Failed += e.Failed
	g.Blocked += e.Blocked
	g.NotRun += e.NotRun
	g.Unknown += e.Unknown
	g.Gaps += e.Gaps
	g.Risks += e.Risks
	g.Unfinished += e.Unfinished
}

// PlanReview is the model-facing spelling of a group review. The shallow
// group_id field hides the transport key without changing stored or API data.
type PlanReview struct {
	*GroupReview
	PlanID   string `json:"plan_id"`
	LegacyID string `json:"group_id,omitempty"`
}

func (g *GroupReview) ForModel() *PlanReview {
	if g == nil {
		return nil
	}
	return &PlanReview{GroupReview: g, PlanID: g.GroupID}
}

// RepeatedIssues reports whether consecutive attempts require a repeat warning.
// The scheduler validates the identity and adjacency of those attempts.
func RepeatedIssues(attempts int) bool { return attempts >= 2 }

// TaskReportVisible excludes archived results while a new attempt is active
// or when a submission ended before it started an attempt.
func TaskReportVisible(status string, beforeAttempt bool) bool {
	return !beforeAttempt && !TaskActive(status)
}

// AttemptReport is the bounded preview owned by a single execution.
// Copy or discard it as a unit when the selected attempt changes.
type AttemptReport struct {
	SameIssuesAttempts int              `json:"same_issues_attempts,omitempty"`
	Evidence           ReportedEvidence `json:"reported_evidence,omitzero"`
	HandoffOutcome     string           `json:"handoff_outcome,omitempty"`
	NextAction         string           `json:"next_action,omitempty"`
	ResultRef          string           `json:"result_ref,omitempty"`
	ReportedFiles      []string         `json:"reported_files,omitempty"`
	ReportedFileCount  int              `json:"reported_file_count,omitempty"`
}
