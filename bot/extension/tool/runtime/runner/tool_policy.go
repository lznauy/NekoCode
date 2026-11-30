package runner

import (
	"errors"
	"fmt"

	"nekocode/bot/extension/tool"
	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/mode"
)

// RestrictToRole sets the exact ceiling for the active role binding.
func (e *Executor) RestrictToRole(names []string) {
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	e.roleTools.Store(&allowed)
}

func (e *Executor) checkRole(name string) error {
	if allowed := e.roleTools.Load(); allowed != nil && !(*allowed)[name] {
		return fmt.Errorf("tool %q is disabled by the active role", name)
	}
	return nil
}

func (e *Executor) toolPolicy() mode.ToolPolicy {
	e.fnMu.RLock()
	defer e.fnMu.RUnlock()
	return e.interactionMode.ToolPolicy
}

// checkToolPolicy enforces capabilities using an atomic registered entry.
func (e *Executor) checkToolPolicy(name string, entry tools.Entry) error {
	if err := e.checkRole(name); err != nil {
		return err
	}
	policy := e.toolPolicy()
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
		if e.planAllows(name, entry.PlanAllowed) {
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
	if err := e.checkRole(name); err != nil {
		return err
	}
	entry, err := e.registry.Lookup(name)
	if err != nil {
		// Preserve Standard's governance-before-dispatch handling of unknown tools.
		if policy := e.toolPolicy(); policy == "" || policy == mode.AllTools {
			return nil
		}
		return err
	}
	return e.checkToolPolicy(name, entry)
}

// CheckCallPolicy checks both the wrapper and the resolved target before hooks run.
func (e *Executor) CheckCallPolicy(call core.ToolCallItem) error {
	if err := e.CheckToolPolicy(call.Name); err != nil {
		return err
	}
	name, _ := call.Effective()
	return e.checkRole(name)
}

// ToolDescriptors excludes execution tools from the coordinator's model view.
func (e *Executor) ToolDescriptors() []core.Descriptor {
	policy := e.toolPolicy()
	return e.registry.DescriptorsMatching(func(entry tools.Entry) bool {
		if e.checkRole(entry.Tool.Name()) != nil {
			return false
		} // Preserve the established Standard/Plan view for other tools.
		if policy != mode.CoordinationTools && !entry.StandardOnly {
			return !entry.CoordinatorOnly
		}
		return e.checkToolPolicy(entry.Tool.Name(), entry) == nil
	})
}
