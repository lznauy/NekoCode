package taskview

import (
	"slices"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func liveAttemptSummary(live core.SubAgentView) *api.SubagentAttemptSummary {
	ended := time.Time{}
	if live.FinishedAt != nil {
		ended = *live.FinishedAt
	}
	return &api.SubagentAttemptSummary{Summary: live.Summary, ID: live.AttemptID, Seq: live.AttemptSeq, Prompt: live.Prompt, Status: live.Status, StartedAt: live.StartedAt, EndedAt: ended}
}

func committedSubagentStatus(status string) bool {
	return status == "completed" || status == "partial" || status == "failed"
}

// Admission contains the scalar scheduler facts needed by a list reader.
// The scheduler captures these under its own lock before projection or storage callbacks.
type Admission struct {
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

func Project(filter api.SubagentFilter, recorded []api.SubagentSummary, liveViews []core.SubAgentView, admissions map[string]Admission, deleted func(string, string) bool) (api.SubagentPage, error) {
	items := slices.Clone(recorded)
	byID := make(map[string]int, len(items))
	for i := range items {
		if items[i].LatestAttempt != nil {
			copy := *items[i].LatestAttempt
			items[i].LatestAttempt = &copy
		}
		byID[items[i].ID] = i
	}
	latestAttempts := make(map[string]core.SubAgentView)

	latestQueued := make(map[string]core.SubAgentView)
	for _, live := range liveViews {
		if i, ok := byID[live.ID]; ok && items[i].Status == "unavailable" {
			continue
		}
		if filter.RoleScope != (protocol.TaskRoleScope{}) {
			if entry, ok := admissions[live.ID]; ok {
				if !filter.RoleScope.Allows(entry.Owner) || live.AttemptID != entry.AttemptID {
					continue
				}
			} else if i, ok := byID[live.ID]; ok {
				saved := items[i]
				if !filter.RoleScope.Allows(saved.Owner) || (saved.LatestAttempt != nil && live.AttemptID != saved.LatestAttempt.ID) {
					continue
				}
			} else {
				continue
			}
		}
		if deleted != nil && deleted(filter.SessionID, live.ID) {
			continue
		}
		if live.Status == "not_started" {
			continue
		}
		if live.AttemptID != "" {
			previous, ok := latestAttempts[live.ID]
			if !ok || live.AttemptSeq > previous.AttemptSeq || live.AttemptSeq == previous.AttemptSeq && live.AttemptID == previous.AttemptID && live.UpdatedAt.After(previous.UpdatedAt) {
				latestAttempts[live.ID] = live
			}
			continue
		}
		if live.Status == "queued" || live.Status == "interrupted" {
			if previous, ok := latestQueued[live.ID]; !ok || live.StartedAt.After(previous.StartedAt) ||
				live.StartedAt.Equal(previous.StartedAt) && live.UpdatedAt.After(previous.UpdatedAt) {
				latestQueued[live.ID] = live
			}
		}
	}
	ensure := func(live core.SubAgentView, withAttempt bool) int {
		if i, ok := byID[live.ID]; ok {
			return i
		}
		item := api.SubagentSummary{Owner: admissions[live.ID].Owner, ID: live.ID, SessionID: filter.SessionID, Profile: live.Profile, Skills: live.Skills, Prompt: live.Prompt, Status: live.Status, Phase: live.Phase, CreatedAt: live.StartedAt, UpdatedAt: live.UpdatedAt}
		if withAttempt {
			item.RunCount = live.AttemptSeq
			item.LatestAttempt = liveAttemptSummary(live)
		}
		byID[live.ID] = len(items)
		items = append(items, item)
		return len(items) - 1
	}
	for id, live := range latestAttempts {
		i := ensure(live, true)
		item := &items[i]
		latest := item.LatestAttempt
		if latest != nil {
			if live.AttemptSeq < latest.Seq || live.AttemptSeq == latest.Seq && live.AttemptID != latest.ID {
				delete(latestAttempts, id)
				continue
			}
			if live.AttemptSeq == latest.Seq {
				if committedSubagentStatus(item.Status) || latest.Status == "interrupted" && !latest.EndedAt.IsZero() {
					delete(latestAttempts, id)
					continue
				}
				item.Status, item.Phase = live.Status, live.Phase
				if live.UpdatedAt.After(item.UpdatedAt) {
					item.UpdatedAt = live.UpdatedAt
				}
				latest.Status = live.Status
				latest.Summary = live.Summary
				if live.FinishedAt != nil {
					latest.EndedAt = *live.FinishedAt
				}
				continue
			}
		} else if item.Recorded && live.AttemptSeq < item.RunCount {
			delete(latestAttempts, id)
			continue
		}
		item.Status, item.Phase, item.UpdatedAt = live.Status, live.Phase, live.UpdatedAt
		item.Skills = slices.Clone(live.Skills)
		item.Prompt = live.Prompt
		item.Result = ""
		item.RunCount = max(item.RunCount, live.AttemptSeq)
		item.LatestAttempt = liveAttemptSummary(live)
		item.Background = admissions[id].AttemptID == live.AttemptID
	}
	for id, live := range latestQueued {
		if actual, ok := latestAttempts[id]; ok && (actual.Active || !live.UpdatedAt.After(actual.UpdatedAt)) {
			continue
		}
		// A foreground resume may queue after an earlier attempt, even for a task
		// previously run in the background. Compare the start of the queue wait
		// with the committed snapshot so a late cancellation cannot reorder them.
		if i, ok := byID[id]; ok && items[i].LatestAttempt != nil && !items[i].UpdatedAt.IsZero() && !live.StartedAt.After(items[i].UpdatedAt) {
			continue
		}
		i := ensure(live, false)
		items[i].BeforeAttempt = true
		items[i].Background = false
		items[i].Status, items[i].Phase, items[i].UpdatedAt = live.Status, live.Phase, live.UpdatedAt
		if live.Prompt != "" {
			items[i].Prompt = live.Prompt
		}
	}
	// An accepted execution may be cancelled before creating a new attempt.
	// Its terminal admission overrides queued events without rewriting an older
	// persisted attempt, and remains visible after event history is evicted.
	for _, entry := range admissions {
		if !filter.RoleScope.Allows(entry.Owner) {
			continue
		}
		if deleted != nil && deleted(filter.SessionID, entry.ID) {
			continue
		}
		i, exists := byID[entry.ID]
		admissionOnly := entry.AttemptID == "" && !entry.Running && (entry.Status == "interrupted" || entry.Status == "queued" || entry.Status == "waiting_dependencies" || entry.Status == "blocked")
		if !exists {
			if entry.AttemptID == "" && !admissionOnly {
				continue
			}
			i = len(items)
			items = append(items, api.SubagentSummary{Owner: entry.Owner, ID: entry.ID, SessionID: entry.SessionID, Profile: entry.Profile})
		}
		// Before this attempt's first child checkpoint, the scheduler owns
		// its durable identity and outcome, including failures in worker setup.
		item := &items[i]
		if admissionOnly || !item.BeforeAttempt && (item.LatestAttempt == nil || entry.AttemptID == item.LatestAttempt.ID || entry.AttemptSeq > item.LatestAttempt.Seq) {
			item.Background = true
		}
		item.QueueReason, item.SchedulingNote = entry.QueueReason, entry.SchedulingNote
		item.Delivery, item.Notified = entry.Delivery, entry.Notified
		item.DeliveryError, item.DeliveryAttempts = entry.DeliveryError, entry.DeliveryAttempts
		item.PendingInstructions, item.BackgroundTokens = entry.PendingInstructions, entry.BackgroundTokens
		if entry.Isolation != "" {
			item.Isolation = entry.Isolation
		}
		if item.Status == "unavailable" {
			continue
		}
		awaitingCheckpoint := !item.Recorded
		if item.Recorded {
			saved := recorded[i]
			attempt := saved.LatestAttempt
			awaitingCheckpoint = entry.AttemptSeq > saved.RunCount && (attempt == nil || (attempt.ID != entry.AttemptID && entry.AttemptSeq > attempt.Seq))
		}
		latest := item.LatestAttempt
		replaceAttempt := latest == nil || entry.AttemptSeq > latest.Seq
		if awaitingCheckpoint && entry.AttemptID != "" && (replaceAttempt || latest.ID == entry.AttemptID) {
			item.BeforeAttempt = false
			if replaceAttempt {
				item.LatestAttempt = &api.SubagentAttemptSummary{ID: entry.AttemptID, Seq: entry.AttemptSeq}
				item.Status, item.Phase = entry.Status, ""
			}
			item.RunCount = max(item.RunCount, entry.AttemptSeq)
			item.Title, item.Prompt = entry.Title, entry.Prompt
			item.Result, item.Error = entry.Result, entry.Error
			if item.Status == "" || entry.Status != "running" {
				item.Status, item.Phase = entry.Status, ""
			}
			item.LatestAttempt.Status, item.LatestAttempt.Result, item.LatestAttempt.Prompt = item.Status, entry.Result, entry.Prompt
		}
		if !admissionOnly {
			continue
		}
		item.BeforeAttempt = true
		item.Status, item.Phase, item.Error = entry.Status, "", entry.Error
		if entry.Prompt != "" {
			item.Prompt = entry.Prompt
		}
		if entry.Title != "" {
			item.Title = entry.Title
		}
	}
	return paginate(filter, items)
}
