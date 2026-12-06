package tui

import (
	"context"
	"errors"
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	rt "nekocode/runtime"
)

// The parent task overlay stays open while the inbox owns keyboard focus.
type inboxPage struct {
	session string
	rows    []rt.BackgroundDemand
	index   int
	detail  bool
	notice  string
}

type inboxLoaded struct {
	panel    *commandPanel
	rows     []rt.BackgroundDemand
	selected rt.RunID
	notice   string
	err      error
}

func (m *Model) openInbox(session string, id rt.RunID) tea.Cmd {
	p := &commandPanel{title: m.language.Text("需求收件箱", "Request inbox"), inbox: &inboxPage{session: session, detail: id != ""}, body: viewport.New()}
	p.body.SoftWrap = true
	m.panel = p
	return m.loadInbox("", id)
}

func (m *Model) loadInbox(action string, id rt.RunID) tea.Cmd {
	p := m.panel
	session := p.inbox.session
	reader, ok := m.Runtime.(demandController)
	tr := m.language.Text
	p.busy = true
	return func() tea.Msg {
		msg := inboxLoaded{panel: p, selected: id}
		if !ok {
			msg.err = errors.New(tr("需求收件箱不可用", "Request inbox unavailable"))
			return msg
		}
		if session == "" || reader.CurrentSessionID() != session {
			msg.err = errors.New(tr("请重新打开当前会话的收件箱", "Reopen the inbox for the current session"))
			return msg
		}
		switch action {
		case "resume":
			msg.err = reader.ResumeBackgroundDemand(context.Background(), session, id)
			msg.notice = tr("请求已重新排队", "Request queued again")
		case "discard":
			msg.err = reader.DiscardBackgroundDemand(context.Background(), session, id)
			msg.notice = tr("已忽略请求", "Request discarded")
		}
		if msg.err == nil {
			msg.rows, msg.err = reader.BackgroundDemands(session)
		}
		return msg
	}
}

func (m *Model) applyInbox(msg inboxLoaded) {
	if m.panel != msg.panel {
		return
	}
	p := msg.panel
	a := p.inbox
	p.busy = false
	if msg.err != nil {
		a.notice = shellLine(msg.err.Error())
		return
	}
	a.rows, a.notice = msg.rows, msg.notice
	a.index = 0
	for i, row := range a.rows {
		if row.ID == msg.selected {
			a.index = i
			if a.detail {
				p.setContent(ansi.Strip(row.Input.Text))
			}
			return
		}
	}
	if a.detail {
		a.detail = false
		a.notice = m.language.Text("找不到该请求", "Request not found")
	}
}

func (m *Model) inboxKey(msg tea.KeyPressMsg) tea.Cmd {
	p := m.panel
	a := p.inbox
	key := msg.String()
	switch key {
	case "ctrl+g", "ctrl+c":
		m.panel = nil
		if key == "ctrl+g" && m.tasks != nil && m.tasks.open {
			m.closeTasks()
		}
		return nil
	case "esc", "left":
		if a.detail && !p.busy {
			a.detail = false
			a.notice = ""
		} else {
			m.panel = nil
		}
		return nil
	}
	if p.busy {
		return nil
	}
	if len(a.rows) == 0 {
		if key == "r" {
			return m.loadInbox("", "")
		}
		return nil
	}
	row := a.rows[a.index]
	if a.detail {
		switch {
		case key == "r" && row.Status == "pending":
			return m.loadInbox("resume", row.ID)
		case key == "d" && canDiscardDemand(row.Status):
			return m.loadInbox("discard", row.ID)
		default:
			p.body, _ = p.body.Update(msg)
		}
		return nil
	}
	switch key {
	case "up":
		a.index = max(0, a.index-1)
	case "down":
		a.index = min(len(a.rows)-1, a.index+1)
	case "enter", "right":
		a.detail = true
		a.notice = ""
		p.setContent(ansi.Strip(row.Input.Text))
	case "r":
		return m.loadInbox("", row.ID)
	}
	return nil
}

func (m *Model) inboxBody(width, height int) (status, body, hint string) {
	p := m.panel
	a := p.inbox
	tr := m.language.Text
	back := tr("Esc 返回", "Esc back")
	if p.busy {
		return "", tr("处理中…", "Working…"), back
	}
	if len(a.rows) == 0 {
		body = tr("暂无排队需求记录", "No queued requests")
		if a.notice != "" {
			body = a.notice
		}
		return "", body, tr("r 刷新 · ", "r refresh · ") + back
	}
	row := a.rows[a.index]
	if a.detail {
		status = shellLine(string(row.ID)) + "  " + m.demandStatus(row.Status)
		if a.notice != "" {
			status = a.notice + "  ·  " + status
		}
		hint = tr("↑↓ 滚动 · ", "↑↓ scroll · ")
		if row.Status == "pending" {
			hint += tr("r 重新排队 · ", "r queue again · ")
		}
		if canDiscardDemand(row.Status) {
			hint += tr("d 忽略 · ", "d discard · ")
		}
		return status, p.body.View(), fitTaskHints(hint+back, width)
	}
	start := max(0, a.index-height+1)
	var lines []string
	for i := start; i < min(len(a.rows), start+height); i++ {
		row := a.rows[i]
		state := m.demandStatus(row.Status)
		cursor := "  "
		if i == a.index {
			cursor = "› "
		}
		lines = append(lines, renderTaskRow(cursor+state+"  "+shellLine(row.Input.Text), state, row.Status, width, i == a.index))
	}
	return a.notice, strings.Join(lines, "\n"), fitTaskHints(tr("↑↓ 选择 · Enter 查看 · r 刷新 · ", "↑↓ select · Enter view · r refresh · ")+back, width)
}

func canDiscardDemand(status string) bool {
	return status == "pending" || status == "failed" || status == "interrupted"
}

func (m *Model) demandStatus(status string) string {
	switch status {
	case "pending":
		return m.language.Text("待处理", "Pending")
	case "claimed":
		return m.language.Text("处理中", "Processing")
	case "done":
		return m.language.Text("已完成", "Done")
	case "cancelled":
		return m.language.Text("已取消", "Cancelled")
	}
	return m.taskStatus(status)
}
