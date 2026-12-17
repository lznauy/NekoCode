package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/styles"
)

func (m *Model) View() tea.View {
	if !m.Ready {
		return tea.NewView("Loading...")
	}

	inspection := !m.state.prompting()
	todos := inspection && m.panel != nil && m.panel.Title == "/todos"
	if inspection && m.panel != nil && !todos {
		return m.panelView()
	}
	if inspection && m.tasks.IsOpen() {
		m.Messages.SetRenderingSuspended(true)
		v := m.taskOverlayTeaView()
		if todos {
			return m.todoPopupView(v.Content)
		}
		return v
	}
	m.Messages.SetRenderingSuspended(false)

	parts, cursor := m.chatView()
	view := lipgloss.JoinVertical(lipgloss.Left, parts...)
	if todos {
		return m.todoPopupView(view)
	}
	v := tea.NewView(view)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.Cursor = cursor
	return v
}

func (m *Model) chatView() ([]string, *tea.Cursor) {
	layout := m.chatLayout()
	parts := m.conversationView(layout)
	var cursor *tea.Cursor
	// Only the focused control supplies a cursor. Anchor it when appending
	// that control, before adding any following menus, hints or input.
	add := func(content string, caret *tea.Cursor) {
		if caret != nil {
			for _, p := range parts {
				caret.Y += lipgloss.Height(p)
			}
			cursor = caret
		}
		parts = append(parts, content)
	}
	if layout.prompt != "" {
		add(layout.prompt, layout.cursor)
		if layout.room < 0 {
			return parts, cursor
		}
	}
	if layout.room >= 0 {
		notice := ""
		if m.commandNotice != "" && !m.load.active {
			notice = styles.MutedStyle.Render(ansi.Truncate(strings.Join(strings.Fields(m.commandNotice), " "), max(1, m.Width), "…"))
		}
		add(notice, nil)
	}
	if layout.board > 0 {
		add(m.boardView(), nil)
	}
	if layout.queue > 0 {
		queue, caret := m.queueView()
		if !m.queue.managing || layout.prompt != "" {
			caret = nil
		}
		add(queue, caret)
	}
	input, caret := m.composerView(layout.room)
	if input != "" {
		add(input, caret)
	}
	if m.sessionNameFocused() {
		add(m.Suggestions.ViewWithFooter(m.Width, m.sessionName.view(m.Width)), nil)
	} else if menu := m.Suggestions.View(m.Width); menu != "" {
		add(menu, nil)
	}
	return parts, cursor
}

func (m *Model) composerView(room int) (string, *tea.Cursor) {
	active := !m.state.prompting() && !m.queue.managing && !m.sessionNameFocused() && m.Suggestions.BrowseRoot() == ""
	if room < -1 {
		// Preserve the focused input line alongside the complete menu when
		// there is no room for borders or the model status line.
		if !active || room+m.Input.Height() < 0 {
			return "", nil
		}
		caret := m.Input.Cursor()
		lines := strings.Split(m.Input.TextView(), "\n")
		line := lines[min(max(0, caret.Y-1), len(lines)-1)]
		caret.Y = 0
		return line, caret
	}
	text := m.Input.ViewWithQueueHint(m.queueShortcutAvailable())
	if active {
		return text, m.Input.Cursor()
	}
	return text, nil
}

func (m *Model) conversationView(l chatLayout) []string {
	if m.Messages.Len() == 0 && l.queue == 0 {
		if l.room <= 0 {
			return nil
		}
		// Leave two breathing rows when the available space permits.
		m.Splash.SetSize(m.Width, max(1, l.room-2))
		return []string{m.Splash.View()}
	}
	// Streaming and history replacement can change overflow between resizes.
	m.resizeMessageViewport(l.room)
	if l.room <= m.Header.Height() {
		return nil
	}
	var parts []string
	totalHeight, viewportHeight, percent := m.Messages.ScrollbarMetrics()
	m.Scrollbar.Update(totalHeight, viewportHeight, percent)
	if m.Header.Height() >= 3 {
		m.Header.SetTopTrack(m.Scrollbar.ViewHorizontal(max(0, m.Width-2)))
	} else {
		m.Header.SetTopTrack("")
		if hbar := m.Scrollbar.ViewHorizontal(m.Width); hbar != "" && l.room > m.Header.Height()+1 {
			parts = append(parts, hbar)
		}
	}
	parts = append(parts, m.sessionHeaderView(time.Now()))
	if m.Messages.Height() > 0 {
		parts = append(parts, lipgloss.NewStyle().Width(m.Width).Render(m.Messages.Render()))
	}
	return parts
}

func (m *Model) taskOverlayTeaView() tea.View {
	content := m.tasks.CachedView(m.centeredPanel)
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

const sessionLoadHintDelay = 200 * time.Millisecond

func (m *Model) sessionHeaderView(now time.Time) string {
	header := m.Header.View()
	if !m.load.active || m.load.started.IsZero() || now.Sub(m.load.started) < sessionLoadHintDelay {
		return header
	}
	// Reuse the header's bottom border row so showing the hint never resizes or
	// scrolls the message viewport. Existing spinner ticks repaint this row.
	lines := strings.Split(strings.TrimSuffix(header, "\n"), "\n")
	hint := ansi.Truncate(m.Spinner.View()+" "+m.load.label, max(1, m.Width), "…")
	if len(lines) >= 2 {
		lines[len(lines)-1] = styles.MutedStyle.Render(hint)
		return strings.Join(lines, "\n") + "\n"
	}
	return header
}

func (m *Model) todoPopupView(background string) tea.View {
	w, h := m.taskTerminalSize()
	return m.panel.TodoView(background, m.language, w, h)
}

func (m *Model) panelView() tea.View {
	w, h := m.commandPanelSize()
	panel := m.panel.View(w, h, m.language, m.Spinner.View())
	v := tea.NewView(m.centeredPanel(panel))
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

func (m *Model) centeredPanel(panel string) string {
	w, h := m.taskTerminalSize()
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, panel)
}

func (m *Model) commandPanelSize() (int, int) {
	w, h := m.taskTerminalSize()
	if w >= 60 {
		w -= 6
	}
	if h >= 16 {
		h -= 4
	}
	return max(1, w), max(1, h)
}

func (m *Model) taskTerminalSize() (int, int) {
	w, h := m.Width, m.Height
	if m.terminalWidth > 0 {
		w = m.terminalWidth
	}
	if m.terminalHeight > 0 {
		h = m.terminalHeight
	}
	return max(1, w), max(1, h)
}
