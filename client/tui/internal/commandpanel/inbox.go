package commandpanel

import (
	"context"
	"errors"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components"
	"nekocode/client/tui/internal/taskpanel"
	"nekocode/internal/i18n"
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

type InboxLoaded struct {
	panel    *Model
	rows     []rt.BackgroundDemand
	selected rt.RunID
	notice   string
	err      error
}

func NewInbox(source taskpanel.Runtime, lang i18n.Language, session string, id rt.RunID) (*Model, tea.Cmd) {
	p := NewText(lang.Text("需求收件箱", "Request inbox"))
	p.inbox = &inboxPage{session: session, detail: id != ""}

	return p, p.loadInbox(source, lang, "", id)
}

func (p *Model) loadInbox(source taskpanel.Runtime, lang i18n.Language, action string, id rt.RunID) tea.Cmd {
	session := p.inbox.session
	reader, ok := source.(taskpanel.DemandController)
	tr := lang.Text
	p.Busy = true
	return func() tea.Msg {
		msg := InboxLoaded{panel: p, selected: id}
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

func (p *Model) ApplyInbox(msg InboxLoaded, lang i18n.Language) {
	if p == nil || p != msg.panel {
		return
	}
	a := p.inbox
	p.Busy = false
	if msg.err != nil {
		a.notice = components.SingleLine(msg.err.Error())
		return
	}
	a.rows, a.notice = msg.rows, msg.notice
	a.index = 0
	for i, row := range a.rows {
		if row.ID == msg.selected {
			a.index = i
			if a.detail {
				p.SetContent(ansi.Strip(row.Input.Text))
			}
			return
		}
	}
	if a.detail {
		a.detail = false
		a.notice = lang.Text("找不到该请求", "Request not found")
	}
}

func (p *Model) inboxKey(msg tea.KeyPressMsg, lang i18n.Language, source taskpanel.Runtime) tea.Cmd {
	a := p.inbox
	key := msg.String()
	if p.Busy {
		return nil
	}
	if len(a.rows) == 0 {
		if key == "r" {
			return p.loadInbox(source, lang, "", "")
		}
		return nil
	}
	row := a.rows[a.index]
	if a.detail {
		switch {
		case key == "r" && row.Status == "pending":
			return p.loadInbox(source, lang, "resume", row.ID)
		case key == "d" && canDiscardDemand(row.Status):
			return p.loadInbox(source, lang, "discard", row.ID)
		default:
			p.Body, _ = p.Body.Update(msg)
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
		p.SetContent(ansi.Strip(row.Input.Text))
	case "r":
		return p.loadInbox(source, lang, "", row.ID)
	}
	return nil
}

func (p *Model) inboxBody(width, height int, lang i18n.Language) (status, body, hint string) {
	a := p.inbox
	tr := lang.Text
	back := tr("Esc 返回", "Esc back")
	if p.Busy {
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
		status = components.SingleLine(string(row.ID)) + "  " + demandStatus(lang, row.Status)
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
		return status, p.Body.View(), components.FitHints(hint+back, width)
	}
	start := max(0, a.index-height+1)
	var lines []string
	for i := start; i < min(len(a.rows), start+height); i++ {
		row := a.rows[i]
		state := demandStatus(lang, row.Status)
		cursor := "  "
		if i == a.index {
			cursor = "› "
		}
		lines = append(lines, taskpanel.RenderRow(cursor+state+"  "+components.SingleLine(row.Input.Text), state, row.Status, width, i == a.index))
	}
	return a.notice, strings.Join(lines, "\n"), components.FitHints(tr("↑↓ 选择 · Enter 查看 · r 刷新 · ", "↑↓ select · Enter view · r refresh · ")+back, width)
}

func canDiscardDemand(status string) bool {
	return status == "pending" || status == "failed" || status == "interrupted"
}

func demandStatus(lang i18n.Language, status string) string {
	switch status {
	case "pending":
		return lang.Text("待处理", "Pending")
	case "claimed":
		return lang.Text("处理中", "Processing")
	case "done":
		return lang.Text("已完成", "Done")
	case "cancelled":
		return lang.Text("已取消", "Cancelled")
	}
	return taskpanel.Status(lang, status)
}
