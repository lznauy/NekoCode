package app

import (
	"sync/atomic"

	"nekocode/agent/decision"
	logger "nekocode/internal/logging"
	runner "nekocode/tools/executor"
	"nekocode/tools/permission"
)

// sessionPermissions owns the approval sources retained by detached workers.
// Mutations and map access are serialized with agent replacement by Bot.mu.
// Readers can observe the active mode without waiting for agent replacement.
type sessionPermissions struct {
	sources map[string]*runner.PermissionSource
	active  atomic.Pointer[runner.PermissionSource]
	judge   decision.RiskJudge
}

func (p *sessionPermissions) current() permission.Mode { return p.active.Load().Mode() }

// A full reload revokes full access in every session. Removing the judge
// also revokes auto for workers whose original session is no longer active.
func (p *sessionPermissions) reload(judge decision.RiskJudge) {
	p.judge = judge
	for _, source := range p.sources {
		mode := source.Mode()
		if mode == permission.ModeFull || (mode == permission.ModeAuto && judge == nil) {
			source.SetMode(permission.ModeManual)
		}
	}
}

// Each new foreground executor starts without a judge or execution hooks.
func (p *sessionPermissions) configure(ex *runner.Executor, cwd string) {
	if p.judge != nil {
		ex.SetBashAutoJudge(p.judge.Dangerous)
	}
	if web, ok := p.judge.(decision.URLRiskJudge); ok {
		ex.SetWebAutoJudge(web.DangerousURL)
	}
	if aware, ok := p.judge.(decision.RiskContextAware); ok {
		aware.SetRiskContext(cwd)
		ex.SetShellExecutedHook(aware.NoteExecuted)
	}
}

func (p *sessionPermissions) modeFor(id string) permission.Mode {
	if source := p.sources[id]; source != nil {
		return source.Mode()
	}
	return p.current()
}

func (p *sessionPermissions) bind(id string) *runner.PermissionSource {
	if p.sources == nil {
		p.sources = make(map[string]*runner.PermissionSource)
	}
	source := p.sources[id]
	if source == nil {
		// Promoting an unsaved draft keeps its live source, including its epoch.
		if draft := p.sources[""]; id != "" && draft != nil && p.active.Load() == draft {
			source = draft
			delete(p.sources, "")
		} else {
			source = new(runner.PermissionSource)
			source.SetMode(p.current())
		}
		p.sources[id] = source
	}
	p.active.Store(source)
	return source
}

// Deleted sessions must lose their grants even if a worker still holds a source.
func (p *sessionPermissions) forget(id string) bool {
	source := p.sources[id]
	if source == nil {
		return false
	}
	source.SetMode(permission.ModeManual)
	delete(p.sources, id)
	if p.active.Load() != source {
		return false
	}
	p.active.Store(nil)
	return true
}

// PermissionMode reads the selected session's approval mode in one operation.
func (b *Bot) PermissionMode() permission.Mode { return b.permissions.current() }

func (b *Bot) permissionOptions() (current permission.Mode, autoAvailable bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.PermissionMode(), b.permissions.judge != nil
}

// SetPermissionMode leaves both the foreground and worker grants unchanged
// when the requested policy is unknown or the judge is no longer available.
func (b *Bot) SetPermissionMode(mode permission.Mode) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch mode {
	case permission.ModeManual, permission.ModeFull:
	case permission.ModeAuto:
		if b.permissions.judge == nil {
			return false
		}
	default:
		return false
	}
	b.setPermissionModeLocked(mode)
	return true
}

// SetFullAccess is the runtime toggle. Clearing full access preserves auto.
func (b *Bot) SetFullAccess(on bool) {
	if on {
		b.SetPermissionMode(permission.ModeFull)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.PermissionMode() == permission.ModeFull {
		b.setPermissionModeLocked(permission.ModeManual)
	}
}

func (b *Bot) setPermissionModeLocked(mode permission.Mode) {
	if b.ag != nil {
		// Serialize the change with in-flight grants on the foreground executor.
		b.ag.Executor().SetPermissionMode(mode)
	} else {
		b.permissions.bind(b.CurrentSessionID()).SetMode(mode)
	}
	logger.Log("permission mode changed: %d", mode)
}

func (b *Bot) bindPermissionSessionLocked() {
	source := b.permissions.bind(b.CurrentSessionID())
	if b.ag != nil {
		b.ag.Executor().BindPermissionSource(source)
	}
}

func (b *Bot) bindPermissionSession() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.bindPermissionSessionLocked()
}

func (b *Bot) forgetPermissionSession(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.permissions.forget(id) {
		b.bindPermissionSessionLocked()
	}
}
