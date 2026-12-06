package foreground

import (
	"context"

	"nekocode/mode"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

type InteractionMode = api.InteractionMode

func (r *Runtime) InteractionMode() InteractionMode {
	s := r.services.Modes
	view := InteractionMode{Selected: mode.Standard}
	if s.Current != nil {
		view.Selected = s.Current()
	}
	if s.Options != nil {
		view.Options = s.Options()
	}
	return view
}

func (r *Runtime) SetInteractionMode(id mode.ID) error {
	return r.setInteractionMode(nil, id)
}

func (r *Runtime) SetInteractionModeIfCurrent(sessionID string, id mode.ID) error {
	return r.setInteractionMode(&sessionID, id)
}

func (r *Runtime) canSetInteractionMode() bool {
	s := r.services.Modes
	return s.Current != nil && s.Set != nil && s.Resolve != nil
}

func (r *Runtime) setInteractionMode(expected *string, id mode.ID) error {
	return r.mutationForSession(context.Background(), expected, "set_interaction_mode", allowBackgroundWork, r.canSetInteractionMode(), func() error {
		if err := r.services.Modes.Set(id); err != nil {
			return err
		}
		r.publishInteractionModeChanged()
		return nil
	})
}

func (r *Runtime) publishInteractionModeChanged() {
	r.events.Publish(core.Event{Type: core.EventInteractionModeChanged, Source: core.SourceRef{Kind: "runtime"}, Payload: r.services.Modes.Current()})
}
