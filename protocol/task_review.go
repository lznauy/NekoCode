package protocol

import "slices"

// TaskReview is worker-reported evidence, not a host-certified verdict. The
// canonical full report remains in the task attempt; this is its structured
// handoff for coordination. It never grants execution or file permissions.
type TaskReview struct {
	TaskReport
	// Workspace metadata is supplied by the host, independently of worker claims.
	WorktreeChanges WorktreeChanges `json:"worktree_changes,omitzero"`
	WorkspaceKind   string          `json:"workspace_kind,omitempty"`
	WorkspacePath   string          `json:"workspace_path,omitempty"`
	WorkspaceBase   string          `json:"workspace_base,omitempty"`
	SourceHead      string          `json:"source_head,omitempty"`
}

// TaskReport is the worker-owned handoff shared by execution and coordination.
type TaskReport struct {
	// Outcome and NextAction describe scheduling needs, never task-specific quality.
	Outcome    string `json:"outcome"`
	NextAction string `json:"next_action,omitempty"`

	Summary string `json:"summary"`
	// AccompanyingText preserves distinct assistant text from the submission turn.
	AccompanyingText string            `json:"accompanying_text,omitempty"`
	Evidence         []string          `json:"evidence"`
	EvidenceIDs      []string          `json:"evidence_ids,omitempty"`
	Files            []string          `json:"files"`
	Verification     string            `json:"verification"`
	Checks           []TaskReviewCheck `json:"checks"`
	VerificationGaps []string          `json:"verification_gaps,omitempty"`
	Unfinished       []string          `json:"unfinished"`
	Risks            []string          `json:"risks"`
}

type TaskReviewCheck struct {
	Name        string   `json:"name"`
	Method      string   `json:"method,omitempty"`
	Status      string   `json:"status"`
	Evidence    string   `json:"evidence"`
	Entrypoint  string   `json:"entrypoint"`
	Scope       string   `json:"scope"`
	Limitations []string `json:"limitations"`
}

func (review *TaskReview) Clone() *TaskReview {
	if review == nil {
		return nil
	}
	copy := *review
	copy.TaskReport = review.TaskReport.Clone()
	return &copy
}

// Clone detaches all worker-owned slices before a report crosses an execution boundary.
func (review TaskReport) Clone() TaskReport {
	copy := review
	copy.Evidence = slices.Clone(review.Evidence)
	copy.EvidenceIDs = slices.Clone(review.EvidenceIDs)
	copy.Files = slices.Clone(review.Files)
	copy.Unfinished = slices.Clone(review.Unfinished)
	copy.VerificationGaps = slices.Clone(review.VerificationGaps)
	copy.Risks = slices.Clone(review.Risks)
	copy.Checks = slices.Clone(review.Checks)
	for i := range copy.Checks {
		copy.Checks[i].Limitations = slices.Clone(copy.Checks[i].Limitations)
	}
	return copy
}
