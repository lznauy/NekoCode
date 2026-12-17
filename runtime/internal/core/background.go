package core

import (
	"nekocode/protocol"
	"nekocode/runtime/api"
)

// BackgroundTask is a read-only snapshot for runtime clients.
type BackgroundTask struct {
	Evidence         protocol.ReportedEvidence `json:"reported_evidence,omitzero"`
	TokenCeiling     int64                     `json:"token_ceiling,omitempty"`
	Owner            protocol.RoleIdentity     `json:"owner,omitzero"`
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
	Usage            api.BackgroundUsage       `json:"usage"`
	AttemptUsage     api.BackgroundUsage       `json:"attempt_usage"`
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
	Notified         bool                      `json:"notified"`
	Delivery         string                    `json:"delivery,omitempty"`
}

// BackgroundDemand is a detached view of a queued input.
type BackgroundDemand struct {
	TokenCeiling int64                 `json:"token_ceiling,omitempty"`
	Owner        protocol.RoleIdentity `json:"owner,omitzero"`
	Budgeted     bool                  `json:"budgeted,omitempty"`
	ID           RunID                 `json:"id"`
	SessionID    string                `json:"session_id"`
	Input        Input                 `json:"input"`
	Status       string                `json:"status"`
	Error        string                `json:"error,omitempty"`
}

// TaskActivity is computed from either a scheduler receipt or a detached view.
// A claimed report still has an active reviewer. A failed delivery is
// unsettled, but it needs an explicit retry rather than another wait.
type TaskActivity struct {
	Status, Delivery string
	Notified         bool
}

func (a TaskActivity) DeliverySettled() bool {
	switch a.Delivery {
	case "delivered", "stopped":
		return true
	case "", "claimed", "failed":
		return false
	default:
		return a.Notified
	}
}

func (a TaskActivity) Unsettled() bool { return protocol.TaskActive(a.Status) || !a.DeliverySettled() }
func (a TaskActivity) InFlight() bool {
	return protocol.TaskActive(a.Status) || a.Delivery == "claimed"
}
func (a TaskActivity) AwaitingNotification() bool {
	return !protocol.TaskActive(a.Status) && a.Delivery == ""
}
func (a TaskActivity) DeliveryStatus() string {
	if a.AwaitingNotification() {
		return "pending"
	}
	return a.Delivery
}
func (a TaskActivity) WaitingForDelivery() bool {
	return !a.InFlight() && !a.DeliverySettled() && a.Delivery != "failed"
}

func (t *BackgroundTask) activity() TaskActivity {
	return TaskActivity{Status: t.Status, Delivery: t.Delivery, Notified: t.Notified}
}

// DemandStatus classifies queued inputs independently of worker status.
type DemandStatus string

func (s DemandStatus) Unstarted() bool { return s == "queued" || s == "pending" }
func (s DemandStatus) InFlight() bool  { return s == "queued" || s == "claimed" }
func (s DemandStatus) Unsettled() bool { return s.InFlight() || s == "pending" }

func (t *BackgroundTask) InFlight() bool            { return t.activity().InFlight() }
func (t BackgroundTask) Unsettled() bool            { return t.activity().Unsettled() }
func (t BackgroundTask) AwaitingNotification() bool { return t.activity().AwaitingNotification() }
func (t *BackgroundTask) DeliveryStatus() string    { return t.activity().DeliveryStatus() }
func (t BackgroundTask) DeliverySettled() bool      { return t.activity().DeliverySettled() }
func (t BackgroundTask) WaitingForDelivery() bool   { return t.activity().WaitingForDelivery() }

func (d *BackgroundDemand) Unstarted() bool { return DemandStatus(d.Status).Unstarted() }
func (d *BackgroundDemand) InFlight() bool  { return DemandStatus(d.Status).InFlight() }
func (d *BackgroundDemand) Unsettled() bool { return d != nil && DemandStatus(d.Status).Unsettled() }

// Settlement reports session progress without exposing worker identities or reports.
func Settlement(tasks []BackgroundTask) string {
	status := "settled"
	for i := range tasks {
		t := &tasks[i]
		if !t.activity().Unsettled() {
			continue
		}
		if t.Delivery != "failed" || protocol.TaskActive(t.Status) {
			return "pending"
		}
		status = "delivery_failed"
	}
	return status
}
