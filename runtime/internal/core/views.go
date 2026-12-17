package core

import (
	"time"

	"nekocode/agent/mode"
	"nekocode/protocol"
)

type RunSnapshot struct {
	Delivery        protocol.DeliverySummary `json:"delivery,omitzero"`
	SessionID       string                   `json:"session_id,omitempty"`
	InteractionMode mode.Snapshot            `json:"interaction_mode,omitzero"`
	ID              RunID                    `json:"id"`
	Status          RunStatus                `json:"status"`
	Source          SourceRef                `json:"source"`
	Sender          SenderRef                `json:"sender"`
	InputAccepted   bool                     `json:"input_accepted,omitempty"`
	Input           string                   `json:"input,omitempty"`
	Phase           string                   `json:"phase,omitempty"`
	StartedAt       time.Time                `json:"started_at"`
	UpdatedAt       time.Time                `json:"updated_at"`
	FinishedAt      *time.Time               `json:"finished_at,omitempty"`
	Tools           []ToolView               `json:"tools,omitempty"`
	Todos           []protocol.TodoItem      `json:"todos,omitempty"`
	SubAgents       []SubAgentView           `json:"subagents,omitempty"`
	Approvals       []ApprovalView           `json:"approvals,omitempty"`
	Questions       []QuestionView           `json:"questions,omitempty"`
	Output          string                   `json:"output,omitempty"`
	Reasoning       string                   `json:"reasoning,omitempty"`
	Error           string                   `json:"error,omitempty"`
	EventCount      int                      `json:"event_count"`

	EvidenceIncomplete bool `json:"evidence_incomplete,omitempty"`
}

// RunListEntry contains only the fields needed to rank runs and identify
// the public and recorded IDs of the same background attempt.
type RunListEntry struct {
	ID        RunID       `json:"run_id"`
	UpdatedAt time.Time   `json:"updated_at"`
	Task      TaskAttempt `json:"task,omitzero"`
}

type TaskAttempt struct {
	SessionID string `json:"session_id,omitempty"`
	TaskID    string `json:"task_id,omitempty"`
	AttemptID string `json:"attempt_id,omitempty"`
}

func (r *RunSnapshot) ListEntry() RunListEntry {
	entry := RunListEntry{ID: r.ID, UpdatedAt: r.UpdatedAt}
	if n := len(r.SubAgents); n != 0 {
		task := r.SubAgents[n-1]
		entry.Task = TaskAttempt{SessionID: task.SessionID, TaskID: task.ID, AttemptID: task.AttemptID}
	}
	return entry
}

type ToolStatus string

const (
	ToolRunning     ToolStatus = "running"
	ToolDone        ToolStatus = "done"
	ToolBlocked     ToolStatus = "blocked"
	ToolInterrupted ToolStatus = "interrupted"
)

type ToolView struct {
	CallID        string     `json:"call_id,omitempty"`
	Name          string     `json:"name"`
	Args          string     `json:"args,omitempty"`
	Preview       string     `json:"preview,omitempty"`
	Output        string     `json:"output,omitempty"`
	Status        ToolStatus `json:"status"`
	IsError       bool       `json:"is_error,omitempty"`
	SubAgentID    string     `json:"subagent_id,omitempty"`
	SubAgentColor int        `json:"subagent_color,omitempty"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
}

type SubAgentView struct {
	Summary   protocol.RunSummary `json:"summary,omitzero"`
	SessionID string              `json:"session_id,omitempty"`
	Status    string              `json:"status,omitempty"`
	Phase     string              `json:"phase,omitempty"`
	Prompt    string              `json:"prompt,omitempty"`
	UpdatedAt time.Time           `json:"updated_at"`

	ID         string     `json:"id"`
	Profile    string     `json:"profile,omitempty"`
	Skills     []string   `json:"skills,omitempty"`
	Color      int        `json:"color,omitempty"`
	Active     bool       `json:"active"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	AttemptID  string     `json:"attempt_id,omitempty"`
	AttemptSeq int        `json:"attempt_seq,omitempty"`
}

type ConnectorStatusPayload struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

type ConnectView struct {
	Connectors []ConnectorView `json:"connectors"`
}

type ConnectorView struct {
	Name        string                `json:"name"`
	Registered  bool                  `json:"registered"`
	Initialized bool                  `json:"initialized"`
	Configured  bool                  `json:"configured"`
	Running     bool                  `json:"running"`
	Status      string                `json:"status"`
	Message     string                `json:"message,omitempty"`
	Devices     []ConnectorDeviceView `json:"devices,omitempty"`
	Metadata    map[string]any        `json:"metadata,omitempty"`
}

type ConnectorDeviceView struct {
	ID       string `json:"id,omitempty"`
	Username string `json:"username,omitempty"`
	Display  string `json:"display,omitempty"`
	LastSeen int64  `json:"last_seen,omitempty"`
	PairedAt int64  `json:"paired_at,omitempty"`
}
