package runner

import (
	"nekocode/bot/extension/tool/runtime/permission"
	workmode "nekocode/mode"
	"nekocode/protocol"
)

// AccessObservation samples this executor's actual mode source, published rule
// engine, project grants and workspace. It never invokes matchers or judges.
func (e *Executor) AccessObservation() protocol.AccessObservation {
	return e.accessObservation(e.permissionMode())
}

// LimitPermissionMode caps a detached executor at its current authority. Live
// revocation and approval epochs still propagate to every child executor.
func (e *Executor) LimitPermissionMode() protocol.AccessObservation {
	e.fnMu.Lock()
	source := e.modeSource
	if source == nil {
		source = e.localPermissionModeState
	}
	ceiling := source().mode
	e.modeSource = func() permissionModeState {
		state := source()
		state.mode = min(state.mode, ceiling)
		return state
	}
	e.fnMu.Unlock()
	return e.accessObservation(ceiling)
}

func permissionModeName(current permission.Mode) string {
	switch current {
	case permission.ModeManual:
		return "manual"
	case permission.ModeAuto:
		return "auto"
	case permission.ModeFull:
		return "full"
	}
	return "unknown"
}

func (e *Executor) accessObservation(current permission.Mode) protocol.AccessObservation {
	e.fnMu.RLock()
	engine, store, workspace, home := e.permEngine, e.permStore, e.permWorkspace, e.permHome
	plan, shellJudge, webJudge := e.interactionMode.ToolPolicy == workmode.ReadOnlyTools, e.bashAutoJudge != nil, e.webAutoJudge != nil
	e.fnMu.RUnlock()
	grants, err := store.GrantsHash()
	return protocol.AccessObservation{
		Schema: 1, Mode: permissionModeName(current), PlanMode: plan,
		RulesHash: engine.RulesHash(workspace, home), GrantsHash: grants,
		WorkspaceHash: e.workspace.ConfigurationHash(), StoreUnavailable: err != nil,
		ShellJudgeConfigured: shellJudge, WebJudgeConfigured: webJudge,
	}
}
