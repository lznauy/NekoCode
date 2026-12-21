package result

import (
	"encoding/json"
	"strings"

	"nekocode/protocol"
	backgroundstate "nekocode/runtime/internal/background/state"
)

// Bound the combined reports, rather than silently reducing every report to a
// short preview. Ordinary reports arrive intact even when workers finish apart.
const noticeBudget = 64 << 10

type Result struct {
	WorktreeChanges protocol.WorktreeChanges  `json:"worktree_changes,omitzero"`
	ResumeID        string                    `json:"resume_id,omitempty"`
	HandoffOutcome  string                    `json:"handoff_outcome,omitempty"`
	Evidence        protocol.ReportedEvidence `json:"reported_evidence,omitzero"`

	SameIssuesAttempts int                  `json:"same_issues_attempts,omitempty"`
	ResultRef          string               `json:"result_ref,omitempty"`
	ID                 string               `json:"id"`
	Title              string               `json:"title"`
	Status             string               `json:"status"`
	AttemptID          string               `json:"attempt_id,omitempty"`
	AttemptSeq         int                  `json:"attempt_seq,omitempty"`
	Isolation          string               `json:"isolation,omitempty"`
	Error              string               `json:"error,omitempty"`
	Result             string               `json:"result,omitempty"`
	ResultTruncated    bool                 `json:"result_truncated,omitempty"`
	Review             *protocol.TaskReview `json:"review,omitempty"`
	ReviewComplete     bool                 `json:"review_complete,omitempty"`
	ResultComplete     bool                 `json:"result_complete,omitempty"`
	ReadResult         *readRequest         `json:"read_result,omitempty"`
}

type readRequest struct {
	Ref       string `json:"result_ref,omitempty"`
	ID        string `json:"id"`
	AttemptID string `json:"attempt_id,omitempty"`
}

type Task struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	AttemptID string `json:"attempt_id,omitempty"`
	Delivery  string `json:"delivery,omitempty"`
}

type Notice struct {
	GroupReview    *protocol.GroupReview `json:"group_review,omitempty"`
	GroupID        string                `json:"plan_id,omitempty"`
	Results        []Result              `json:"results"`
	GroupTasks     []Task                `json:"group_tasks"`
	PendingTasks   int                   `json:"pending_tasks"`
	PendingReviews int                   `json:"pending_reviews"`
}

// NoticeBuilder projects the selected results and the group's inventory into one notification.
type NoticeBuilder struct {
	Notice
	remaining int
	included  map[string]bool
}

func NewNotice(group string) *NoticeBuilder {
	return &NoticeBuilder{Notice: Notice{GroupID: group, Results: []Result{}, GroupTasks: []Task{}}, remaining: noticeBudget, included: make(map[string]bool)}
}

func (b *NoticeBuilder) AddResult(task *backgroundstate.Task) {
	result := Result{
		ID: task.ID, Title: task.Title, Status: task.Status, Error: task.Error,
		AttemptID: task.AttemptID, AttemptSeq: task.AttemptSeq, Isolation: task.Isolation,
		SameIssuesAttempts: task.SameIssuesAttempts(),
	}
	b.included[task.ID] = true
	if task.Review != nil {
		b.addReview(&result, task)
	} else {
		result.Result = protocol.SubagentTextPreview(task.Result, b.remaining)
		// Older receipts can carry only the marker appended by BoundedText.
		legacyPreview := len(task.Result) > TextLimit && strings.HasSuffix(task.Result, truncatedSuffix)
		result.ResultTruncated = task.ResultTruncated || len(result.Result) < len(task.Result) || legacyPreview
		result.ResultComplete = !result.ResultTruncated
		b.remaining -= len(result.Result)
	}
	// Expose the immutable handle once. A complete handoff can be shared
	// directly without forcing another read merely to discover its reference.
	if result.ResultComplete || result.ReviewComplete {
		result.ResultRef = task.ResultRef
	} else {
		result.ReadResult = &readRequest{Ref: task.ResultRef, ID: result.ID, AttemptID: result.AttemptID}
	}
	b.Results = append(b.Results, result)
}

// Only charge the budget for a delivered preview. Even when it is exhausted,
// preserve the outcome and evidence needed to coordinate the pinned attempt.
func (b *NoticeBuilder) addReview(result *Result, task *backgroundstate.Task) {
	if task.Status == "partial" && task.Review.Outcome == "continue" && task.AttemptID != "" && !protocol.RepeatedIssues(result.SameIssuesAttempts) {
		result.ResumeID = task.ID
	}
	if b.remaining > 0 {
		preview, complete, size := reviewPreview(*task.Review)
		if size <= b.remaining {
			result.Review = preview
			result.ReviewComplete = complete && task.ReviewComplete
			b.remaining -= size
		}
	}
	if result.Review == nil {
		result.WorktreeChanges = task.Review.WorktreeChanges
		result.HandoffOutcome = task.Review.Outcome
	}
	if !result.ReviewComplete {
		result.Evidence = task.EvidenceCounts()
	}
}

func (b *NoticeBuilder) AddTask(task *backgroundstate.Task) {
	activity := task.Activity()
	delivery := activity.DeliveryStatus()
	// Results already carry the current task, attempt and status. Keep
	// them in totals but do not send their inventory rows a second time.
	included := b.included[task.ID]
	if included {
		delivery = ""
	}
	if b.GroupID != "" {
		if b.GroupReview == nil {
			b.GroupReview = &protocol.GroupReview{GroupID: b.GroupID}
		}
		b.GroupReview.AddTask(task.Status, delivery, task.Isolation, task.EvidenceCounts())
	}
	if included {
		return
	}
	b.GroupTasks = append(b.GroupTasks, Task{ID: task.ID, Title: task.Title, Status: task.Status, AttemptID: task.AttemptID, Delivery: delivery})
	if protocol.TaskActive(task.Status) {
		b.PendingTasks++
	} else if activity.AwaitingNotification() {
		b.PendingReviews++
	}
}

// Detailed coordination rules live in the mode policy; this notice only
// explains the per-delivery data and its evidence limits.
const noticeHeader = "[Background task results]\n"

// Coordination gives the agent the same plan snapshot used by Prompt.
func (notice Notice) Coordination() protocol.Coordination {
	return protocol.Coordination{
		Notification: true, GroupID: notice.GroupID,
		PendingTasks: notice.PendingTasks, PendingReviews: notice.PendingReviews,
	}
}

// Add only cues relevant to the newly delivered attempts. Older sibling
// failures in the inventory must not trigger another repair on each notice.
func (notice Notice) followUpGuidance() string {
	// Each cue occupies one slot, so order and deduplication are independent
	// of the number and arrival order of the workers.
	var preview, isolatedFiles, repeated, verify, interrupted string
	for i := range notice.Results {
		r := &notice.Results[i]
		if r.ReadResult != nil {
			preview = "Only read_result signals a partial preview. Pass its arguments to task_result if needed.\n"
		}
		switch r.Status {
		case "interrupted":
			interrupted = "If the user asks to continue an interrupted task, verify authorization and check for resumable saved context before using its task ID as resume_id.\n"
			continue
		case "completed", "partial":
		default:
			continue
		}

		evidence := r.Evidence
		if r.ReviewComplete && r.Review != nil {
			evidence = r.Review.EvidenceCounts()
		}
		changes := r.WorktreeChanges
		if r.Review != nil {
			changes = r.Review.WorktreeChanges
		}
		if changes.State == "changed" || changes.State == "pending" || changes.State == "unknown" || changes.State == "" && evidence.HasIsolatedFiles(r.Isolation) {
			isolatedFiles = "Review changes with worktree_diff. Pass the same task_id or ordered task_ids and patch_id to worktree_apply. For a subset, review that subset again first. Keep applied files, resolve conflicts and verify in the parent workspace.\n"
		}
		if protocol.RepeatedIssues(r.SameIssuesAttempts) {
			repeated = "Repeated check issues. Compare new evidence before retrying.\n"
		}
		if evidence.HasVerificationGaps() {
			verify = "Check failed or missing verification against the request. Run focused checks directly on the integrated result when possible.\n"
		}
	}
	return preview + isolatedFiles + repeated + verify + interrupted
}

func (notice Notice) Prompt() string {
	text := noticeHeader
	if notice.GroupID != "" {
		text += "Omit plan_id on todo_update changes for this plan. "
	}
	text += "Keep relevant failed or missing checks and limitations in the requested format.\n"
	if notice.Coordination().HasPending() {
		text += "This plan still has pending work. Review available results, then yield for missing dependencies. Report only material progress.\n"
	} else if len(notice.Results) > 0 {
		text += "Compare owner checks with the request. Skip optional polish. If satisfied, close this plan and deliver its full answer now, even while other plans run.\n"
	}
	text += notice.followUpGuidance()
	data, _ := json.Marshal(struct {
		Notice
		Review *protocol.PlanReview `json:"group_review,omitempty"`
	}{notice, notice.GroupReview.ForModel()})
	return text + string(data)
}

// PromptPlanID reads the structured trailer of a persisted completion notice.
// Callers must first establish that the message came from the runtime.
func PromptPlanID(prompt string) string {
	if !strings.HasPrefix(prompt, noticeHeader) {
		return ""
	}
	prompt = strings.TrimSpace(prompt)
	var trailer struct {
		PlanID string `json:"plan_id"`
	}
	if json.Unmarshal([]byte(prompt[strings.LastIndexByte(prompt, '\n')+1:]), &trailer) != nil {
		return ""
	}
	return trailer.PlanID
}
