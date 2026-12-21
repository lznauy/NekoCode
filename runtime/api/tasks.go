package api

import (
	"errors"
	"fmt"
	"iter"
	"strings"
	"time"

	"nekocode/protocol"
)

// SubagentSummary is a bounded task projection shared by all UI adapters.
type SubagentSummary struct {
	// Nonzero only for a local request row. It has no executable task ID.
	GroupSize  int      `json:"-"`
	GroupDone  int      `json:"-"`
	GroupTitle string   `json:"-"` // Local demand preview, never exposed to remote consumers.
	After      []string `json:"-"` // Local task browser links, scoped to the current admission.
	protocol.AttemptReport
	Attention  string `json:"attention,omitempty"`
	GroupID    string `json:"group_id,omitempty"`
	Background bool   `json:"background,omitempty"`
	// BeforeAttempt marks a submission that has not started an execution.
	// LatestAttempt can still identify an earlier execution in its history.
	BeforeAttempt       bool                    `json:"before_attempt,omitempty"`
	Owner               protocol.RoleIdentity   `json:"-"`
	QueueReason         string                  `json:"queue_reason,omitempty"`
	SchedulingNote      string                  `json:"scheduling_note,omitempty"`
	Delivery            string                  `json:"delivery,omitempty"`
	DeliveryAttempts    int                     `json:"delivery_attempts,omitempty"`
	DeliveryError       string                  `json:"delivery_error,omitempty"`
	PendingInstructions int                     `json:"pending_instructions,omitempty"`
	BackgroundTokens    int                     `json:"background_tokens,omitempty"`
	Notified            bool                    `json:"notified"`
	WorkspaceKind       string                  `json:"workspace_kind,omitempty"`
	Isolation           string                  `json:"isolation,omitempty"`
	Recorded            bool                    `json:"recorded"`
	Title               string                  `json:"title,omitempty"`
	ID                  string                  `json:"id"`
	SessionID           string                  `json:"session_id"`
	Profile             string                  `json:"profile"`
	Skills              []string                `json:"skills,omitempty"`
	Prompt              string                  `json:"prompt"`
	Status              string                  `json:"status"`
	Phase               string                  `json:"phase,omitempty"`
	Result              string                  `json:"result,omitempty"`
	Error               string                  `json:"error,omitempty"`
	RunCount            int                     `json:"run_count"`
	TranscriptSeq       int                     `json:"transcript_seq"`
	CreatedAt           time.Time               `json:"created_at"`
	UpdatedAt           time.Time               `json:"updated_at"`
	LatestAttempt       *SubagentAttemptSummary `json:"latest_attempt,omitempty"`
}

// AwaitingInteraction reports whether this task is waiting for an approval or answer.
func (s SubagentSummary) AwaitingInteraction() bool {
	return protocol.TaskAwaitingInteraction(s.Status)
}

type SubagentAttemptSummary struct {
	Summary         protocol.RunSummary `json:"summary"`
	ID              string              `json:"id"`
	Seq             int                 `json:"seq"`
	Prompt          string              `json:"prompt"`
	Status          string              `json:"status"`
	Result          string              `json:"result,omitempty"`
	StartedAt       time.Time           `json:"started_at"`
	EndedAt         time.Time           `json:"ended_at,omitempty"`
	TranscriptStart int                 `json:"transcript_start"`
	TranscriptEnd   int                 `json:"transcript_end"`
	TotalTokens     int                 `json:"total_tokens,omitempty"`
	CacheHitTokens  int                 `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens int                 `json:"cache_miss_tokens,omitempty"`
	ToolUseCount    int                 `json:"tool_use_count,omitempty"`
	DurationMs      int64               `json:"duration_ms,omitempty"`
	ContextTokens   int                 `json:"context_tokens,omitempty"`
	ContextWindow   int                 `json:"context_window,omitempty"`
}

type SubagentFilter struct {
	GroupRequests bool `json:"-"` // Local task browser, before pagination.
	// Keep an open detail current when its task leaves the attention list.
	DetailSessionID  string                 `json:"-"`
	DetailTaskID     string                 `json:"-"`
	AttentionOnly    bool                   `json:"attention_only,omitempty"`
	GroupID          string                 `json:"group_id,omitempty"`
	RoleScope        protocol.TaskRoleScope `json:"-"`
	AllSessions      bool                   `json:"all_sessions,omitempty"`
	PrioritizeActive bool                   `json:"prioritize_active,omitempty"`
	SessionID        string                 `json:"session_id,omitempty"`
	Query            string                 `json:"query,omitempty"`
	Status           string                 `json:"status,omitempty"`
	Offset           int                    `json:"offset"`
	Limit            int                    `json:"limit"`
}

type SubagentPage struct {
	GroupReview    *protocol.GroupReview `json:"group_review,omitempty"`
	ResolvedDetail *SubagentSummary      `json:"-"`
	Items          []SubagentSummary     `json:"items"`
	SessionID      string                `json:"session_id"`
	Total          int                   `json:"total"`
	NextOffset     int                   `json:"next_offset"`
	HasMore        bool                  `json:"has_more"`
}

// ErrTaskPagePastEnd accompanies an empty page with the current result count.
var ErrTaskPagePastEnd = errors.New("subagent offset exceeds result count")

type SubagentAttemptPage struct {
	SessionID  string                   `json:"session_id"`
	SubagentID string                   `json:"subagent_id"`
	Attempts   []SubagentAttemptSummary `json:"attempts"`
	Before     int                      `json:"before"`
	End        int                      `json:"end"`
	Total      int                      `json:"total"`
	HasMore    bool                     `json:"has_more"`
}

type SubagentToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Records preserve chronological model/tool messages, including read/search
// calls normally omitted by the main conversation's final display projection.
type SubagentRecord struct {
	RuntimeEvent     bool               `json:"runtime_event,omitempty"`
	Sequence         int                `json:"sequence,omitempty"`
	ContextOnly      bool               `json:"context_only,omitempty"`
	Role             string             `json:"role"`
	Content          string             `json:"content"`
	Reasoning        string             `json:"reasoning,omitempty"`
	ToolCalls        []SubagentToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string             `json:"tool_call_id,omitempty"`
	IsError          bool               `json:"is_error,omitempty"`
	OutputPath       string             `json:"output_path,omitempty"`
	OutputIncomplete bool               `json:"output_incomplete,omitempty"`
}

type SubagentHistoryPage struct {
	SessionID   string           `json:"session_id"`
	SubagentID  string           `json:"subagent_id"`
	Records     []SubagentRecord `json:"records"`
	Before      int              `json:"before"`
	End         int              `json:"end"`
	Total       int              `json:"total"`
	ToolsBefore *int             `json:"tools_before,omitempty"`
	HasMore     bool             `json:"has_more"`
}

type SubagentOutputPage struct {
	Content    string `json:"content"`
	Offset     int64  `json:"offset"`
	NextOffset int64  `json:"next_offset"`
	Total      int64  `json:"total"`
	HasMore    bool   `json:"has_more"`
	Incomplete bool   `json:"incomplete"`
}

type TaskSearchHit struct {
	Sequence int    `json:"sequence"`
	Preview  string `json:"preview"`
}
type TaskSearchPage struct {
	Hits    []TaskSearchHit `json:"hits"`
	Next    int             `json:"next"`
	HasMore bool            `json:"has_more"`
	Total   int             `json:"total"`
}

type BackgroundUsage struct {
	TotalTokens     int   `json:"total_tokens"`
	CacheHitTokens  int   `json:"cache_hit_tokens"`
	CacheMissTokens int   `json:"cache_miss_tokens"`
	ToolUseCount    int   `json:"tool_use_count"`
	DurationMs      int64 `json:"duration_ms"`
}

func (a BackgroundUsage) Add(b BackgroundUsage) BackgroundUsage {
	return BackgroundUsage{
		TotalTokens:     a.TotalTokens + b.TotalTokens,
		CacheHitTokens:  a.CacheHitTokens + b.CacheHitTokens,
		CacheMissTokens: a.CacheMissTokens + b.CacheMissTokens,
		ToolUseCount:    a.ToolUseCount + b.ToolUseCount,
		DurationMs:      a.DurationMs + b.DurationMs,
	}
}

func (s SubagentSummary) AwaitingAttempt() bool {
	return protocol.TaskAwaitingAttempt(s.Status, s.BeforeAttempt)
}

// CurrentAttempt excludes the archived attempt while a newer submission is pending.
func (s SubagentSummary) CurrentAttempt() *SubagentAttemptSummary {
	if s.AwaitingAttempt() {
		return nil
	}
	return s.LatestAttempt
}

// NewAdmissionSince invalidates a cached prompt even when there was no
// execution between two submissions.
func (s SubagentSummary) NewAdmissionSince(previous SubagentSummary) bool {
	return s.AwaitingAttempt() && (!previous.AwaitingAttempt() || previous.Prompt != s.Prompt ||
		protocol.TaskQueued(s.Status) && !protocol.TaskQueued(previous.Status))
}

// Reviewable identifies a settled worker result, including failed attempts.
func (s SubagentSummary) Reviewable() bool {
	switch s.Status {
	case "blocked", "completed", "failed", "partial", "interrupted", "cancelled":
		return true
	}
	return false
}

// Attention describes the current task state. Only interaction waits
// correspond to live user requests. Routine continuations stay out of this view.
func (item SubagentSummary) AttentionReason() string {
	if item.AwaitingInteraction() {
		return item.Status
	}
	if item.Delivery == "failed" {
		return "delivery_failed"
	}
	switch item.Status {
	case "blocked", "failed", "unavailable":
		return item.Status
	case "partial":
		report := item.CurrentReport()
		if protocol.HandoffNeedsAction(report.HandoffOutcome) {
			return report.HandoffOutcome
		}
		if protocol.RepeatedIssues(report.SameIssuesAttempts) {
			return "repeated_issues"
		}
	case "completed":
		if item.CurrentReport().Evidence.Failed > 0 {
			return "check_failed"
		}
	}
	return ""
}

// TaskPageForDisplay lets a paged view recover after another window deletes
// tasks. The empty page carries the current count for choosing a valid offset.
func TaskPageForDisplay(page SubagentPage, err error) (SubagentPage, error) {
	if errors.Is(err, ErrTaskPagePastEnd) {
		return page, nil
	}
	return page, err
}

// StartAttempt selects a new execution and drops facts from the previous one.
// Callers own the incoming attempt and determine event ordering.
func (s *SubagentSummary) StartAttempt(attempt *SubagentAttemptSummary) {
	s.LatestAttempt = attempt
	s.RunCount = max(s.RunCount, attempt.Seq)
	s.BeforeAttempt = false
	s.Status, s.Prompt, s.Result = attempt.Status, attempt.Prompt, attempt.Result
	s.Phase, s.QueueReason, s.Error, s.Attention = "", "", "", ""
	s.Delivery, s.DeliveryError, s.DeliveryAttempts, s.Notified = "", "", 0, false
	s.AttemptReport = protocol.AttemptReport{}
}

// CurrentReport keeps archived evidence separate from the current submission.
func (s SubagentSummary) CurrentReport() protocol.AttemptReport {
	if !protocol.TaskReportVisible(s.Status, s.BeforeAttempt) {
		return protocol.AttemptReport{}
	}
	return s.AttemptReport
}

// LatestTask keeps a single summary entry per child. A queued resume has no
// attempt yet. Remember the last attempt solely to reject its delayed events.
func LatestTask(prev, next protocol.TaskObservation) protocol.TaskObservation {
	if protocol.TaskQueued(next.Status) && next.AttemptID == "" {
		next.AttemptID, next.AttemptSeq = prev.AttemptID, prev.AttemptSeq
		return next
	}
	if next.AttemptSeq > 0 && next.AttemptSeq < prev.AttemptSeq {
		return prev
	}
	if next.AttemptID != "" && next.AttemptID == prev.AttemptID {
		if protocol.TaskQueued(prev.Status) || !protocol.TaskActive(prev.Status) && protocol.TaskActive(next.Status) {
			return prev
		}
		if next.AttemptSeq == 0 {
			next.AttemptSeq = prev.AttemptSeq
		}
	}
	return next
}

// TaskCounts summarizes the latest observation per child in a parent turn.
// A child waiting for interaction still occupies a running slot.
func TaskCounts(tasks iter.Seq[protocol.TaskObservation]) string {
	counts := map[string]int{}
	for task := range tasks {
		counts[taskLabel(task.Status)]++
		if protocol.TaskAwaitingInteraction(task.Status) {
			counts["待处理"]++
		}
	}
	var parts []string
	for _, label := range []string{"运行中", "待处理", "排队", "完成", "失败", "未完成", "未知"} {
		if n := counts[label]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", label, n))
		}
	}
	return strings.Join(parts, " · ")
}

func taskLabel(status string) string {
	switch {
	case protocol.TaskQueued(status):
		return "排队"
	case protocol.TaskActive(status):
		return "运行中"
	}
	switch status {
	case "completed":
		return "完成"
	case "failed", "unavailable", "not_started", "denied":
		return "失败"
	case "partial", "interrupted", "cancelled":
		return "未完成"
	default:
		return "未知"
	}
}

// TaskResultBlock keeps actionable errors visible even if the child finished
// successfully and only delivery failed. Headers never determine the status.
func TaskResultBlock(child protocol.TaskObservation, callID, text string, failed bool) DisplayBlock {
	label := taskLabel(child.Status)
	if label == "未完成" {
		if child.Status == "partial" {
			text = strings.TrimPrefix(text, protocol.PartialTaskHeader)
		}
		if child.ID != "" {
			text = strings.TrimPrefix(text, protocol.TaskIDPrefix+child.ID+"]\n")
		}
	} else if failed && child.Status == "completed" {
		label = "结果交付失败"
	} else if failed {
		label = "失败"
	} else if label != "失败" {
		return DisplayBlock{}
	}
	return DisplayBlock{CallID: callID, ToolName: "子任务" + label, Content: text, IsError: true}
}
