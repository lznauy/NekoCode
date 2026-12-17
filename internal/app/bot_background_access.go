package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"nekocode/agent/mode"
	"nekocode/agent/subagent"
	"nekocode/extension/mcp"
	"nekocode/extension/roles"
	"nekocode/internal/app/delegation"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/session"
	tools "nekocode/tools"
	"nekocode/tools/capability"
	runner "nekocode/tools/executor"
	"nekocode/tools/taskbridge"
)

// Resume checks and execution must sample the same permission source and
// derive their workspace from the very registry used for tool dispatch.
func (w *backgroundWorker) newExecutor(registry *tools.Registry) *runner.Executor {
	worker := runner.NewExecutor(registry)
	w.cfg.ConfigurePermissions(worker)
	worker.SetWorkspace(registry.Workspace().Primary(), w.home)
	return worker
}

func (w *backgroundWorker) checkResume(ctx context.Context, registry *tools.Registry, saved session.SubagentInfo) error {
	parentID, id, cwd := w.cfg.SessionID, w.cfg.SubagentID, w.cwd
	if w.spec.Isolation == "worktree" {
		lease, err := worktree.AcquireExisting(parentID, id)
		if err != nil {
			return err
		}
		info, loadErr := lease.Load(ctx, cwd, id)
		if err := errors.Join(loadErr, lease.Close()); err != nil {
			return err
		}
		manager, err := worktreeWorkspace(info)
		if err != nil {
			return err
		}
		registry.SetWorkspace(manager)
	}
	check := w.newExecutor(registry)
	current, lower := delegation.BackgroundBindings(w.binding, check.AccessObservation(), w.services, true)
	return saved.CheckExecutionBinding(current, w.inputRefs, lower...)
}

func (w *backgroundWorker) bindExecution(child *session.SubagentSession, registry *tools.Registry, taskRefs []string, cfg *subagent.RunConfig) error {
	worker := w.newExecutor(registry)
	binding, services := w.binding, w.services
	var access protocol.AccessObservation
	var bindingMu sync.Mutex
	// Permission changes and workspace grants can come from parallel calls.
	// Commit both dimensions together before releasing the new authority.
	expand := func(mode, workspaceHash string) error {
		bindingMu.Lock()
		defer bindingMu.Unlock()
		next := access
		if mode != "" {
			next.Mode = mode
		}
		if workspaceHash != "" {
			next.WorkspaceHash = workspaceHash
		}
		current, _ := delegation.BackgroundBindings(binding, next, services, false)
		if err := child.ExpandExecutionBinding(current); err != nil {
			return err
		}
		access = next
		return nil
	}
	access = worker.TrackWorkerPermissionMode(func(mode string) error { return expand(mode, "") })
	current, lower := delegation.BackgroundBindings(binding, access, services, w.spec.ResumeID != "")
	if err := child.BindBackgroundExecution(current, w.taskRole, taskRefs, lower); err != nil {
		return err
	}
	if cfg.IsolatedWorkspace && current != "" {
		registry.Workspace().BindAdditionalGrants(func(hash string) error {
			return expand("", hash)
		})
	}
	cfg.ConfigurePermissions = worker.ChildPermissions()
	return nil
}

// Resolve the executor's actual tools from its role, any saved ceiling and
// the independent worker registry. Parent tool closures never cross this boundary.
func resolveBackgroundTools(profile *roles.Profile, spec taskbridge.TaskSpec, saved []string, registry *tools.Registry, services *mcp.ToolSnapshot) (*mcp.ToolSnapshot, bool, error) {
	if profile.RequiredRole != mode.Coordinator || services == nil {
		return nil, false, fmt.Errorf("missing dedicated executor tool scope")
	}
	// Profile discovery returns a private list. A pinned result reader may
	// have been appended since then, including one already present.
	slices.Sort(profile.Tools)
	ceiling := slices.Compact(profile.Tools)
	if spec.ResumeID != "" || spec.ForkID != "" {
		if saved == nil {
			return nil, false, fmt.Errorf("saved executor task has no capability ceiling; create a new task")
		}
		if !slices.IsSorted(saved) {
			saved = slices.Clone(saved)
			slices.Sort(saved)
		}
		ceiling = slices.DeleteFunc(ceiling, func(name string) bool {
			_, ok := slices.BinarySearch(saved, name)
			return !ok
		})
	}

	names := make([]string, 0, len(ceiling))
	readOnly := true
	for _, name := range ceiling {
		if name == capability.ToolName || strings.HasPrefix(name, "mcp__") {
			continue
		}
		entry, err := registry.Lookup(name)
		if err != nil || !entry.DelegationAllowed || !localWorkerTool(spec, name, entry.PlanAllowed) {
			continue
		}
		names = append(names, name)
		inspectProcess := spec.Inspect && (name == "shell" || name == "process")
		if !entry.PlanAllowed && !inspectProcess {
			readOnly = false
		}
	}

	if spec.Isolation == "worktree" || spec.Inspect || spec.ReadOnly {
		services = &mcp.ToolSnapshot{}
	} else {
		localCount := len(names)
		names, services = bindWorkerServices(names, ceiling, registry, services)
		if len(names) > localCount {
			readOnly = false
			slices.Sort(names)
		}
	}
	profile.Tools = names
	for _, name := range spec.RequiredTools {
		if _, ok := slices.BinarySearch(names, name); !ok {
			return services, false, fmt.Errorf("required tool %q is unavailable in this executor scope; no task was started. Approvals cannot add missing tools. Use general scope for commands; saved task ceilings cannot expand on resume", name)
		}
	}
	return services, readOnly, nil
}

func localWorkerTool(spec taskbridge.TaskSpec, name string, planAllowed bool) bool {
	if spec.Inspect {
		// Inspection only exposes local reads and the worker's frozen shell.
		switch name {
		case "shell", "process":
			return !spec.ReadOnly
		case "read", "list", "tree", "glob", "grep", "diff", "context_refs", "evidence", "task_result":
		default:
			return false
		}
	}
	return (!spec.ReadOnly && !spec.Inspect) || planAllowed
}

// Only captured services can supply virtual tool names. Build their names and
// the worker's service snapshot together so they always refer to the same tools.
func bindWorkerServices(names, ceiling []string, registry *tools.Registry, services *mcp.ToolSnapshot) ([]string, *mcp.ToolSnapshot) {
	hasServices := false
	selected := services.Filter(func(id mcp.ToolIdentity) bool {
		hasServices = true
		name := capability.TargetName(id.Server, id.Tool)
		if _, ok := slices.BinarySearch(ceiling, name); !ok {
			return false
		}
		names = append(names, name)
		return true
	})
	if _, ok := slices.BinarySearch(ceiling, capability.ToolName); ok && hasServices {
		names = append(names, capability.ToolName)
		registry.RegisterWithOptions(capability.New(selected), tools.RegistrationOptions{ResolveTarget: capability.ResolveTarget, DelegationAllowed: true})
	}
	return names, selected
}
