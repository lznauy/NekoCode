package foreground

import (
	"context"

	"nekocode/agent/mode"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func (r *Runtime) InteractionMode() api.InteractionMode {
	s := r.services.Modes
	view := api.InteractionMode{Selected: mode.Standard}
	if r.isClosed() {
		return view
	}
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
	return r.mutate(context.Background(), expected, "set_interaction_mode", allowBackgroundWork, r.canSetInteractionMode(), func(context.Context) (core.Event, error) {
		if err := r.services.Modes.Set(id); err != nil {
			return core.Event{}, err
		}
		return interactionModeEvent(r.services.Modes.Current()), nil
	})
}

func interactionModeEvent(id mode.ID) core.Event {
	return core.Event{Type: core.EventInteractionModeChanged, Source: core.SourceRef{Kind: "runtime"}, Payload: id}
}
