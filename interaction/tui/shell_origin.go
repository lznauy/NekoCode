package tui

import (
	tea "charm.land/bubbletea/v2"
	"nekocode/protocol"
	rt "nekocode/runtime"
)

type shellOriginLoaded struct {
	page    *shellProcessPage
	id      string
	item    rt.SubagentSummary
	attempt *rt.SubagentAttemptSummary
	err     error
}

func (m *Model) openShellOrigin(row protocol.ShellProcess) tea.Cmd {
	s := m.tasks
	if row.Actor == "" {
		cmd := m.openActivity()
		if cmd != nil {
			m.panel.activity.origin = &row
			m.closeTasks()
		}
		return cmd
	}
	reader, ok := m.Runtime.(rt.SubagentReader)
	attempts, canLoad := m.Runtime.(rt.SubagentAttemptReader)
	if !ok || !canLoad {
		return nil
	}
	parent, page := s.sessionID, s.shell
	page.notice = m.language.Text("查找原轮次…", "Locating originating execution…")
	return func() tea.Msg {
		msg := shellOriginLoaded{page: page, id: row.ID}
		filter := rt.SubagentFilter{SessionID: parent, Query: row.Actor, Limit: 100}
		for {
			items, err := reader.Subagents(filter)
			if err != nil {
				msg.err = err
				return msg
			}
			for _, item := range items.Items {
				if item.ID == row.Actor && item.SessionID == parent {
					msg.item = item
					break
				}
			}
			if msg.item.ID != "" || !items.HasMore || items.NextOffset <= filter.Offset {
				break
			}
			filter.Offset = items.NextOffset
		}
		if msg.item.ID == "" || row.AttemptID == "" {
			return msg
		}
		for before := 0; ; {
			batch, err := attempts.SubagentAttempts(parent, row.Actor, before, 100)
			if err != nil {
				msg.err = err
				return msg
			}
			for i := range batch.Attempts {
				if batch.Attempts[i].ID == row.AttemptID {
					msg.attempt = &batch.Attempts[i]
					return msg
				}
			}
			if !batch.HasMore || batch.Before <= 0 || before != 0 && batch.Before >= before {
				break
			}
			before = batch.Before
		}
		return msg
	}
}

func (m *Model) showShellOrigin(msg shellOriginLoaded) tea.Cmd {
	s := m.tasks
	if s == nil || s.shell != msg.page || !msg.page.detail || msg.page.selected != msg.id {
		return nil
	}
	row := msg.page.current()
	if row == nil {
		return nil
	}
	if msg.err != nil || msg.item.ID == "" || row.AttemptID != "" && msg.attempt == nil {
		msg.page.notice = m.language.Text("原子任务执行记录不可用", "Originating subtask history unavailable")
		return nil
	}
	s.shell = nil
	s.selected = s.selectionKey(msg.item)
	// Enter a fresh process view even if the previously open subtask was
	// showing an inspector, another attempt, or an older page.
	s.detail, s.savedDetail = nil, nil
	cmd := m.openTaskItem(msg.item, msg.attempt)
	m.enterTaskProcess()
	return cmd
}
