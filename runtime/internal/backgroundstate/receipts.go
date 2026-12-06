// Package backgroundstate owns the persisted receipts for a background scheduler.
package backgroundstate

import (
	"nekocode/runtime/api"
	"strings"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

type Usage = api.BackgroundUsage

type Task struct {
	Owner            protocol.RoleIdentity `json:"owner,omitzero"`
	BudgetBinding    string                `json:"budget_binding,omitempty"` // identifies the live host reservation for this admission
	ResultVersion    int                   `json:"result_version,omitempty"`
	ResultRef        string                `json:"result_ref,omitempty"`
	ReviewPolicy     string                `json:"review_policy,omitempty"`
	Review           *protocol.TaskReview  `json:"review,omitempty"`
	ReviewComplete   bool                  `json:"review_complete,omitempty"`
	Isolation        string                `json:"isolation,omitempty"`
	SchedulingNote   string                `json:"scheduling_note,omitempty"`
	QueueReason      string                `json:"queue_reason,omitempty"`
	ResultTruncated  bool                  `json:"result_truncated,omitempty"`
	After            []string              `json:"after,omitempty"`
	Usage            Usage                 `json:"usage"`
	AttemptUsage     Usage                 `json:"attempt_usage"`
	DeliveryError    string                `json:"delivery_error,omitempty"`
	DeliveryAttempts int                   `json:"delivery_attempts,omitempty"`
	AttemptID        string                `json:"attempt_id,omitempty"`
	AttemptSeq       int                   `json:"attempt_seq,omitempty"`
	Prompt           string                `json:"prompt,omitempty"`
	UpdateSequence   uint64                `json:"update_sequence,omitempty"`
	PendingUpdates   []string              `json:"pending_updates,omitempty"`
	ID               string                `json:"id"`
	SessionID        string                `json:"session_id"`
	GroupID          string                `json:"group_id"`
	Title            string                `json:"title"`
	Profile          string                `json:"profile"`
	Status           string                `json:"status"`
	Result           string                `json:"result,omitempty"`
	Error            string                `json:"error,omitempty"`
	Notified         bool                  `json:"notified"`
	Delivery         string                `json:"delivery,omitempty"`
}

// Demand is a durable receipt. Recovery never replays a claimed turn.
type Demand struct {
	Owner     protocol.RoleIdentity `json:"owner,omitzero"`
	Budgeted  bool                  `json:"budgeted,omitempty"`
	ID        core.RunID            `json:"id"`
	SessionID string                `json:"session_id"`
	Input     core.Input            `json:"input"`
	Status    string                `json:"status"`
	Error     string                `json:"error,omitempty"`
}

// AwaitingNotification reports a terminal attempt whose completion has yet to be claimed.
func (t *Task) AwaitingNotification() bool {
	return !Pending(t.Status) && !t.Notified && t.Delivery == ""
}

// DeliveryStatus makes the unclaimed terminal state explicit to readers while
// keeping the durable receipt format unchanged.
func (t *Task) DeliveryStatus() string {
	if t.AwaitingNotification() {
		return "pending"
	}
	return t.Delivery
}

func Pending(status string) bool {
	switch status {
	case "queued", "running", "waiting_dependencies", "waiting_approval", "waiting_question":
		return true
	}
	return false
}

func (d Demand) valid(sessionID string) bool {
	if !strings.HasPrefix(string(d.ID), "queued_") || d.SessionID != sessionID || strings.TrimSpace(d.Input.Text) == "" || len(d.Input.ModelPromptSuffix) > DemandTextLimit-len(d.Input.Text) || len(d.Input.Images) > 0 {
		return false
	}
	switch d.Status {
	case "queued", "claimed", "pending", "interrupted", "done", "cancelled", "failed":
		return true
	}
	return false
}
