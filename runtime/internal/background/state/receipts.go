// Package state owns the persisted receipts for a background scheduler.
package state

import (
	"strings"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

type Usage = api.BackgroundUsage

type Task struct {
	Issues           IssueHistory              `json:"issue_history,omitzero"`
	Evidence         protocol.ReportedEvidence `json:"reported_evidence,omitzero"`
	TokenCeiling     int64                     `json:"token_ceiling,omitempty"`
	Owner            protocol.RoleIdentity     `json:"owner,omitzero"`
	BudgetBinding    string                    `json:"budget_binding,omitempty"` // identifies the live host reservation for this admission
	ResultVersion    int                       `json:"result_version,omitempty"`
	ResultRef        string                    `json:"result_ref,omitempty"`
	ReviewPolicy     string                    `json:"review_policy,omitempty"`
	Review           *protocol.TaskReview      `json:"review,omitempty"`
	ReviewComplete   bool                      `json:"review_complete,omitempty"`
	Isolation        string                    `json:"isolation,omitempty"`
	SchedulingNote   string                    `json:"scheduling_note,omitempty"`
	QueueReason      string                    `json:"queue_reason,omitempty"`
	ResultTruncated  bool                      `json:"result_truncated,omitempty"`
	After            []string                  `json:"after,omitempty"`
	Usage            Usage                     `json:"usage"`
	AttemptUsage     Usage                     `json:"attempt_usage"`
	DeliveryError    string                    `json:"delivery_error,omitempty"`
	DeliveryAttempts int                       `json:"delivery_attempts,omitempty"`
	AttemptID        string                    `json:"attempt_id,omitempty"`
	AttemptSeq       int                       `json:"attempt_seq,omitempty"`
	Prompt           string                    `json:"prompt,omitempty"`
	UpdateSequence   uint64                    `json:"update_sequence,omitempty"`
	PendingUpdates   []string                  `json:"pending_updates,omitempty"`
	ID               string                    `json:"id"`
	SessionID        string                    `json:"session_id"`
	GroupID          string                    `json:"group_id"`
	Title            string                    `json:"title"`
	Profile          string                    `json:"profile"`
	Status           string                    `json:"status"`
	Result           string                    `json:"result,omitempty"`
	Error            string                    `json:"error,omitempty"`
	// LegacyNotified is decoded for old snapshots and retained only for
	// unknown delivery states. Live transitions depend on Delivery alone.
	LegacyNotified bool   `json:"notified"`
	Delivery       string `json:"delivery,omitempty"`
}

// Demand is a durable receipt. Recovery never replays a claimed turn.
type Demand core.BackgroundDemand

// Interrupt ends execution without changing the independent delivery receipt.
func (t *Task) Interrupt(reason string) {
	t.Status, t.Error, t.QueueReason = "interrupted", reason, ""
}

func (t *Task) Activity() core.TaskActivity {
	return core.TaskActivity{Status: t.Status, Delivery: t.Delivery, Notified: t.LegacyNotified}
}

func (d *Demand) Activity() core.DemandStatus {
	if d == nil {
		return ""
	}
	return core.DemandStatus(d.Status)
}

// ApplyDelivery publishes only the receipt committed to disk. The worker
// may have changed other fields while the coordinator released the lock.
func (t *Task) ApplyDelivery(saved *Task) {
	t.Delivery, t.LegacyNotified = saved.Delivery, saved.LegacyNotified
	t.DeliveryAttempts, t.DeliveryError = saved.DeliveryAttempts, saved.DeliveryError
}

func (t *Task) ClaimDelivery() {
	t.SetDelivery("claimed")
	t.DeliveryAttempts++
}

// FailDelivery keeps an unconfirmed review out of automatic replay. A missing
// receipt cannot tell us whether the coordinator already published a reply.
func (t *Task) FailDelivery(reason string) {
	if reason == "" {
		reason = "Coordinator delivery is unconfirmed. Check the conversation before retrying."
	}
	t.SetDelivery("failed")
	t.DeliveryError = reason
}

// A delivery transition supersedes the prior diagnostic and legacy receipt.
func (t *Task) SetDelivery(state string) {
	if t.Delivery != state {
		t.DeliveryError = ""
		t.LegacyNotified = false
		t.Delivery = state
	}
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
