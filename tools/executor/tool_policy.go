package executor

import (
	"errors"
	"fmt"

	"nekocode/agent/mode"
	"nekocode/tools"
	"nekocode/tools/core"
)

// A catalog read or policy check uses one snapshot. Setters replace maps
// under fnMu and never modify an already published tool set.
type toolPolicy struct {
	mode mode.ToolPolicy
	role map[string]bool
}

func (e *Executor) toolPolicy() toolPolicy {
	e.fnMu.RLock()
	defer e.fnMu.RUnlock()
	return e.policy
}

// RestrictToRole sets the exact ceiling for the active role binding.
func (e *Executor) RestrictToRole(names []string) {
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	e.fnMu.Lock()
	e.policy.role = allowed
	e.fnMu.Unlock()
}

func (p toolPolicy) allowsRole(name string) bool {
	return p.role == nil || p.role[name]
}

func (p toolPolicy) checkRole(name string) error {
	if !p.allowsRole(name) {
		return fmt.Errorf("tool %q is disabled by the active role", name)
	}
	return nil
}

// BindInteractionMode validates a captured run policy before changing the
// executor. The run owner restores its previous ceiling on every exit.
func (e *Executor) BindInteractionMode(snapshot mode.Snapshot) (restore func(), err error) {
	if _, err := mode.Validate(snapshot); err != nil {
		return nil, err
	}
	e.fnMu.Lock()
	previous := e.policy.mode
	e.policy.mode = snapshot.ToolPolicy
	e.fnMu.Unlock()
	return func() {
		e.fnMu.Lock()
		e.policy.mode = previous
		e.fnMu.Unlock()
	}, nil
}

// Bind the restricted implementation and its mode ceiling together. Never
// inherit the standard implementation's privileged retry or permission plan.
func (p toolPolicy) bindEntry(entry tools.Entry) tools.Entry {
	if p.mode == mode.CoordinationTools && entry.CoordinatorTool != nil {
		entry.Tool = entry.CoordinatorTool
		entry.CoordinatorAllowed = true
		entry.CoordinatorOnly = true
		entry.Privileged = nil
		entry.PermissionPlan = nil
	}
	return entry
}

func (p toolPolicy) check(name string, entry tools.Entry) error {
	if err := p.checkRole(name); err != nil {
		return err
	}
	return p.checkMode(name, entry)
}

func (p toolPolicy) checkMode(name string, entry tools.Entry) error {
	if entry.ExplicitRoleOnly && p.role == nil {
		return errors.New("tool requires an explicit role binding")
	}
	policy := p.mode
	if entry.StandardOnly && policy != "" && policy != mode.AllTools {
		return errors.New("tool requires standard mode")
	}
	if entry.CoordinatorOnly && policy != mode.CoordinationTools {
		return errors.New("tool requires coordinator mode")
	}
	switch policy {
	case "", mode.AllTools:
		return nil
	case mode.ReadOnlyTools:
		if entry.PlanAllowed {
			return nil
		}
		return errors.New("plan mode: blocked")
	case mode.CoordinationTools:
		if entry.CoordinatorAllowed {
			return nil
		}
		return errors.New("super-agent mode: direct execution blocked; delegate this work using task_submit")
	default:
		return fmt.Errorf("unsupported tool policy %q", policy)
	}
}

// CheckToolPolicy applies the mode ceiling before hooks or task admission.
// Dispatch and previews repeat this check at their own execution boundaries.
func (e *Executor) CheckToolPolicy(name string) error {
	p := e.toolPolicy()
	if err := p.checkRole(name); err != nil {
		return err
	}
	entry, err := e.registry.Lookup(name)
	if err != nil {
		// Preserve Standard's governance-before-dispatch handling of unknown tools.
		if p.mode == "" || p.mode == mode.AllTools {
			return nil
		}
		return err
	}
	return p.checkMode(name, p.bindEntry(entry))
}

// CheckCallPolicy checks both the wrapper and the resolved target before hooks run.
func (e *Executor) CheckCallPolicy(call core.ToolCallItem) error {
	if err := e.CheckToolPolicy(call.Name); err != nil {
		return err
	}
	name, _ := call.Effective()
	return e.toolPolicy().checkRole(name)
}

// ToolNames returns the model-visible names without evaluating tool schemas.
func (e *Executor) ToolNames() []string {
	return e.registry.NamesMatching(e.toolPolicy().visible)
}

// ToolDescriptors exposes only the implementation selected by the bound mode.
func (e *Executor) ToolDescriptors() []core.Descriptor {
	p := e.toolPolicy()
	return e.registry.DescriptorsFor(func(entry tools.Entry) core.Tool {
		if !p.visible(entry) {
			return nil
		}
		return p.bindEntry(entry).Tool
	})
}

func (p toolPolicy) visible(entry tools.Entry) bool {
	name := entry.Tool.Name()
	if !p.allowsRole(name) {
		return false
	}
	// Standard and Plan can describe ordinary tools even when execution is blocked.
	if p.mode != mode.CoordinationTools && !entry.StandardOnly && !entry.ExplicitRoleOnly {
		return !entry.CoordinatorOnly
	}
	return p.checkMode(name, p.bindEntry(entry)) == nil
}
