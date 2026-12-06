// view.go — tea.View 视图布局组装。
package tui

import (
	"strings"
	"time"

	"nekocode/interaction/tui/styles"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func (m *Model) View() tea.View {
	if !m.Ready {
		return tea.NewView("Loading...")
	}

	inspection := m.state != stateConfirming && m.state != stateQuestioning
	todos := inspection && m.panel != nil && m.panel.title == "/todos"
	if inspection && m.panel != nil && !todos {
		return m.panelView()
	}
	if inspection && m.tasks != nil && m.tasks.open {
		m.Messages.SetRenderingSuspended(true)
		v := m.taskOverlayTeaView()
		if todos {
			return m.todoPopupView(v.Content)
		}
		return v
	}
	m.Messages.SetRenderingSuspended(false)

	var parts []string
	historyHint := ""
	confirmBar := m.confirmBarView()

	if m.Messages.Len() == 0 && m.queueHeight() == 0 {
		parts = append(parts, m.Splash.View())
	} else {
		// Streaming and history replacement can change overflow without a
		// window-size event. Reserve the scrollbar row before composing a frame.
		m.resizeMessageViewport(confirmBar)
		// Horizontal scrollbar rides on the framed header's top border when
		// width permits, or sits above the compact header on narrow screens.
		totalHeight, viewportHeight, percent := m.Messages.ScrollbarMetrics()
		m.Scrollbar.Update(totalHeight, viewportHeight, percent)
		if m.Header.Height() >= 3 {
			m.Header.SetTopTrack(m.Scrollbar.ViewHorizontal(max(0, m.Width-2)))
		} else {
			m.Header.SetTopTrack("")
			if hbar := m.Scrollbar.ViewHorizontal(m.Width); hbar != "" {
				parts = append(parts, hbar)
			}
		}
		header := m.sessionHeaderView(time.Now())
		if !m.sessionLoading {
			if hint := m.Messages.HistoryWindowHint(); hint != "" {
				var placed bool
				header, placed = m.placeHistoryHintInHeader(header, hint)
				if !placed {
					historyHint = lipgloss.NewStyle().Width(max(1, m.Width)).Align(lipgloss.Right).
						Render(styles.MutedStyle.Render(ansi.Truncate(hint, max(1, m.Width), "…")))
				}
			}
		}
		parts = append(parts, header)

		msgWidth := m.Width
		if m.Messages.Width() != msgWidth {
			m.Messages.SetSize(msgWidth, m.Messages.Height())
		}

		parts = append(parts, lipgloss.NewStyle().Width(msgWidth).Render(m.Messages.Render()))
	}

	if confirmBar != "" {
		parts = append(parts, confirmBar)
	}
	questionIdx := -1
	if m.state == stateQuestioning {
		if bar := m.QuestionBar.View(m.Width, m.Height); bar != "" {
			questionIdx = len(parts)
			parts = append(parts, bar)
		}
	}

	if m.commandNotice != "" && !m.sessionLoading {
		historyHint = styles.MutedStyle.Render(ansi.Truncate(strings.Join(strings.Fields(m.commandNotice), " "), max(1, m.Width), "…"))
	}
	parts = append(parts, historyHint)
	var queueCursor *tea.Cursor
	if queue, c := m.queueView(); queue != "" {
		if c != nil {
			for _, p := range parts {
				c.Y += lipgloss.Height(p)
			}
		}
		queueCursor = c
		parts = append(parts, queue)
	}
	parts = append(parts, m.Input.ViewWithQueueHint(m.queueShortcutAvailable()))
	if m.sessionNameFocused() {
		parts = append(parts, m.Suggestions.ViewWithFooter(m.Width, m.sessionName.view(m.Width)))
	} else if sug := m.Suggestions.View(m.Width); sug != "" {
		parts = append(parts, sug)
	}

	view := lipgloss.JoinVertical(lipgloss.Left, parts...)

	if todos {
		return m.todoPopupView(view)
	}

	v := tea.NewView(view)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion

	var c *tea.Cursor
	if m.state == stateQuestioning {
		// The question bar owns keyboard focus while it is open: show the
		// terminal cursor on its custom input row when active, and hide the
		// main input cursor otherwise so focus is not misleading.
		if qc := m.QuestionBar.Cursor(m.Width, m.Height); qc != nil && questionIdx >= 0 {
			for _, p := range parts[:questionIdx] {
				qc.Y += lipgloss.Height(p)
			}
			c = qc
		}
	} else {
		c = m.Input.Cursor()
		if c != nil {
			// Input is at parts[-1] (no suggestions) or parts[-2] (with suggestions).
			inputIdx := len(parts) - 1
			if m.Suggestions.Visible() {
				inputIdx = len(parts) - 2
			}
			for _, p := range parts[:inputIdx] {
				c.Y += lipgloss.Height(p)
			}
		}
	}
	if m.queue.managing && m.state != stateQuestioning {
		c = queueCursor
	}
	if m.sessionNameFocused() || m.state == stateConfirming || (m.Suggestions.BrowseRoot() != "" && m.state != stateQuestioning) {
		c = nil
	}
	v.Cursor = c

	return v
}

func (m *Model) confirmBarView() string {
	if m.state == stateConfirming {
		return m.ConfirmBar.View(m.Width, m.Height)
	}
	return ""
}

func (m *Model) taskOverlayTeaView() tea.View {
	content := m.tasks.renderedView
	if !m.tasks.reuseView || content == "" {
		content = m.centeredPanel(m.taskPanelView(m.commandPanelSize()))
		m.tasks.renderedView = content
	}
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

const sessionLoadHintDelay = 200 * time.Millisecond

func (m *Model) sessionHeaderView(now time.Time) string {
	header := m.Header.View()
	if !m.sessionLoading || m.sessionLoadStarted.IsZero() || now.Sub(m.sessionLoadStarted) < sessionLoadHintDelay {
		return header
	}
	// Reuse the header's bottom border row so showing the hint never resizes or
	// scrolls the message viewport. Existing spinner ticks repaint this row.
	lines := strings.Split(strings.TrimSuffix(header, "\n"), "\n")
	hint := ansi.Truncate(m.Spinner.View()+" "+m.sessionLoadLabel, max(1, m.Width), "…")
	if len(lines) >= 2 {
		lines[len(lines)-1] = styles.MutedStyle.Render(hint)
		return strings.Join(lines, "\n") + "\n"
	}
	return header
}

func (m *Model) placeHistoryHintInHeader(header, hint string) (string, bool) {
	lines := strings.Split(strings.TrimSuffix(header, "\n"), "\n")
	if len(lines) < 2 {
		return header, false
	}
	if len(lines) == 3 {
		// Framed header: top border, content row, bottom border.
		vert := styles.BorderStyle.Render(styles.Vertical)
		inner := strings.TrimSuffix(strings.TrimPrefix(lines[1], vert), vert)
		trimmed := strings.TrimRight(inner, " ")
		innerW := m.Width - 2
		spacing := innerW - ansi.StringWidth(trimmed) - ansi.StringWidth(hint) - 1
		if spacing < 2 {
			return header, false
		}
		lines[1] = vert + trimmed + strings.Repeat(" ", spacing) + styles.MutedStyle.Render(hint) + " " + vert
		return strings.Join(lines, "\n") + "\n", true
	}
	content := strings.TrimRight(lines[0], " ")
	spacing := m.Width - ansi.StringWidth(content) - ansi.StringWidth(hint) - 1
	if spacing < 2 {
		return header, false
	}
	lines[0] = content + strings.Repeat(" ", spacing) + styles.MutedStyle.Render(hint) + " "
	return strings.Join(lines, "\n") + "\n", true
}
