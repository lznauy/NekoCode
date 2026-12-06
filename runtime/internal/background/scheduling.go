package background

import (
	"errors"

	"nekocode/protocol"

	"nekocode/runtime/internal/taskview"
)

func (b *Service) queueReasonLocked(e *backgroundEntry, limit int) string {
	return b.slots.Reason(e.candidate(), limit)
}

// Only the owner has the worker slots used for admission.
func (b *Service) saveQueueReasonsLocked(limit int) error {
	changed := make(map[string]bool)
	for _, e := range b.entries {
		if e.QueueReason != b.queueReasonLocked(e, limit) {
			changed[e.SessionID] = true
		}
	}
	var err error
	for id := range changed {
		state := b.snapshotLocked(id)
		for i := range state.Tasks {
			t := &state.Tasks[i]
			t.QueueReason = b.queueReasonLocked(b.entries[t.ID], limit)
		}
		if saveErr := b.saveStateLocked(id, state); saveErr != nil {
			err = errors.Join(err, saveErr)
			continue
		}
		for _, t := range state.Tasks {
			b.entries[t.ID].QueueReason = t.QueueReason
		}
	}
	return err
}

func (b *Service) admissions(sessionID string, limit int, local bool) map[string]taskview.Admission {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]taskview.Admission)
	for id, e := range b.entries {
		if e.SessionID == sessionID {
			reason := e.QueueReason
			if local {
				reason = b.queueReasonLocked(e, limit)
			}
			out[id] = taskview.Admission{
				ID: id, SessionID: sessionID, Owner: e.Owner, AttemptID: e.AttemptID, AttemptSeq: e.AttemptSeq, Running: e.cancel != nil,
				Status: e.Status, QueueReason: reason, SchedulingNote: e.SchedulingNote,
				DeliveryError: protocol.SubagentTextPreview(e.DeliveryError, 1024), DeliveryAttempts: e.DeliveryAttempts,
				PendingInstructions: len(e.PendingUpdates), BackgroundTokens: e.Usage.TotalTokens,
				Delivery: e.DeliveryStatus(), Notified: e.Notified, Isolation: e.Isolation, Profile: e.Profile, Title: e.Title, Prompt: e.Prompt, Result: e.Result, Error: e.Error,
			}
		}
	}
	return out
}

func (b *Service) Done() <-chan struct{} { return b.ctx.Done() }
func (b *Service) ObserveAdmissions(session string) (func(int) map[string]taskview.Admission, func(), error) {
	view, release, err := b.observation(session)
	if err != nil {
		return nil, nil, err
	}
	return func(limit int) map[string]taskview.Admission {
		return view.admissions(session, limit, view == b)
	}, release, nil
}
