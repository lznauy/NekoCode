package state

import (
	"slices"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

// View copies only client-facing data while the caller holds the scheduler lock.
func (t *Task) View() core.BackgroundTask {
	return core.BackgroundTask{
		Evidence:         t.EvidenceCounts(),
		TokenCeiling:     t.TokenCeiling,
		Owner:            t.Owner,
		ResultVersion:    t.ResultVersion,
		ResultRef:        t.ResultRef,
		ReviewPolicy:     t.ReviewPolicy,
		Review:           t.Review.Clone(),
		ReviewComplete:   t.ReviewComplete,
		Isolation:        t.Isolation,
		SchedulingNote:   t.SchedulingNote,
		QueueReason:      t.QueueReason,
		ResultTruncated:  t.ResultTruncated,
		After:            slices.Clone(t.After),
		Usage:            t.Usage,
		AttemptUsage:     t.AttemptUsage,
		DeliveryError:    t.DeliveryError,
		DeliveryAttempts: t.DeliveryAttempts,
		AttemptID:        t.AttemptID,
		AttemptSeq:       t.AttemptSeq,
		Prompt:           protocol.SubagentTextPreview(t.Prompt, 1024),
		UpdateSequence:   t.UpdateSequence,
		PendingUpdates:   slices.Clone(t.PendingUpdates),
		ID:               t.ID,
		SessionID:        t.SessionID,
		GroupID:          t.GroupID,
		Title:            t.Title,
		Profile:          t.Profile,
		Status:           t.Status,
		Result:           t.Result,
		Error:            t.Error,
		Notified:         t.Activity().DeliverySettled(),
		Delivery:         t.Delivery,
	}
}

func (d *Demand) View() core.BackgroundDemand {
	view := core.BackgroundDemand(*d)
	view.Input.Images = slices.Clone(d.Input.Images)
	for i := range view.Input.Images {
		view.Input.Images[i].Release = nil
		view.Input.Images[i].DiscardOnReject = false
	}
	return view
}
