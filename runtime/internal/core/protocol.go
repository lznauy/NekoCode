// Package core defines the stable runtime protocol shared by the public
// runtime package and internal services.
package core

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/mode"
	"nekocode/protocol"
)

type RunID string

// A task has a stable live ID and a separate scope for each recorded attempt.
// Both belong to background work, but only the live ID encodes a task ID.
const taskScopePrefix = protocol.TaskRunPrefix + "scope_"

func TaskRunID(taskID string) RunID  { return RunID(protocol.TaskRunPrefix + taskID) }
func TaskScopeID(token string) RunID { return RunID(taskScopePrefix + token) }

func (id RunID) IsBackground() bool { return strings.HasPrefix(string(id), protocol.TaskRunPrefix) }
func (id RunID) IsTaskScope() bool  { return strings.HasPrefix(string(id), taskScopePrefix) }

func (id RunID) LiveTaskID() (string, bool) {
	if id.IsTaskScope() {
		return "", false
	}
	task, ok := strings.CutPrefix(string(id), protocol.TaskRunPrefix)
	if !ok {
		return "", false
	}
	return task, true
}

const (
	ProtocolVersion = "2.0"
)

type SourceRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
}

type SenderRef struct {
	ID       string `json:"id,omitempty"`
	Username string `json:"username,omitempty"`
	Display  string `json:"display,omitempty"`
}

type Input struct {
	// ScheduleGoalContinuations allows another foreground run after a goal yields.
	ScheduleGoalContinuations bool `json:"schedule_goal_continuations,omitempty"`
	// EnsureSessionIdentity binds a new session ID before the admitted run starts.
	EnsureSessionIdentity bool `json:"ensure_session_identity,omitempty"`
	// ModelPromptSuffix is applied after local command dispatch and survives queued execution.
	ModelPromptSuffix string            `json:"model_prompt_suffix,omitempty"`
	Source            SourceRef         `json:"source"`
	Sender            SenderRef         `json:"sender"`
	Text              string            `json:"text"`
	Images            []ImageAttachment `json:"images,omitempty"`
}

type ImageAttachment = protocol.ImageAttachment

type RunStatus string

const (
	RunIdle            RunStatus = "idle"
	RunRunning         RunStatus = "running"
	RunWaitingApproval RunStatus = "waiting_approval"
	RunWaitingQuestion RunStatus = "waiting_question"
	RunDone            RunStatus = "done"
	RunFailed          RunStatus = "failed"
	RunCancelled       RunStatus = "aborted"
)

type EventType string

const (
	EventInputAccepted  EventType = "input_accepted"
	EventSystemMessage  EventType = "system_message"
	EventAssistantDelta EventType = "assistant_delta"
	// EventAssistantReset tells hosts that text already delivered through
	// assistant_delta for this run was provider-injected and must be dropped.
	EventAssistantReset         EventType = "assistant_reset"
	EventAssistantMessage       EventType = "assistant_message"
	EventReasoningDelta         EventType = "reasoning_delta"
	EventPhaseChanged           EventType = "phase_changed"
	EventCompaction             EventType = "compaction"
	EventToolStarted            EventType = "tool_started"
	EventToolBlocked            EventType = "tool_blocked"
	EventToolPreview            EventType = "tool_preview"
	EventToolCompleted          EventType = "tool_completed"
	EventSubAgentStarted        EventType = "subagent_started"
	EventSubAgentEnded          EventType = "subagent_ended"
	EventSubAgentUpdated        EventType = "subagent_updated"
	EventTodosUpdated           EventType = "todos_updated"
	EventInteractionQueue       EventType = "interaction_queue"
	EventApprovalRequested      EventType = "approval_requested"
	EventApprovalResolved       EventType = "approval_resolved"
	EventQuestionRequested      EventType = "question_requested"
	EventQuestionResolved       EventType = "question_resolved"
	EventRunStarted             EventType = "run_started"
	EventInteractionModeChanged EventType = "interaction_mode_changed"
	EventRunSummary             EventType = "run_summary"
	EventSubAgentOutput         EventType = "subagent_output"
	EventRunDone                EventType = "run_done"
	EventRunFailed              EventType = "run_failed"
	EventRunCancelled           EventType = "run_aborted"
	EventSessionChanged         EventType = "session_changed"
	EventConnectorStatus        EventType = "connector_status"
	EventMetricsUpdated         EventType = "metrics_updated"
	// EventContextUpdated carries the active context window's composition so
	// hosts can render it live; it is read-only observation, never state.
	EventContextUpdated EventType = "context_updated"
)

type Event struct {
	// RecordingRunID routes a background event to its execution journal before publication.
	RecordingRunID *RunID    `json:"-"`
	SessionID      string    `json:"session_id,omitempty"`
	Version        string    `json:"version,omitempty"`
	ID             string    `json:"id"`
	Sequence       uint64    `json:"sequence,omitempty"`
	RunID          RunID     `json:"run_id,omitempty"`
	Type           EventType `json:"type"`
	Source         SourceRef `json:"source"`
	Time           time.Time `json:"time"`
	Payload        any       `json:"payload,omitempty"`
}

// IsRunTerminal identifies the existing run settlement boundary.
func (e Event) IsRunTerminal() bool {
	return e.Type == EventRunDone || e.Type == EventRunFailed || e.Type == EventRunCancelled
}

type EventFilter struct {
	// All subscriptions close if their queue is full of must-deliver controls.
	// Reliable closes the subscription on overflow instead of silently dropping
	// events. A transport must treat unexpected closure as a failed stream.
	Reliable   bool
	SubAgentID string
	// ExcludeSubagentDetails keeps lifecycle summaries but omits child tool
	// and output payloads from a main-conversation subscription.
	ExcludeSubagentDetails bool
	RunID                  RunID
	After                  uint64
	Types                  []EventType
	Sources                []string
}

type MessagePayload struct {
	Steering         bool              `json:"steering,omitempty"`
	GoalContinuation int               `json:"goal_continuation,omitempty"`
	InteractionMode  mode.Snapshot     `json:"interaction_mode,omitzero"`
	Role             string            `json:"role"`
	Content          string            `json:"content"`
	Source           SourceRef         `json:"source"`
	Sender           SenderRef         `json:"sender"`
	Images           []ImageAttachment `json:"images,omitempty"`
}

type DeltaPayload struct {
	Delta string `json:"delta"`
	Done  bool   `json:"done,omitempty"`
}

type PhasePayload struct {
	Phase string `json:"phase"`
}

type ToolPayload struct {
	GoalProgress  bool                      `json:"goal_progress,omitempty"`
	Evidence      protocol.ToolEvidence     `json:"evidence,omitzero"`
	NonExecution  protocol.ToolNonExecution `json:"non_execution,omitzero"`
	ToolName      string                    `json:"tool_name"`
	CallID        string                    `json:"call_id,omitempty"`
	Args          string                    `json:"args,omitempty"`
	Input         json.RawMessage           `json:"input,omitempty"`
	Output        string                    `json:"output,omitempty"`
	Preview       string                    `json:"preview,omitempty"`
	Decision      protocol.ToolDecision     `json:"decision,omitempty"`
	IsError       bool                      `json:"is_error,omitempty"`
	SubAgentID    string                    `json:"subagent_id,omitempty"`
	SubAgentColor int                       `json:"subagent_color,omitempty"`
	AttemptID     string                    `json:"attempt_id,omitempty"`
	AttemptSeq    int                       `json:"attempt_seq,omitempty"`
}

// DisplayArguments prefers the structured tool input. Events without it carry a text preview.
func (p ToolPayload) DisplayArguments() string {
	if len(p.Input) > 0 {
		return string(p.Input)
	}
	return p.Args
}

// InteractionQueuePayload identifies one foreground child blocked on the shared interaction slot.
type InteractionQueuePayload struct {
	ID         uint64 `json:"id"`
	SubAgentID string `json:"subagent_id"`
	Waiting    bool   `json:"waiting"`
}

type SubAgentPayload struct {
	Summary   protocol.RunSummary `json:"summary,omitzero"`
	SessionID string              `json:"session_id,omitempty"`
	Status    string              `json:"status,omitempty"`
	Phase     string              `json:"phase,omitempty"`
	Prompt    string              `json:"prompt,omitempty"`

	ID         string   `json:"id"`
	Profile    string   `json:"profile,omitempty"`
	Skills     []string `json:"skills,omitempty"`
	Color      int      `json:"color,omitempty"`
	AttemptID  string   `json:"attempt_id,omitempty"`
	AttemptSeq int      `json:"attempt_seq,omitempty"`
}

// StatusFor supplies the same fallback for live events and replayed snapshots.
func (p SubAgentPayload) StatusFor(kind EventType) string {
	if p.Status != "" {
		return p.Status
	}
	if kind == EventSubAgentEnded {
		return "unknown"
	}
	return "running"
}

type SessionPayload struct {
	ID             string `json:"id,omitempty"`
	Reason         string `json:"reason,omitempty"`
	ChangedID      string `json:"changed_id,omitempty"`
	CurrentChanged bool   `json:"current_changed,omitempty"`
}

type RunResult struct {
	StopReason      string                `json:"stop_reason,omitempty"`
	ExecutionBudget *modelbudget.Snapshot `json:"execution_budget,omitempty"`
	Output          string                `json:"output"`
	Error           string                `json:"error,omitempty"`

	EvidenceIncomplete bool `json:"evidence_incomplete,omitempty"`
}

// ConnectorRuntime is the narrow host contract supplied to IM connectors.
type ConnectorRuntime interface {
	CurrentSessionID() string
	StartConnectorRun(ctx context.Context, sessionID string, input Input) (RunID, error)
	CancelRun(ctx context.Context, runID RunID) error
	DecideApproval(ctx context.Context, approvalID string, decision ApprovalDecision) error
	AnswerQuestion(ctx context.Context, questionID string, reply protocol.QuestionReply) error
	CommandMenuIfCurrent(ctx context.Context, sessionID, input string) (protocol.CommandMenu, bool)
	ExecuteInteractiveCommandIfCurrent(ctx context.Context, sessionID, input string) (string, protocol.LocalCommandResult, error)
	Events(ctx context.Context, filter EventFilter) (<-chan Event, error)
	ReportConnectorStatus(payload ConnectorStatusPayload)
}

type runSourceContextKey struct{}

// WithRunSource binds delivery routing to the run rather than global state.
func WithRunSource(ctx context.Context, source SourceRef) context.Context {
	return context.WithValue(ctx, runSourceContextKey{}, source)
}

func RunSourceFromContext(ctx context.Context) SourceRef {
	source, _ := ctx.Value(runSourceContextKey{}).(SourceRef)
	return source
}
