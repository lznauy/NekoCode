package taskview

import (
	"nekocode/protocol"
	"nekocode/runtime/api"
)

// Admission contains the scheduler facts needed by a list reader.
// The scheduler captures these under its own lock before projection or storage callbacks.
type Admission struct {
	After []string
	protocol.AttemptReport
	GroupID, GroupTitle                                     string
	Owner                                                   protocol.RoleIdentity
	ID, SessionID, AttemptID                                string
	Status, QueueReason, SchedulingNote                     string
	Delivery, Isolation, Profile                            string
	Title, Prompt, Result, Error                            string
	DeliveryError                                           string
	DeliveryAttempts, PendingInstructions, BackgroundTokens int
	AttemptSeq                                              int
	Notified, Running                                       bool
}

func (entry *Admission) beforeAttempt() bool {
	return entry.AttemptID == "" && !entry.Running && (entry.Status == "interrupted" || protocol.TaskQueued(entry.Status) || entry.Status == "blocked")
}

// Preserve the archived attempt until the final projection selects the report.
func queueSubmission(item *api.SubagentSummary, status, prompt string) {
	item.Error = ""
	item.BeforeAttempt = true
	item.Status, item.Phase = status, ""
	if prompt != "" {
		item.Prompt = prompt
	}
}

func (entry Admission) apply(item, saved *api.SubagentSummary) {
	before := entry.beforeAttempt()
	// Older scheduler receipts only have the attempt ID. Resolve the missing
	// sequence from that exact execution, never from a different resume.
	if last := item.LatestAttempt; last != nil && entry.AttemptSeq == 0 && entry.AttemptID != "" && entry.AttemptID == last.ID {
		entry.AttemptSeq = last.Seq
	}

	if item.GroupID == "" && item.Status != "unavailable" {
		item.GroupID = entry.GroupID
	}
	if item.GroupID == entry.GroupID && item.Owner == entry.Owner && item.SessionID == entry.SessionID {
		item.GroupTitle = entry.GroupTitle
	}
	// Keep the task group across resumes, but leave behind delivery and
	// scheduling state from a superseded background attempt.
	if !before && (item.BeforeAttempt || superseded(item, entry.AttemptID, entry.AttemptSeq)) {
		return
	}
	// Choose the current submission before attaching delivery facts.
	if item.Status != "unavailable" {
		switch {
		case before:
			queueSubmission(item, entry.Status, entry.Prompt)
			item.Error = entry.Error
			if entry.Title != "" {
				item.Title = entry.Title
			}
		case entry.AttemptID != "":
			entry.applyAttempt(item, saved)
		}
	}
	item.Background = true
	item.After = entry.After
	item.QueueReason, item.SchedulingNote = entry.QueueReason, entry.SchedulingNote
	item.Delivery, item.Notified = entry.Delivery, entry.Notified
	item.DeliveryError, item.DeliveryAttempts = entry.DeliveryError, entry.DeliveryAttempts
	item.PendingInstructions, item.BackgroundTokens = entry.PendingInstructions, entry.BackgroundTokens
	if entry.Isolation != "" {
		item.Isolation = entry.Isolation
	}
}

func (entry *Admission) applyAttempt(item, saved *api.SubagentSummary) {
	if entry.aheadOf(saved) {
		if last := item.LatestAttempt; last == nil || last.ID != entry.AttemptID {
			item.StartAttempt(&api.SubagentAttemptSummary{
				ID: entry.AttemptID, Seq: entry.AttemptSeq, Status: entry.Status,
				Prompt: entry.Prompt, Result: entry.Result,
			})
		} else {
			// A running scheduler entry can already be waiting for user input.
			if item.Status == "" || entry.Status != "running" {
				item.Status, item.Phase = entry.Status, ""
			}
			item.Prompt, item.Result = entry.Prompt, entry.Result
			last.Status, last.Prompt, last.Result = item.Status, item.Prompt, item.Result
		}
		item.Title, item.Error = entry.Title, entry.Error
	}
	// Only the selected terminal attempt can contribute a report.
	current := item.CurrentAttempt()
	if current != nil && current.ID == entry.AttemptID && current.Seq == entry.AttemptSeq &&
		item.Status == entry.Status && (committedSubagentStatus(entry.Status) || entry.Status == "interrupted") {
		item.AttemptReport = entry.AttemptReport
	}
}

// The scheduler owns execution facts until the first durable child checkpoint.
func (entry *Admission) aheadOf(saved *api.SubagentSummary) bool {
	if saved == nil {
		return true
	}
	if last := saved.LatestAttempt; last != nil && (entry.AttemptID == last.ID || entry.AttemptSeq <= last.Seq) {
		return false
	}
	return entry.AttemptSeq > saved.RunCount
}
