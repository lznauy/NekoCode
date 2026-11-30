package runhost

import (
	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

func (h *Host) acquireInteraction(child string, done <-chan struct{}) (func(), bool) {
	if child == "" {
		return h.lease.AcquireInteraction(done, nil)
	}
	return h.lease.AcquireInteraction(done, func(id uint64, waiting bool, committed func()) {
		published := h.lease.Guard(func() {
			event := core.Event{RunID: h.runID, Type: core.EventInteractionQueue, Source: core.SourceRef{Kind: "runtime"}, Payload: core.InteractionQueuePayload{ID: id, SubAgentID: child, Waiting: waiting}}
			h.services.Events.PublishCommitted([]core.Event{event}, committed)
		})
		if !published && committed != nil {
			committed() // The inactive run still owns the acquired slot.
		}
	})
}

func (h *Host) Confirm(request protocol.ConfirmRequest) protocol.ConfirmReply {
	release, ok := h.acquireInteraction(request.SubAgentID, request.Done)
	if !ok {
		return protocol.ConfirmReply{Cancelled: true}
	}
	defer release()

	var wait func() protocol.ConfirmReply
	var waiting bool
	ok = h.lease.Guard(func() {
		wait = h.services.Approvals.Register(request)
		if wait != nil {
			waiting = h.services.BeginWaiting(h.runID, core.RunWaitingApproval)
		}
	})
	if !ok || wait == nil {
		return protocol.ConfirmReply{Cancelled: true}
	}
	reply := wait()
	if waiting {
		h.services.Resume(h.runID, core.RunWaitingApproval)
	}
	return reply
}

func (h *Host) Ask(request protocol.QuestionRequest) protocol.QuestionReply {
	release, ok := h.acquireInteraction(request.SubAgentID, request.Done)
	if !ok {
		return protocol.QuestionReply{Rejected: true}
	}
	defer release()

	var wait func() protocol.QuestionReply
	var waiting bool
	ok = h.lease.Guard(func() {
		wait = h.services.Questions.Register(request)
		if wait != nil {
			waiting = h.services.BeginWaiting(h.runID, core.RunWaitingQuestion)
		}
	})
	if !ok || wait == nil {
		return protocol.QuestionReply{Rejected: true}
	}
	reply := wait()
	if waiting {
		h.services.Resume(h.runID, core.RunWaitingQuestion)
	}
	return reply
}
