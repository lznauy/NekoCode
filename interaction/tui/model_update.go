// update.go — tea.Update 主循环消息分发。
package tui

import (
	"github.com/charmbracelet/x/ansi"
	"strings"
	"time"

	"nekocode/interaction/tui/components"
	"nekocode/interaction/tui/components/message"
	controlruntime "nekocode/runtime"
	"nekocode/util/runtime"

	"charm.land/bubbles/v2/cursor"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
)

type menuRefreshTick struct{}

func (m *Model) Update(msg tea.Msg) (model tea.Model, cmd tea.Cmd) {
	defer func() {
		if r := recover(); r != nil {
			runtime.WritePanicLog(r)
			return
		}
		if m.pendingMenuRefresh != "" && m.Suggestions.IsMenu() && !m.menuRefreshScheduled {
			m.menuRefreshScheduled = true
			cmd = tea.Batch(cmd, tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return menuRefreshTick{} }))
		}
		if query := m.startStopMenuQuery(); query != nil {
			cmd = tea.Batch(cmd, query)
		}
		if next := m.dispatchQueued(); next != nil {
			cmd = tea.Batch(cmd, next)
		}
	}()

	if key, ok := msg.(tea.KeyPressMsg); ok && key.Code == tea.KeyEsc {
		m.stopMenu = nil
	}
	if s := m.tasks; s != nil {
		s.reuseView = false
		if event, ok := msg.(runtimeEventMsg); ok {
			switch event.event.Type {
			case controlruntime.EventAssistantDelta, controlruntime.EventAssistantReset,
				controlruntime.EventReasoningDelta, controlruntime.EventMetricsUpdated, controlruntime.EventPhaseChanged:
				// Main-only stream updates do not change the visible task panel.
				s.reuseView = true
			}
		}
	}

	if handled, cmd := m.handleTaskMessage(msg); handled {
		return m, cmd
	}

	switch msg := msg.(type) {
	case stopMenuLoaded:
		m.applyStopMenu(msg)
		return m, nil
	case shellOriginLoaded:
		return m, m.showShellOrigin(msg)
	case shellPageLoaded:
		m.applyShellPage(msg)
		return m, nil
	case shellStoppedMsg:
		if m.tasks != nil && m.tasks.shell == msg.page {
			msg.page.stopping = false
			if msg.err != nil {
				msg.page.notice = msg.err.Error()
			} else {
				msg.page.notice = m.language.Text("进程已停止", "Process stopped")
			}
			if !msg.page.loading {
				return m, m.refreshShellPage()
			}
		}
		return m, nil
	case inboxLoaded:
		m.applyInbox(msg)
		return m, nil
	case taskActionResult:
		if m.panel == msg.panel {
			p := m.panel
			a := p.actions
			p.busy = false
			if msg.err != nil {
				a.err = msg.err.Error()
			} else {
				p.setContent(ansi.Strip(msg.text))
				a.result = true
				a.next = msg.next
				a.err = ""
				if m.tasks != nil {
					m.tasks.listDirty = true
				}
			}
		}
		return m, nil
	case activityLoaded:
		return m, m.applyActivity(msg)
	case menuRefreshTick:
		m.menuRefreshScheduled = false
		input := m.pendingMenuRefresh
		m.pendingMenuRefresh = ""
		if input != "" && m.Suggestions.IsMenu() && strings.TrimSpace(m.Input.Value()) == input && !m.modePicker {
			m.loadCommandMenu(input, true)
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.terminalWidth = max(1, msg.Width)
		m.terminalHeight = max(1, msg.Height)
		m.Width = max(msg.Width, 10)
		m.Height = max(msg.Height, 10)
		m.Ready = true

		m.Header.SetWidth(msg.Width)
		m.Input.SetWidth(msg.Width)
		if m.queue.editor != nil {
			m.queue.editor.SetWidth(msg.Width)
		}
		m.Splash.SetSize(msg.Width, msg.Height)

		m.resizeMessages()
		m.resizeTasks()
		if m.sessionName != nil {
			m.sessionName.resize(m.Width)
		}
		return m, nil

	case spinner.TickMsg:
		return m, m.handleSpinnerTick(msg)

	case sessionLoadedMsg:
		return m, m.applySessionLoaded(msg)

	case modeChangedMsg:
		return m, m.applyModeChange(msg)

	case queueSettledMsg:
		if m.queue.settling == msg.id {
			m.queue.settling = ""
			if msg.err != nil {
				m.queue.managing = true
				m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: msg.err.Error()})
			}
		}
		return m, nil
	case doneMsg:
		return m, m.handleDone(msg)

	case clipboardImageMsg:
		return m, m.handleClipboardImage(msg)

	case runtimeEventMsg:
		return m, tea.Batch(m.handleRuntimeEvent(msg.event), listenRuntimeEvent(m.runtimeEvents))

	case workspaceChangesMsg:
		m.Header.SetWorkspace(controlruntime.WorkspaceChanges(msg))
		return m, nil

	case tea.KeyPressMsg:
		if m.sessionNameFocused() {
			return m, m.handleSessionNameKey(msg)
		}
		if m.state == stateConfirming {
			return m.handleConfirmKey(msg)
		}
		if m.state == stateQuestioning {
			return m.handleQuestionKey(msg)
		}
		if m.panel != nil {
			return m, m.handlePanelKey(msg)
		}
		if m.tasks != nil && m.tasks.open {
			return m, m.handleTaskKey(msg)
		}
		if m.modeChanging {
			return m, nil
		}
		if m.modePicker {
			return m, m.handleModeKey(msg)
		}
		if m.commandMenuSession != nil && m.Suggestions.IsMenu() {
			if source, ok := m.Runtime.(sessionRunRuntime); ok && source.CurrentSessionID() != *m.commandMenuSession {
				m.closeSessionPickers()
				if msg.String() == "enter" || msg.String() == "tab" {
					return m, nil
				}
			}
		}
		if m.Suggestions.BrowseRoot() != "" {
			m.handleBrowseKey(msg.String())
			return m, nil
		}
		if handled, cmd := m.handleQueueKey(msg); handled {
			return m, cmd
		}
		return m, m.handleKeyPress(msg)

	case components.TickMsg:
		if m.Messages.Len() == 0 {
			m.Splash.Blink()
			return m, components.BlinkTick()
		}
		return m, nil

	case cursor.BlinkMsg:
		if m.sessionNameFocused() {
			var cmd tea.Cmd
			m.sessionName.input, cmd = m.sessionName.input.Update(msg)
			return m, cmd
		}
		input, cmd := m.Input.Update(msg)
		m.Input = input
		return m, cmd

	case tea.PasteMsg:
		if p := m.panel; p != nil && m.state != stateQuestioning && m.state != stateConfirming && p.actions != nil {
			a := p.actions
			if !p.busy && !a.result && a.prompt != "" {
				return m, m.updateTaskInput(msg)
			}
			return m, nil
		}
		if m.panel != nil && m.state != stateQuestioning {
			return m, nil
		}
		if m.Suggestions.BrowseRoot() != "" && m.state != stateQuestioning {
			return m, nil
		}
		if m.state == stateConfirming {
			return m, nil
		}
		if m.sessionNameFocused() {
			return m, m.sessionName.updateInput(msg)
		}
		if m.state == stateQuestioning {
			text := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(msg.Content)
			m.QuestionBar.Type(text)
			m.resizeMessages()
			return m, nil
		}
		if m.tasks != nil && m.tasks.open {
			if m.tasks.searching {
				text := strings.Join(strings.Fields(msg.Content), " ")
				return m, m.appendTaskQuery(text)
			}
			return m, nil
		}
		if m.queue.managing {
			if m.queue.editor != nil {
				_, cmd := m.queue.editor.Update(msg)
				m.resizeMessages()
				return m, cmd
			}
			return m, nil
		}
		if msg.Content == "" {
			return m, m.readClipboardImage()
		}
		input, cmd := m.Input.Update(msg)
		m.Input = input
		m.refreshSuggestions()
		return m, cmd

	case tea.MouseMsg:
		if m.panel != nil && m.state != stateConfirming && m.state != stateQuestioning {
			if page := m.panel.inbox; page != nil && !page.detail {
				switch msg.Mouse().Button {
				case tea.MouseWheelUp:
					return m, m.inboxKey(tea.KeyPressMsg{Code: tea.KeyUp})
				case tea.MouseWheelDown:
					return m, m.inboxKey(tea.KeyPressMsg{Code: tea.KeyDown})
				}
				return m, nil
			}
			if m.panel.activity != nil {
				switch msg.Mouse().Button {
				case tea.MouseWheelUp:
					return m, m.activityKey(tea.KeyPressMsg{Code: tea.KeyUp})
				case tea.MouseWheelDown:
					return m, m.activityKey(tea.KeyPressMsg{Code: tea.KeyDown})
				}
				return m, nil
			}
			m.panel.body, cmd = m.panel.body.Update(msg)
			return m, cmd
		}
		if m.tasks != nil && m.tasks.open && m.state != stateConfirming && m.state != stateQuestioning {
			key := ""
			switch msg.Mouse().Button {
			case tea.MouseWheelUp:
				key = "up"
			case tea.MouseWheelDown:
				key = "down"
			}
			if key != "" {
				if m.tasks.shell != nil {
					return m, m.shellPageKey(tea.KeyPressMsg{Code: map[string]rune{"up": tea.KeyUp, "down": tea.KeyDown}[key]})
				}
				if d := m.tasks.detail; !m.tasks.searching && d != nil && !d.showAttempts && d.inspector == nil {
					if d.process != nil {
						return m, m.handleTaskProcessKey(key)
					}
					lines := 3
					if key == "up" {
						lines = -3
					}
					return m, m.scrollTaskDetail(lines)
				}
				return m, m.handleTaskKey(tea.KeyPressMsg{Code: map[string]rune{"up": tea.KeyUp, "down": tea.KeyDown}[key]})
			}
			return m, nil
		}
		_, cmd := m.Messages.Update(msg)
		return m, cmd
	}

	return m, nil
}
