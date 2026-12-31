package tui

import (
	"strings"
	"time"

	"charm.land/bubbles/v2/cursor"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"nekocode/internal/paniclog"
	controlruntime "nekocode/runtime"
	"nekocode/tui/components"
	"nekocode/tui/internal/commandpanel"
	"nekocode/tui/internal/taskpanel"
	"nekocode/tui/styles"
)

type menuRefreshTick struct{}

func (m *Model) Update(msg tea.Msg) (model tea.Model, cmd tea.Cmd) {
	model = m
	defer func() {
		if r := recover(); r != nil {
			paniclog.WritePanicLog(r)
			// A runtime message consumed the pending read. Keep receiving
			// events even if its handler failed before scheduling the next one.
			switch msg.(type) {
			case runtimeEventMsg:
				if cmd == nil {
					cmd = m.listenRuntimeEvent()
				}
			}
		}
	}()

	cmd = m.dispatchMessage(msg)
	board := m.syncBoard()
	var refresh tea.Cmd
	if m.picker.Pending && m.Suggestions.IsMenu() && !m.picker.RefreshScheduled {
		m.picker.RefreshScheduled = true
		refresh = tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return menuRefreshTick{} })
	}
	query, queued := m.picker.StartStopQuery(m.Runtime, m.Suggestions, m.Input), m.dispatchQueued()
	if board == nil && refresh == nil && query == nil && queued == nil {
		return m, cmd
	}
	return m, tea.Batch(cmd, board, refresh, query, queued)
}

func (m *Model) dispatchMessage(msg tea.Msg) tea.Cmd {
	if handled, cmd := m.handleTaskMessage(msg); handled {
		return cmd
	}
	switch msg := msg.(type) {
	case boardLoaded:
		return m.applyBoard(msg)
	case boardTick:
		if msg.generation == m.board.generation {
			m.board.dirty = true
		}
	case commandpanel.StopMenuLoaded:
		if m.picker.ApplyStop(msg, m.Runtime, m.Suggestions, m.Input) && m.panel == nil {
			m.refreshOpenSuggestions()
		}
	case panelContentMsg:
		m.applyPanelContent(msg)
	case commandpanel.InboxLoaded:
		m.panel.ApplyInbox(msg, m.language)
	case taskpanel.ActionResult:
		m.applyTaskAction(msg)
	case commandpanel.ActivityLoaded:
		return m.applyActivity(msg)
	case menuRefreshTick:
		m.picker.RefreshScheduled = false
		if m.picker.Pending && m.Suggestions.IsMenu() {
			m.picker.Pending = false
			m.refreshOpenSuggestions()
		}
	case tea.ColorProfileMsg:
		styles.SetColorProfile(msg.Profile)
		if m.Messages != nil {
			m.Messages.Invalidate()
		}
	case tea.WindowSizeMsg:
		m.resizeWindow(msg)
	case spinner.TickMsg:
		return m.handleSpinnerTick(msg)
	case sessionLoadedMsg:
		return m.applySessionLoaded(msg)
	case modeChangedMsg:
		return m.applyModeChange(msg)
	case queueSettledMsg:
		m.applyQueueSettlement(msg)
	case doneMsg:
		return m.handleDone(msg)
	case clipboardImageMsg:
		return m.handleClipboardImage(msg)
	case runtimeEventMsg:
		return tea.Batch(m.handleRuntimeEvent(msg.event), m.listenRuntimeEvent())
	case workspaceChangesMsg:
		m.Header.SetWorkspace(controlruntime.WorkspaceChanges(msg))
	case tea.KeyPressMsg:
		if msg.Code == tea.KeyEsc {
			m.picker.CancelStopQuery()
		}
		return m.routeKey(msg)
	case components.TickMsg:
		if m.Messages.Len() == 0 {
			m.Splash.Blink()
			return components.BlinkTick()
		}
	case cursor.BlinkMsg:
		var cmd tea.Cmd
		if m.sessionNameFocused() {
			m.sessionName.input, cmd = m.sessionName.input.Update(msg)
		} else {
			m.Input, cmd = m.Input.Update(msg)
		}
		return cmd
	case tea.PasteMsg:
		return m.routePaste(msg)
	case tea.MouseMsg:
		return m.routeMouse(msg)
	}
	return nil
}

func (m *Model) resizeWindow(msg tea.WindowSizeMsg) {
	m.terminalWidth = max(1, msg.Width)
	m.terminalHeight = max(1, msg.Height)
	m.Width = max(msg.Width, 10)
	m.Height = max(msg.Height, 10)
	m.Ready = true

	m.Header.SetWidth(msg.Width)
	m.Input.SetWidth(msg.Width)
	// Leave at least one row for the conversation and one for a compact scrollbar.
	m.Input.SetAvailableHeight(m.Height - max(3, m.Header.Height()) - contentMarginV - 1)
	if m.queue.editor != nil {
		m.queue.editor.SetWidth(msg.Width)
	}

	m.resizeMessages()
	if m.tasks != nil {
		m.tasks.Resize(m.commandPanelSize())
	}
	if m.sessionName != nil {
		m.sessionName.resize(m.Width)
	}
}

func (m *Model) routeKey(msg tea.KeyPressMsg) tea.Cmd {
	if m.sessionNameFocused() {
		return m.handleSessionNameKey(msg)
	}
	if m.state == stateConfirming {
		return m.handleConfirmKey(msg)
	}
	if m.state == stateQuestioning {
		return m.handleQuestionKey(msg)
	}
	if m.panel != nil {
		return m.handlePanelKey(msg)
	}
	if m.tasks.IsOpen() {
		return m.handleTaskKey(msg)
	}
	if m.modeChanging {
		return nil
	}
	if m.picker.Mode {
		return m.handleModeKey(msg)
	}
	if m.picker.Page != "" && m.Suggestions.IsMenu() && m.Runtime.CurrentSessionID() != m.picker.Session {
		m.closeSessionPickers()
		if msg.String() == "enter" || msg.String() == "tab" {
			return nil
		}
	}
	if m.Suggestions.BrowseRoot() != "" {
		m.picker.BrowseKey(msg.String(), m.Input, m.Suggestions, m.openCommandMenu)
		m.resizeMessages()
		return nil
	}
	if handled, cmd := m.handleQueueKey(msg); handled {
		return cmd
	}
	return m.handleKeyPress(msg)
}

func (m *Model) routePaste(msg tea.PasteMsg) tea.Cmd {
	if p := m.panel; p != nil && !m.state.prompting() && p.Action != nil {
		a := p.Action
		if !p.Busy {
			return a.UpdateInput(msg, m.language, m.readClipboardImage)
		}
		return nil
	}
	if m.state == stateConfirming || (m.state != stateQuestioning && (m.panel != nil || m.Suggestions.BrowseRoot() != "")) {
		return nil
	}
	if m.sessionNameFocused() {
		return m.sessionName.updateInput(msg)
	}
	if m.state == stateQuestioning {
		text := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(msg.Content)
		m.QuestionBar.Type(text)
		m.resizeMessages()
		return nil
	}
	if m.tasks.IsOpen() {
		return m.tasks.Paste(msg.Content)
	}
	if m.queue.managing {
		if m.queue.editor != nil {
			_, cmd := m.queue.editor.Update(msg)
			m.resizeMessages()
			return cmd
		}
		return nil
	}
	if msg.Content == "" {
		return m.readClipboardImage()
	}
	input, cmd := m.Input.Update(msg)
	m.Input = input
	m.refreshSuggestions()
	return cmd
}

func (m *Model) routeMouse(msg tea.MouseMsg) tea.Cmd {
	var key tea.KeyPressMsg
	lines := 3
	switch msg.Mouse().Button {
	case tea.MouseWheelUp:
		key.Code = tea.KeyUp
		lines = -3
	case tea.MouseWheelDown:
		key.Code = tea.KeyDown
	}
	if !m.state.prompting() {
		if p := m.panel; p != nil {
			if p.NavigateByWheel() {
				if key.Code != 0 {
					if p.Wheel(lines) {
						return nil
					}
					return m.handlePanelKey(key)
				}
				return nil
			}
			var cmd tea.Cmd
			p.Body, cmd = p.Body.Update(msg)
			return cmd
		}
		if m.tasks.IsOpen() {
			if key.Code == 0 {
				return nil
			}
			return m.tasks.Wheel(key, lines)
		}
	}
	_, cmd := m.Messages.Update(msg)
	return cmd
}
