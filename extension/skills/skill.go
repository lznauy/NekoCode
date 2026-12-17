// Package skills provides a file-based skill system: skills are discovered
// from SKILL.md files (built-in, project, and user directories), exposed to
// the model through a "skill" tool, and injected into the conversation
// context on demand.
//
// Manager is the package entry point; the skill registry and the tool
// adapter are internal implementation details.
package skills

import (
	"path/filepath"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/tools"
)

// Skill represents a loaded skill definition: the parsed content of one
// SKILL.md file plus its auxiliary files.
type Skill struct {
	Name        string
	Description string
	Content     string
	Dir         string
	Files       []string

	Context                string
	DisableModelInvocation bool
}

// Command is the compact skill representation consumed by command handlers.
type Command struct {
	Name    string
	Context string
}

// Manager owns skill discovery, loaded-state tracking, context injection,
// and registration of the "skill" tool.
type Manager struct {
	reg           *registry
	ctx           *ctxmgr.Manager
	tools         *tools.Registry
	contextWindow int
	dirs          []string
}

// NewWithDirs fixes discovery paths for the lifetime of the manager.
func NewWithDirs(ctx *ctxmgr.Manager, toolRegistry *tools.Registry, contextWindow int, dirs []string) *Manager {
	m := &Manager{
		ctx:           ctx,
		tools:         toolRegistry,
		contextWindow: contextWindow,
	}
	for _, dir := range dirs {
		if abs, err := filepath.Abs(dir); err == nil {
			m.dirs = append(m.dirs, abs)
		}
	}
	// Make the capability available for tool validation before discovery.
	m.install(newRegistry(), true)
	return m
}

// Reload discovers built-in and local skills before publishing the new catalog.
func (m *Manager) Reload() {
	next := newRegistry()
	next.Load(m.dirs)
	for _, sk := range bundledSkills() {
		if !next.Has(sk.Name) {
			next.Register(sk)
		}
	}
	for name := range m.reg.LoadedSet() {
		old, _ := m.reg.Get(name)
		// An unknown session marker does not grant a newly discovered skill.
		if current, _ := next.Get(name); current.SameWorkflow(old) || old == nil && current == nil {
			next.MarkLoaded(name)
		}
	}
	m.install(next, true)
}

// A tool call and its delivery recorder each use one complete registry.
// Register replaces an existing tool atomically, including its metadata.
func (m *Manager) install(next *registry, expose bool) {
	m.reg = next
	if m.ctx != nil {
		m.ctx.SetSkillLoadedRecorder(next.MarkLoaded)
		m.RefreshList()
	}
	if m.tools != nil {
		if expose {
			m.tools.Register(newSkillTool(next))
		} else {
			m.tools.Unregister("skill")
		}
	}
}

func (m *Manager) List() []*Skill {
	if m == nil || m.reg == nil {
		return nil
	}
	return m.reg.List()
}

// Names includes manual-only skills available to the user.
func (m *Manager) Names() []string {
	if m == nil || m.reg == nil {
		return nil
	}
	return m.reg.Names()
}

func (m *Manager) Get(name string) (*Skill, bool) {
	if m == nil || m.reg == nil {
		return nil, false
	}
	return m.reg.Get(name)
}

func (m *Manager) LoadedSet() map[string]bool {
	if m == nil || m.reg == nil {
		return nil
	}
	return m.reg.LoadedSet()
}

// MarkLoaded tracks delivery without changing the cached workflow list.
func (m *Manager) MarkLoaded(name string) {
	if m == nil || m.reg == nil {
		return
	}
	m.reg.MarkLoaded(name)
}

func (m *Manager) ClearLoaded() {
	if m == nil || m.reg == nil {
		return
	}
	m.reg.ClearLoaded()
}

func (m *Manager) SetContextWindow(window int) {
	if m.contextWindow != window {
		m.contextWindow = window
		m.RefreshList()
	}
}

// RefreshList re-renders the prompt's skill list. It is idempotent: the list
// depends only on the registry and the context window, so calling it at any
// point cannot invalidate a cached prefix unless the registry really changed.
func (m *Manager) RefreshList() {
	if m == nil || m.ctx == nil || m.reg == nil {
		return
	}
	m.ctx.SetSkillList(m.Summary())
}

// ForModel resolves a skill for automatic invocation or delegated preloading.
func (m *Manager) ForModel(name string) (*Skill, error) { return m.reg.ForModel(name) }

// LoadErrors returns an independent snapshot of invalid skill files.
func (m *Manager) LoadErrors() map[string]string { return m.reg.LoadErrors() }
