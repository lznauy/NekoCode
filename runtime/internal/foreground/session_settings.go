package foreground

import "nekocode/runtime/api"

// SessionSettings are transient preferences owned by the active transport.
type SessionSettings struct {
	Model           string
	ReasoningEffort string
	FullAccess      bool
}

// ApplySessionSettings keeps run admission closed until model selection and
// permission publication finish. Model validation is the only fallible step.
func (r *Runtime) ApplySessionSettings(next SessionSettings) error {
	selectModel := r.services.Models.SelectSessionModel
	setFullAccess := r.services.Permissions.SetFullAccess
	return r.mutation("apply_session_settings", allowBackgroundWork, selectModel != nil && setFullAccess != nil, func() error {
		if _, err := selectModel(next.Model, &next.ReasoningEffort); err != nil {
			return err
		}
		setFullAccess(next.FullAccess)
		return nil
	})
}

func (r *Runtime) SwitchModel(name string) (selection api.ModelSelection, err error) {
	err = r.mutation("switch_model", allowBackgroundWork, r.services.Models.SwitchModel != nil, func() error {
		selection, err = r.services.Models.SwitchModel(name)
		return err
	})
	return selection, err
}

// SelectSessionModel changes the temporary model and/or reasoning effort
// without writing a global preference or changing the session's permissions.
// An empty name retains the active model. A nil effort retains its setting.
func (r *Runtime) SelectSessionModel(name string, effort *string) (selection api.ModelSelection, err error) {
	selectModel := r.services.Models.SelectSessionModel
	err = r.mutation("select_session_model", allowBackgroundWork, selectModel != nil, func() error {
		selection, err = selectModel(name, effort)
		return err
	})
	return selection, err
}

// ModelOptions reports the selectable model configurations and the name of
// the active one. It is a read-only projection for session config surfaces.
func (r *Runtime) ModelOptions() ([]api.ModelOption, string) {
	r.mu.Lock()
	service, closed := r.services.Models.ModelOptions, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return nil, ""
	}
	return service()
}

// SetReasoningEffort changes the active model's reasoning effort. It is
// rejected while a run is active.
func (r *Runtime) SetReasoningEffort(effort string) error {
	return r.mutation("set_reasoning_effort", allowBackgroundWork, r.services.Models.SetReasoningEffort != nil, func() error {
		return r.services.Models.SetReasoningEffort(effort)
	})
}

// SetFullAccess toggles the full-takeover permission mode. It is rejected
// while a run is active.
func (r *Runtime) SetFullAccess(on bool) error {
	return r.mutation("set_full_access", allowBackgroundWork, r.services.Permissions.SetFullAccess != nil, func() error {
		r.services.Permissions.SetFullAccess(on)
		return nil
	})
}
