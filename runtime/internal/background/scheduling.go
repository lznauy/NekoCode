package background

import (
	"errors"
	"slices"
	"strings"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/taskview"
)

// Only the owner has the worker slots used for admission.
func (b *Service) saveQueueReasonsLocked(limit int) error {
	changed := make(map[string]bool)
	for _, e := range b.entries {
		if e.QueueReason != b.slots.Reason(e.Status, limit) {
			changed[e.SessionID] = true
		}
	}
	var err error
	for id := range changed {
		state := b.snapshotLocked(id)
		for i := range state.Tasks {
			t := &state.Tasks[i]
			t.QueueReason = b.slots.Reason(t.Status, limit)
		}
		if saveErr := b.saveStateLocked(id, state); saveErr != nil {
			err = errors.Join(err, saveErr)
			continue
		}
		for i := range state.Tasks {
			t := &state.Tasks[i]
			b.entries[t.ID].QueueReason = t.QueueReason
		}
	}
	return err
}

// lockTaskView returns with b.mu held. Only a local queued task needs the
// current concurrency limit. Keep the lock when no such task exists so a
// newly queued task cannot slip into a view without a limit.
func (b *Service) lockTaskView(sessionID string, local bool) int {
	b.mu.Lock()
	if local {
		for _, e := range b.entries {
			if e.SessionID == sessionID && e.Status == "queued" {
				b.mu.Unlock()
				limit := b.host.Scheduling()
				b.mu.Lock()
				return limit
			}
		}
	}
	return 0
}

func (b *Service) admissions(sessionID string, local bool) map[string]*taskview.Admission {
	limit := b.lockTaskView(sessionID, local)
	defer b.mu.Unlock()
	out := make(map[string]*taskview.Admission)
	for id, e := range b.entries {
		if e.SessionID == sessionID {
			reason := e.QueueReason
			if local {
				reason = b.slots.Reason(e.Status, limit)
			}
			activity := e.Activity()
			a := &taskview.Admission{
				After:   slices.Clone(e.After),
				GroupID: e.GroupID, AttemptReport: e.ReportPreview(),
				ID: id, SessionID: sessionID, Owner: e.Owner, AttemptID: e.AttemptID, AttemptSeq: e.AttemptSeq, Running: e.cancel != nil,
				Status: e.Status, QueueReason: reason, SchedulingNote: e.SchedulingNote,
				DeliveryError: protocol.SubagentTextPreview(e.DeliveryError, 1024), DeliveryAttempts: e.DeliveryAttempts,
				PendingInstructions: len(e.PendingUpdates), BackgroundTokens: e.Usage.TotalTokens,
				Delivery: activity.DeliveryStatus(), Notified: activity.DeliverySettled(), Isolation: e.Isolation, Profile: e.Profile, Title: e.Title, Prompt: e.Prompt, Result: e.Result, Error: e.Error,
			}
			// Only a matching user receipt can name a group. Worker prompts and
			// completion notifications may contain unrelated internal instructions.
			if d := b.demands[core.RunID(e.GroupID)]; d != nil && d.SessionID == sessionID && d.Owner == e.Owner {
				a.GroupTitle = strings.Clone(protocol.SubagentTextPreview(d.Input.Text, 512))
			}
			out[id] = a
		}
	}
	return out
}

func (b *Service) Done() <-chan struct{} { return b.ctx.Done() }
func (b *Service) ObserveAdmissions(session string) (func() map[string]*taskview.Admission, func(), error) {
	view, release, err := b.observation(session)
	if err != nil {
		return nil, nil, err
	}
	return func() map[string]*taskview.Admission {
		return view.admissions(session, view == b)
	}, release, nil
}
