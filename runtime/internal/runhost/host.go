// Package runhost binds runner callbacks to one admitted foreground run.
package runhost

import (
	"context"
	"fmt"
	"strings"

	"nekocode/agent/mode"
	"nekocode/protocol"
	"nekocode/runtime/internal/broker"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/runcontrol"
)

type Services struct {
	Tasks            coordination.RunTasks
	CurrentSessionID func() string
	SuperAgent       func() bool
	Events           *eventbus.EventBus
	Approvals        *broker.ApprovalBroker
	Questions        *broker.QuestionBroker
	BeginWaiting     func(core.RunID, core.RunStatus) bool
	Resume           func(core.RunID, core.RunStatus)
	Step             func(core.RunID, protocol.StepEvent)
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

func (h *Host) publish(kind core.EventType, source core.SourceRef, payload any) {
	h.lease.Guard(func() {
		h.services.Events.Publish(core.Event{RunID: h.runID, Type: kind, Source: source, Payload: payload})
	})
}

func (h *Host) Text(delta string) {
	h.publish(core.EventAssistantDelta, core.SourceRef{Kind: "bot"}, core.DeltaPayload{Delta: delta})
}

func (h *Host) ResetText() {
	h.publish(core.EventAssistantReset, core.SourceRef{Kind: "bot"}, nil)
}

func (h *Host) Reason(delta string) {
	h.publish(core.EventReasoningDelta, core.SourceRef{Kind: "bot"}, core.DeltaPayload{Delta: delta})
}

func (h *Host) Step(event protocol.StepEvent) {
	h.lease.Guard(func() { h.services.Step(h.runID, event) })
}

func (h *Host) Phase(phase string) {
	h.publish(core.EventPhaseChanged, core.SourceRef{Kind: "bot"}, core.PhasePayload{Phase: phase})
}

func (h *Host) Todos(items []protocol.TodoItem) {
	h.publish(core.EventTodosUpdated, core.SourceRef{Kind: "bot"}, items)
}

// GoalContinuation records an admitted in-run handoff. Other policies can
// retract streamed text too, so an assistant reset cannot identify this event.
func (h *Host) GoalContinuation(attempt int) {
	source := core.SourceRef{Kind: "goal"}
	h.publish(core.EventSystemMessage, source, core.MessagePayload{
		Role: "system", Content: fmt.Sprintf("Continuing goal (attempt %d).", attempt), Source: source, GoalContinuation: attempt,
	})
}

func (h *Host) GoalStatus(message string) { System(h, message, core.SourceRef{Kind: "goal"}) }

func System(h *Host, message string, source core.SourceRef) {
	if strings.TrimSpace(message) != "" {
		h.publish(core.EventSystemMessage, source, core.MessagePayload{Role: "system", Content: message, Source: source})
	}
}

func SessionChanged(h *Host, id string) {
	h.publish(core.EventSessionChanged, core.SourceRef{Kind: "bot"}, core.SessionPayload{
		ID: id, Reason: "resume", ChangedID: id, CurrentChanged: true,
	})
}

func (h *Host) SubmitBackground(ctx context.Context, work protocol.BackgroundWork) (protocol.BackgroundReceipt, error) {
	snapshot, ok := mode.FromContext(ctx)
	if !ok || snapshot.ID != mode.SuperAgent || !h.services.SuperAgent() {
		return protocol.BackgroundReceipt{}, fmt.Errorf("background tasks require Super Agent mode")
	}
	if _, err := mode.Validate(snapshot); err != nil {
		return protocol.BackgroundReceipt{}, err
	}
	if work.SessionID != h.services.CurrentSessionID() || work.ID == "" || work.Run == nil {
		return protocol.BackgroundReceipt{}, fmt.Errorf("invalid background execution identity")
	}
	var receipt protocol.BackgroundReceipt
	var err error
	if !h.lease.Guard(func() { receipt, err = h.services.Tasks.Submit(ctx, work) }) {
		return receipt, fmt.Errorf("coordinator run is no longer active")
	}
	return receipt, err
}

func (h *Host) PendingBackgroundPlan(groupID string) int {
	return h.services.Tasks.PendingPlan(h.services.CurrentSessionID(), groupID)
}

func (h *Host) BackgroundWait(groupID, taskID string) protocol.BackgroundWait {
	return h.services.Tasks.WaitState(h.services.CurrentSessionID(), groupID, taskID)
}

func (h *Host) PendingBackgroundReview(groupID, taskID string) (bool, bool) {
	state := h.BackgroundWait(groupID, taskID)
	return state.ReviewPending, state.ReviewComplete
}

func (h *Host) CancelBackground(ctx context.Context, id string) error {
	var err error
	if !h.lease.Guard(func() {
		err = h.services.Tasks.CancelBackgroundTask(ctx, h.services.CurrentSessionID(), id)
	}) {
		return fmt.Errorf("coordinator run is no longer active")
	}
	return err
}

// This is a trusted assembly interface; parent is supplied by the Bot, never
// model arguments. Shared-result readers additionally restrict explicit refs.
func (h *Host) ReadBackgroundResult(ctx context.Context, parent string, q protocol.ResultQuery) (protocol.ResultPage, error) {
	return h.services.Tasks.ReadBackgroundResult(ctx, parent, q)
}
