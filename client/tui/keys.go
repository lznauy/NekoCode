package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/components/message"
)

func (m *Model) handleConfirmKey(msg tea.KeyPressMsg) tea.Cmd {
	var submitted bool
	switch msg.String() {
	case "enter":
		submitted = m.ConfirmBar.Submit()
	case "y", "Y":
		if m.ConfirmBar.IsDestructive() {
			submitted = m.ConfirmBar.Respond(true, false)
		} else {
			submitted = m.ConfirmBar.Submit()
		}
	case "tab":
		m.ConfirmBar.NextDetails()
		return nil
	case "left", "right":
		if m.ConfirmBar.IsDestructive() {
			delta := 1
			if msg.String() == "left" {
				delta = -1
			}
			m.ConfirmBar.Move(delta)
		}
		return nil
	case "up":
		m.ConfirmBar.Move(-1)
		return nil
	case "down":
		m.ConfirmBar.Move(1)
		return nil
	case "esc", "n", "N", "ctrl+c":
		submitted = m.ConfirmBar.Respond(false, false)
	default:
		return nil
	}
	if !submitted {
		return nil
	}
	m.finishPromptInput()
	if m.state == stateProcessing {
		return spinnerTick()
	}
	return nil
}

func (m *Model) handleQuestionKey(msg tea.KeyPressMsg) tea.Cmd {
	key := tea.Key(msg)
	if key.Text != "" && key.Text != " " {
		m.QuestionBar.Type(key.Text)
		m.resizeMessages()
		return nil
	}
	switch msg.String() {
	case "pgup":
		m.QuestionBar.Scroll(-1, m.Width, m.Height)
		return nil
	case "pgdown":
		m.QuestionBar.Scroll(1, m.Width, m.Height)
		return nil
	case "up":
		m.QuestionBar.Move(-1)
	case "down", "tab":
		m.QuestionBar.Move(1)
	case "backspace":
		m.QuestionBar.Backspace()
	case "delete":
		m.QuestionBar.DeleteForward()
	case "left":
		m.QuestionBar.MoveCustomCursor(-1)
	case "right":
		m.QuestionBar.MoveCustomCursor(1)
	case "home", "ctrl+a":
		m.QuestionBar.CustomCursorHome()
	case "end", "ctrl+e":
		m.QuestionBar.CustomCursorEnd()
	case "space":
		if m.QuestionBar.CustomActive() {
			m.QuestionBar.Type(" ")
		} else {
			m.QuestionBar.Toggle()
		}
	case "enter", "esc", "ctrl+c":
		if key.Code == tea.KeyEnter {
			if !m.QuestionBar.Submit() {
				m.resizeMessages()
				return nil
			}
		} else if !m.QuestionBar.Reject() {
			return nil
		}
		m.finishPromptInput()
		if m.state == stateProcessing {
			return spinnerTick()
		}
		return nil
	default:
		return nil
	}
	m.resizeMessages()
	return nil
}

func (m *Model) handleKeyPress(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if key == "v" && m.picker.CheckedAgent != nil && strings.TrimSpace(m.Input.Value()) == "/a2a" {
		if row, ok := m.Suggestions.Selected(); ok && row.Label == m.picker.CheckedAgent.Selection {
			m.panel = m.picker.CheckedAgent
			return nil
		}
	}
	if key == "ctrl+y" && m.noticeCopy != "" {
		m.commandNotice = m.language.Text("已复制 · ", "Copied · ") + m.noticeCopy
		return tea.SetClipboard(m.noticeCopy)
	}
	if key != "ctrl+y" {
		m.commandNotice, m.noticeCopy = "", ""
	}

	switch key {
	case "alt+t":
		return m.openActivity()
	case "alt+p":
		out, status, err := m.executeInteractiveCommand("/todos", m.displayedSession)
		if err != nil {
			m.showCommandResult("/todos", err.Error())
			return nil
		}
		_, cmd := m.showLocalCommandResult("/todos", out, status)
		return cmd
	case "ctrl+o":
		return m.openModePicker()
	case "ctrl+g":
		return m.toggleTasks()
	case "ctrl+v", "alt+v":
		return m.readClipboardImage()
	case "ctrl+c":
		if m.Input.HasContent() {
			m.Input.Clear()
			m.closeSessionPickers()
			return nil
		}
		return tea.Quit

	case "up", "down":
		return m.moveInput(msg, key == "up")
	case "pgup", "pgdown":
		_, cmd := m.Messages.Update(msg)
		return cmd
	case "left":
		if m.Suggestions.CycleAction(-1) {
			return nil
		}
	case "right":
		if m.Suggestions.CycleAction(1) {
			return nil
		}
	case "r", "R":
		cmd := m.requestSessionRename()
		if m.sessionName != nil {
			return cmd
		}
	case "enter":
		return m.submitInput()
	case "esc":
		if m.dismissCommandMenu() || m.state != stateProcessing {
			return nil
		}
		if err := m.Runtime.CancelRun(context.Background(), ""); err != nil {
			m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: err.Error()})
		} else {
			m.escapeRequested = true
			m.Messages.SetProcessingStatus("Aborted")
		}
		return nil
	}
	if m.state != stateProcessing {
		switch key {
		case "end":
			m.Messages.GotoBottom()
			return nil
		case "tab":
			m.Suggestions.Cycle(1)
			return nil
		case "shift+tab":
			m.Suggestions.Cycle(-1)
			return nil
		case "d", "D":
			if m.requestSessionDelete() {
				return nil
			}
		}
	}
	input, cmd := m.Input.Update(msg)
	m.Input = input
	m.refreshSuggestions()
	return cmd
}

func (m *Model) moveInput(msg tea.KeyPressMsg, up bool) tea.Cmd {
	if m.Suggestions.Visible() {
		if up {
			m.Suggestions.Cycle(-1)
		} else {
			m.Suggestions.Cycle(1)
		}
		return nil
	}
	if m.state == stateProcessing {
		_, cmd := m.Messages.Update(msg)
		return cmd
	}
	var cmd tea.Cmd
	if up && m.Input.CanCursorUp() || !up && m.Input.CanCursorDown() {
		m.Input, cmd = m.Input.Update(msg)
	} else if up {
		m.Input.HistoryUp()
	} else {
		m.Input.HistoryDown()
	}
	m.resizeMessages()
	return cmd
}

func (m *Model) handlePanelKey(msg tea.KeyPressMsg) tea.Cmd {
	p := m.panel
	w, h := m.commandPanelSize()
	closePanel, cmd := p.Key(msg, w, h, m.language, m.Runtime, m.readClipboardImage)
	if closePanel {
		m.returnFromPanel(p)
		if msg.String() == "ctrl+g" && m.tasks.IsOpen() {
			m.closeTasks()
		}
	}
	return cmd
}
