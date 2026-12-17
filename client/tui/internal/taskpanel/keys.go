package taskpanel

import (
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/components"
	"nekocode/internal/text"
	"nekocode/protocol"
)

func (m *Model) appendTaskQuery(input string) tea.Cmd {
	s := m.overlay
	query := text.TruncateByRune(s.query+input, 256)
	if query == s.query {
		return nil
	}
	s.query = query
	s.listOffset = 0
	return m.loadTasks()
}

func (m *Model) Key(msg tea.KeyPressMsg) tea.Cmd {
	s := m.overlay
	key := msg.String()

	if key == "ctrl+g" || key == "ctrl+c" {
		m.Close()
		return nil
	}
	if s.searching {
		switch key {
		case "esc", "enter":
			s.searching = false
			return nil
		case "backspace":
			if len(s.query) > 0 {
				_, size := utf8.DecodeLastRuneInString(s.query)
				s.query = s.query[:len(s.query)-size]
			}
		default:
			return m.appendTaskQuery(msg.Text)
		}
		s.listOffset = 0
		return m.loadTasks()
	}
	if key == "tab" || key == "shift+tab" {
		if _, ok := m.Runtime.(shellProcessReader); ok {
			if s.shell != nil {
				s.shell = nil
				return nil
			}
			s.shell = &shellProcessPage{}
			return m.refreshShellPage()
		}
		return nil
	}
	if s.shell != nil {
		return m.shellPageKey(msg)
	}
	if d := s.detail; d != nil {
		switch {
		case d.showAttempts:
			return m.taskAttemptKey(key)
		case d.inspector != nil:
			return m.taskInspectorKey(key)
		case d.process != nil:
			return m.handleTaskProcessKey(key)
		default:
			return m.taskDetailKey(key)
		}
	}
	return m.taskListKey(key)
}

func (m *Model) taskAttemptKey(key string) tea.Cmd {
	d := m.overlay.detail
	attempts := d.attemptDisplayList()
	index := d.selectedAttemptIndex(attempts)
	switch key {
	case "esc", "/":
		d.showAttempts = false
	case "up":
		index = max(0, index-1)
	case "down":
		if index == len(attempts)-1 && d.attempts.HasMore && !d.attemptsLoading {
			return m.loadTaskAttemptsBefore(d.attempts.Before)
		}
		index = min(max(0, len(attempts)-1), index+1)
	case "r":
		return m.loadTaskAttemptsBefore(d.attemptsRetryBefore)
	case "home":
		index = 0
	case "end":
		index = max(0, len(attempts)-1)
	case "enter":
		if len(attempts) > 0 {
			return m.selectTaskAttempt(&attempts[index])
		}
	}
	if len(attempts) > 0 {
		d.selectedAttemptID = attempts[index].ID
	}
	return nil
}

func (m *Model) taskInspectorKey(key string) tea.Cmd {
	d := m.overlay.detail
	switch key {
	case "up", "pgup", "home":
		d.inspectorFollow = false
		if out := d.output; out != nil {
			if out.endPending && out.loading && out.loaded && out.requestedOffset != out.page.Offset {
				out.request = 0
				out.loading = false
				out.requestedOffset = out.page.Offset
			}
			out.endPending = false
		}
	case "end":
		d.inspectorFollow = true
		if d.output != nil && d.output.loading {
			d.output.endPending = true
		}
	}
	if key == "esc" {
		d.inspector = nil
		d.output = nil
		d.inspectedEntry = nil
		return nil
	}
	if output := d.output; output != nil && !output.loading {
		if key == "end" && output.loaded && output.page.HasMore {
			output.endPending = true
			return m.loadTaskOutput(max(0, output.page.Total-protocol.SubagentOutputPageBytes))
		}
		if key == "r" {
			if output.err != "" {
				return m.loadTaskOutput(output.requestedOffset)
			}
			return m.loadTaskOutput(output.page.Offset)
		}
		if (key == "down" || key == "pgdown") && d.inspector.AtBottom() && output.page.HasMore {
			d.inspectorFollow = false
			return m.loadTaskOutput(output.page.NextOffset)
		}
		if (key == "up" || key == "pgup") && d.inspector.ScrollY() == 0 && len(output.offsets) > 1 {
			previous := output.offsets[len(output.offsets)-2]
			return m.loadTaskOutput(max(previous, output.page.Offset-protocol.SubagentOutputPageBytes))
		}
	}
	components.ScrollList(d.inspector, key)
	if key == "down" || key == "pgdown" {
		d.inspectorFollow = d.inspector.AtBottom()
	}
	return nil
}

func (m *Model) taskDetailKey(key string) tea.Cmd {
	s, d := m.overlay, m.overlay.detail
	switch key {
	case "?":
		if d.isLatestAttempt() && d.info.Background {
			m.ShowInfo(m.language.Text("任务信息", "Task information"), m.taskInfoText(d.info))
		}
		return nil
	case "+", "x", "w", "i":
		if !d.isLatestAttempt() {
			return nil
		}
		switch key {
		case "+":
			return m.Action(d.info, "add")
		case "x":
			return m.Action(d.info, "stop")
		case "w":
			return m.Action(d.info, "diff")
		default:
			return m.Action(d.info, "verify")
		}
	case "v":
		if d.isLatestAttempt() {
			return m.Action(d.info, "review")
		}
	case "/":
		return m.toggleTaskAttempts()
	case "esc":
		s.stopStream()
		s.generation++
		s.listLoading = false
		s.listDirty = true
		d.loading = false
		d.request++
		s.savedDetail = d
		s.detail = nil
		if s.directDetail {
			return tea.Batch(m.changeTaskGroup(""), taskTick(s.generation), taskAnimationTick(s.generation))
		}
		return tea.Batch(taskTick(s.generation), taskAnimationTick(s.generation))
	case "enter", "p":
		m.enterTaskProcess()
		return nil
	case "r":
		return m.refreshTaskHistoryAndAttempts()
	case "[":
		return m.stepTaskAttempt(-1)
	case "]":
		return m.stepTaskAttempt(1)
	case "end":
		d.list.ScrollToBottom()
		d.follow = true
		return tea.Batch(m.loadTaskHistory(taskAttemptCursor(d.attempt)), m.scheduleTaskFrame())
	case "home":
		d.follow = false
		if d.list.ScrollY() == 0 && d.historyHasMore() && !d.loading {
			return m.loadTaskHistory(d.page.Before)
		}
		d.list.ScrollToTop()
	case "up":
		return m.scrollTaskDetail(-1)
	case "pgup":
		return m.scrollTaskDetail(-max(1, d.list.Height()))
	case "down":
		return m.scrollTaskDetail(1)
	case "pgdown":
		return m.scrollTaskDetail(max(1, d.list.Height()))
	}
	return nil
}

func (m *Model) taskListKey(key string) tea.Cmd {
	s := m.overlay
	if (key == "+" || key == "x") && !canEdit(m.Runtime, s.selectedItem()) {
		return nil
	}
	switch key {
	case "+":
		return m.Action(s.selectedItem(), "add")
	case "x":
		return m.Action(s.selectedItem(), "stop")
	case "i":
		if _, ok := m.Runtime.(DemandController); !ok {
			return nil
		}
		return m.OpenInbox(s.sessionID)
	case "?":
		m.ShowInfo(m.language.Text("任务快捷键", "Task shortcuts"), strings.ReplaceAll(m.taskListHints(false, s.selectedIndex()), " · ", "\n"))
		return nil
	case "v":
		if review := s.groupReview(); review != nil {
			m.ShowInfo(m.language.Text("执行统计", "Execution statistics"), m.groupScope(s)+"\n\n"+m.groupReviewText(review))
		}
		return nil
	case "g", "a", "f":
		if key == "f" {
			s.attentionOnly = !s.attentionOnly
		} else if key == "a" {
			s.allSessions = !s.allSessions
			s.parentRow, s.restoreRow, s.parentOffset = "", "", 0
			s.parentTitle = ""
			s.groupID = ""
		} else if s.groupID != "" {
			s.parentOffset = 0
			return m.changeTaskGroup("")
		} else {
			group := s.selectedItem().GroupID
			if s.allSessions || group == "" {
				return nil
			}
			return m.changeTaskGroup(group)
		}
		s.listOffset = 0
		return m.loadTasks()
	case "d":
		return m.requestTaskDelete()
	case "esc":
		if s.query != "" || s.attentionOnly {
			s.query = ""
			s.attentionOnly = false
			s.listOffset = 0
			return m.loadTasks()
		}
		if s.groupID != "" {
			return m.changeTaskGroup("")
		}
		m.Close()
	case "/":
		s.searching = true
	case "r":
		return m.loadTasks()
	case "enter":
		return m.openSelectedTask()
	case "up", "down", "pgup", "pgdown", "home", "end":
		return m.moveTaskSelection(key)
	}
	return nil
}

func (m *Model) moveTaskSelection(key string) tea.Cmd {
	s := m.overlay
	if len(s.listPage.Items) == 0 {
		// Do not let key repeat page past a pending response.
		return nil
	}
	index, last := max(0, s.selectedIndex()), len(s.listPage.Items)-1
	step := 1
	if key == "pgup" || key == "pgdown" {
		view := m.taskListLayout(m.width, m.height)
		step = view.rows
		if view.canPreview {
			// A change of selection can introduce two preview rows.
			step -= 2
		}
	}
	// Always visit the edge of a loaded page before requesting another.
	switch key {
	case "up", "pgup":
		if index == 0 && s.listOffset > 0 {
			s.listOffset = max(0, s.listOffset-ListPageSize)
			return m.loadTasks()
		}
		index = max(0, index-step)
	case "down", "pgdown":
		if index == last && s.listPage.HasMore {
			s.listOffset = s.listPage.NextOffset
			return m.loadTasks()
		}
		index = min(last, index+step)
	case "home":
		index = 0
	case "end":
		index = last
	}
	s.selected = s.selectionKey(s.listPage.Items[index])
	return nil
}

// Scroll the detail with the same steps and follow transitions as the main view.
func (m *Model) scrollTaskDetail(lines int) tea.Cmd {
	d := m.overlay.detail
	if lines < 0 {
		d.follow = false
		if d.list.ScrollY() == 0 && d.historyHasMore() && !d.loading {
			return m.loadTaskHistory(d.page.Before)
		}
	} else if d.list.AtBottom() && len(d.cursors) > 1 && !d.loading {
		return m.loadTaskHistory(d.cursors[len(d.cursors)-2])
	}
	d.list.ScrollBy(lines)
	d.follow = d.list.AtBottom() && d.atLatestTail()
	if d.follow {
		return m.scheduleTaskFrame()
	}
	return nil
}

func (m *Model) Paste(content string) tea.Cmd {
	if !m.overlay.searching {
		return nil
	}
	return m.appendTaskQuery(strings.Join(strings.Fields(content), " "))
}

func (m *Model) Wheel(key tea.KeyPressMsg, lines int) tea.Cmd {
	s := m.overlay
	if s.shell != nil {
		return m.shellPageKey(key)
	}
	if d := s.detail; !s.searching && d != nil && d.showingOverview() {
		return m.scrollTaskDetail(lines)
	}
	return m.Key(key)
}
