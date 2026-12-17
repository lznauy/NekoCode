package commandpanel

import (
	"nekocode/client/tui/components"
	"nekocode/internal/i18n"
)

func (p *Model) View(w, h int, lang i18n.Language, spinner string) string {
	width, height := components.ContentSize(w, h)
	p.Resize(width, height)
	if p.inbox != nil {
		status, body, hint := p.inboxBody(width, height, lang)
		return components.RenderFrame(w, h, p.Title, status, body, hint)
	}
	if p.Action != nil {
		var result string
		if p.Action.Result && !p.Busy {
			result = p.Body.View()
		}
		status, body, hint := p.Action.View(width, height, lang, p.Busy, result)
		return components.RenderFrame(w, h, p.Title, status, body, hint)
	}

	status := ""
	if p.Busy {
		status = spinner + lang.Text(" 正在执行…", " Running…")
	}
	hint := lang.Text("Esc 返回 · c 复制", "Esc back · c copy")
	if p.Busy {
		hint = lang.Text("Esc 返回，操作继续", "Esc back (operation continues)")
		if p.Title == "/btw" {
			hint = lang.Text("Esc 取消旁路提问", "Esc cancel side question")
		}
	}
	if !p.Busy && p.Body.TotalLineCount() > height {
		hint += lang.Text(" · ↑↓ 滚动 · PgUp/PgDn 翻页", " · ↑↓ scroll · PgUp/PgDn page")
	}
	if p.Confirm != nil {
		hint = lang.Text("y 确认 · Esc 取消", "y confirm · Esc cancel")
	}

	var body string
	if a := p.Activity; a != nil {
		if a.level == turnOverview && !p.Busy && a.err == nil && a.Overview != nil {
			return p.activityOverviewPanel(w, h)
		}
		if a.level == turnList && !p.Busy && a.err == nil && len(a.turns) > 0 {
			return p.activityTurnListPanel(w, h)
		}

		status, body, hint = p.activityBody(width, height)
	} else {
		body = p.Body.View()
	}
	return components.RenderFrame(w, h, p.Title, status, body, hint)
}
