package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"nekocode/agent/mode"
	"nekocode/client/tui/internal/commandpanel"
	controlruntime "nekocode/runtime"
)

type modeRuntime interface {
	InteractionMode() controlruntime.InteractionMode
	SetInteractionModeIfCurrent(string, mode.ID) error
}

type modeChangedMsg struct {
	generation uint64
	err        error
}

func modeLabel(state controlruntime.InteractionMode) string {
	for _, d := range state.Options {
		if d.ID == state.Selected {
			return d.Label
		}
	}
	if state.Selected != "" && state.Selected != mode.Standard {
		return string(state.Selected) + "?"
	}
	return "Standard"
}

func (m *Model) applyModeStatus(state controlruntime.InteractionMode) {
	selected := state.Selected
	if m.activeMode.ID != "" {
		selected = m.activeMode.ID
	}
	m.board.enabled = selected == mode.SuperAgent
	m.Input.SetDemandInput(m.board.enabled)
	if m.activeMode.ID != "" {
		label := string(m.activeMode.ID)
		if d, err := mode.Resolve(m.activeMode.ID); err == nil {
			label = d.Label
		}
		m.Input.SetInteractionMode(label, m.activeModeOneShot)
		return
	}
	m.Input.SetInteractionMode(modeLabel(state), false)
}

func (m *Model) openModePicker() tea.Cmd {
	source, ok := m.Runtime.(modeRuntime)
	if !ok || m.state != stateReady || m.load.active || m.modeChanging {
		return nil
	}
	state := source.InteractionMode()
	if len(state.Options) == 0 {
		return nil
	}
	items := make([]controlruntime.CommandMenuItem, 0, len(state.Options))
	for _, d := range state.Options {
		items = append(items, controlruntime.CommandMenuItem{Key: string(d.ID), Value: "/mode " + string(d.ID), Label: d.Label, Description: d.Description, Current: d.ID == state.Selected})
	}
	m.picker.Picker = commandpanel.Picker{Mode: true}
	menu := commandpanel.Localize(m.language, "/mode", controlruntime.CommandMenu{Items: items})
	m.Suggestions.OpenMenu(m.language.Text("工作模式 · Ctrl+O", "Work mode · Ctrl+O"), m.language.Text("暂无可用模式", "No modes available"), menu.Items)
	m.resizeMessages()
	return nil
}

func (m *Model) handleModeKey(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "esc", "ctrl+o":
		m.refreshSuggestions()
	case "up", "shift+tab":
		m.Suggestions.Cycle(-1)
	case "down", "tab":
		m.Suggestions.Cycle(1)
	case "enter":
		item, ok := m.Suggestions.Accept()
		if !ok {
			return nil
		}
		source, ok := m.Runtime.(modeRuntime)
		if !ok {
			return nil
		}
		m.picker.Picker, m.modeChanging = commandpanel.Picker{}, true
		sessionID, generation := m.displayedSession, m.load.generation
		m.resizeMessages()
		return func() tea.Msg {
			err := source.SetInteractionModeIfCurrent(sessionID, mode.ID(item.Key))
			return modeChangedMsg{generation: generation, err: err}
		}
	}
	m.resizeMessages()
	return nil
}

func (m *Model) applyModeChange(msg modeChangedMsg) tea.Cmd {
	m.modeChanging = false
	// A completed mutation can be queued behind another client's session
	// switch. Read the current mode instead of replaying the old session's view.
	var selected mode.ID
	if source, ok := m.Runtime.(modeRuntime); ok {
		state := source.InteractionMode()
		selected = state.Selected
		m.applyModeStatus(state)
	}
	if msg.generation != m.load.generation {
		return nil
	}
	if msg.err != nil {
		m.showCommandResult("/mode", msg.err.Error())
	} else if selected != "" {
		m.setModeNotice(selected)
	}
	// Restoring suggestions reads the draft without replacing text or attachments.
	m.refreshSuggestions()
	return nil
}

func (m *Model) showRunMode(p controlruntime.MessagePayload) {
	if p.InteractionMode.ID == "" {
		return
	}
	m.board.enabled = p.InteractionMode.ID == mode.SuperAgent
	m.Input.SetDemandInput(m.board.enabled)
	m.activeMode, m.activeModeOneShot = p.InteractionMode, mode.OneShot(strings.TrimSpace(p.Content))
	label := string(p.InteractionMode.ID)
	if d, err := mode.Resolve(p.InteractionMode.ID); err == nil {
		label = d.Label
	}
	m.Input.SetInteractionMode(label, m.activeModeOneShot)
}
