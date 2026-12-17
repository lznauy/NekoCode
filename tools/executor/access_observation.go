package executor

import (
	workmode "nekocode/agent/mode"
	"nekocode/protocol"
	"nekocode/tools/permission"
)

// AccessObservation samples this executor's actual mode source, published rule
// engine, project grants and workspace. It never invokes matchers or judges.
func (e *Executor) AccessObservation() protocol.AccessObservation {
	return e.accessObservation(e.PermissionMode())
}

// LimitPermissionMode caps a detached executor at its current authority. Live
// revocation and approval epochs still propagate to every child executor.
func (e *Executor) LimitPermissionMode() protocol.AccessObservation {
	e.fnMu.Lock()
	source := e.permissionSourceLocked()
	ceiling := source().mode
	e.modeSource = func() permissionModeState {
		state := source()
		state.mode = min(state.mode, ceiling)
		return state
	}
	e.fnMu.Unlock()
	return e.accessObservation(ceiling)
}

func (e *Executor) accessObservation(current permission.Mode) protocol.AccessObservation {
	e.fnMu.RLock()
	engine, store, workspace, home := e.permEngine, e.permStore, e.permWorkspace, e.permHome
	plan, shellJudge, webJudge := e.policy.mode == workmode.ReadOnlyTools, e.bashAutoJudge != nil, e.webAutoJudge != nil
	e.fnMu.RUnlock()
	grants, err := store.GrantsHash()
	return protocol.AccessObservation{
		Schema: 1, Mode: current.Name(), PlanMode: plan,
		RulesHash: engine.RulesHash(workspace, home), GrantsHash: grants,
		WorkspaceHash: e.workspace.ConfigurationHash(), StoreUnavailable: err != nil,
		ShellJudgeConfigured: shellJudge, WebJudgeConfigured: webJudge,
	}
}
