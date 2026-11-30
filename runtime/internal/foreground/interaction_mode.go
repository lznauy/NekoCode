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
	if s.Current == nil {
		return InteractionMode{Selected: mode.Standard}
	}
	return InteractionMode{Selected: s.Current(), Options: s.Options()}
}

func (r *Runtime) SetInteractionMode(id mode.ID) error {
	return r.setInteractionMode(nil, id)
}

func (r *Runtime) SetInteractionModeIfCurrent(sessionID string, id mode.ID) error {
	return r.setInteractionMode(&sessionID, id)
}

func (r *Runtime) setInteractionMode(expected *string, id mode.ID) error {
	return r.mutationForSession(context.Background(), expected, "set_interaction_mode", r.services.Modes.Set != nil, func() error {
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
