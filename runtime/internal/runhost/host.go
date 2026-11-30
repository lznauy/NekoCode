// Package runhost binds runner callbacks to one admitted foreground run.
package runhost

import (
	"fmt"
	"strings"

	"nekocode/protocol"
	"nekocode/runtime/internal/broker"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/runcontrol"
)

type Services struct {
	Events       *eventbus.EventBus
	Approvals    *broker.ApprovalBroker
	Questions    *broker.QuestionBroker
	BeginWaiting func(core.RunID, core.RunStatus) bool
	Resume       func(core.RunID, core.RunStatus)
	Step         func(core.RunID, protocol.StepEvent)
}

type Host struct {
	services *Services
	lease    *runcontrol.Lease
	runID    core.RunID
	images   []core.ImageAttachment
}

func New(services *Services, id core.RunID, lease *runcontrol.Lease, images []core.ImageAttachment) *Host {
	return &Host{services: services, runID: id, lease: lease, images: images}
}

// RunImages implements RunImageSource, exposing the run's attachments to
// runners without changing the Runner signature.
func (h *Host) RunImages() []core.ImageAttachment {
	return append([]core.ImageAttachment(nil), h.images...)
}

func (h *Host) Text(delta string) {
	h.lease.Guard(func() {
		h.services.Events.Publish(core.Event{
			RunID: h.runID, Type: core.EventAssistantDelta, Source: core.SourceRef{Kind: "bot"},
			Payload: core.DeltaPayload{Delta: delta},
		})
	})
}

// ResetText implements RunTextResetter: the runner reports that the text it
// already streamed this turn was not an answer. Hosts drop what they rendered
// instead of committing it as a thought block.
func (h *Host) ResetText() {
	h.lease.Guard(func() {
		h.services.Events.Publish(core.Event{
			RunID: h.runID, Type: core.EventAssistantReset, Source: core.SourceRef{Kind: "bot"},
		})
	})
}

func (h *Host) Reason(delta string) {
	h.lease.Guard(func() {
		h.services.Events.Publish(core.Event{
			RunID: h.runID, Type: core.EventReasoningDelta, Source: core.SourceRef{Kind: "bot"},
			Payload: core.DeltaPayload{Delta: delta},
		})
	})
}

func (h *Host) Step(event protocol.StepEvent) {
	h.lease.Guard(func() { h.services.Step(h.runID, event) })
}

func (h *Host) Phase(phase string) {
	h.lease.Guard(func() {
		h.services.Events.Publish(core.Event{
			RunID: h.runID, Type: core.EventPhaseChanged, Source: core.SourceRef{Kind: "bot"},
			Payload: core.PhasePayload{Phase: phase},
		})
	})
}

func (h *Host) Todos(items []protocol.TodoItem) {
	h.lease.Guard(func() {
		h.services.Events.Publish(core.Event{
			RunID: h.runID, Type: core.EventTodosUpdated, Source: core.SourceRef{Kind: "bot"},
			Payload: items,
		})
	})
}

// GoalContinuation records an admitted in-run handoff. Other policies can
// retract streamed text too, so an assistant reset cannot identify this event.
func (h *Host) GoalContinuation(attempt int) {
	source := core.SourceRef{Kind: "goal"}
	h.lease.Guard(func() {
		h.services.Events.Publish(core.Event{RunID: h.runID, Type: core.EventSystemMessage, Source: source,
			Payload: core.MessagePayload{Role: "system", Content: fmt.Sprintf("Continuing goal (attempt %d).", attempt), Source: source, GoalContinuation: attempt}})
	})
}

func (h *Host) GoalStatus(message string) { System(h, message, core.SourceRef{Kind: "goal"}) }

func System(h *Host, message string, source core.SourceRef) {
	if strings.TrimSpace(message) == "" {
		return
	}
	h.lease.Guard(func() {
		h.services.Events.Publish(core.Event{
			RunID: h.runID, Type: core.EventSystemMessage, Source: source,
			Payload: core.MessagePayload{Role: "system", Content: message, Source: source},
		})
	})
}
