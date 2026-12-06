package api

import (
	"errors"
	"time"

	"nekocode/protocol"
)

// SubagentSummary is a bounded task projection shared by all UI adapters.
type SubagentSummary struct {
	Background bool `json:"background,omitempty"`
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
	Items      []SubagentSummary `json:"items"`
	SessionID  string            `json:"session_id"`
	Total      int               `json:"total"`
	NextOffset int               `json:"next_offset"`
	HasMore    bool              `json:"has_more"`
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
	SessionID  string           `json:"session_id"`
	SubagentID string           `json:"subagent_id"`
	Records    []SubagentRecord `json:"records"`
	Before     int              `json:"before"`
	End        int              `json:"end"`
	Total      int              `json:"total"`
	HasMore    bool             `json:"has_more"`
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
