package commandpanel

import (
	tea "charm.land/bubbletea/v2"

	"nekocode/internal/i18n"
	"nekocode/tui/internal/taskpanel"
)

// Key reports whether the host should return to the previous view.
func (p *Model) Key(msg tea.KeyPressMsg, w, h int, lang i18n.Language, rt taskpanel.Runtime, paste func() tea.Cmd) (closePanel bool, cmd tea.Cmd) {
	key := msg.String()
	switch {
	case p.inbox != nil:
		if key == "ctrl+g" || key == "ctrl+c" {
			return true, nil
		}
		if key == "esc" || key == "left" {
			if !p.inbox.detail || p.Busy {
				return true, nil
			}
			p.inbox.detail = false
			p.inbox.notice = ""
			return false, nil
		}
		return false, p.inboxKey(msg, lang, rt)
	case p.Action != nil:
		if key == "ctrl+g" || key == "ctrl+c" || key == "esc" || (key == "left" && p.Action.FromCommand()) {
			return true, nil
		}
		return false, p.actionKey(msg, lang, rt, paste)
	case p.Activity != nil:
		cmd = p.activityKey(msg, w, h)
		return p.Activity == nil, cmd
	}
	switch key {
	case "alt+p":
		return p.Title == "/todos", nil
	case "ctrl+c", "esc", "left":
		return true, nil
	case "y", "Y":
		if p.Confirm != nil {
			return false, p.Confirm()
		}
	case "n", "N":
		return p.Confirm != nil, nil
	case "c":
		if p.Confirm == nil && p.CopyText != "" {
			return false, tea.SetClipboard(p.CopyText)
		}
	default:
		p.Body, _ = p.Body.Update(msg)
	}
	return false, nil
}

func (p *Model) RunAction(rt taskpanel.Runtime, lang i18n.Language) tea.Cmd {
	p.Busy = true
	return p.Action.Run(rt, lang)
}

func (p *Model) actionKey(msg tea.KeyPressMsg, lang i18n.Language, rt taskpanel.Runtime, paste func() tea.Cmd) tea.Cmd {
	if p.Busy {
		return nil
	}
	a, key := p.Action, msg.String()
	if a.Result {
		if (key == "n" || key == "N") && a.HasNext() {
			return p.RunAction(rt, lang)
		}
		if key == "c" {
			return tea.SetClipboard(p.Content)
		}
		var cmd tea.Cmd
		p.Body, cmd = p.Body.Update(msg)
		return cmd
	}
	if a.Submit(key, lang) {
		return p.RunAction(rt, lang)
	}
	if key == "enter" {
		return nil
	}
	return a.UpdateInput(msg, lang, paste)
}

func (p *Model) NavigateByWheel() bool {
	return p.Activity != nil || p.inbox != nil && !p.inbox.detail
}

// Wheel scrolls long activity reading views (turn overview / tool inspector)
// by multiple lines, matching the main transcript and task panel feel.
func (p *Model) Wheel(lines int) bool {
	a := p.Activity
	if a == nil || p.Busy || a.err != nil {
		return false
	}
	switch a.level {
	case turnOverview:
		if a.Overview != nil {
			a.Overview.ScrollBy(lines)
			return true
		}
	case callDetail:
		if a.inspector != nil {
			a.inspector.ScrollBy(lines)
			return true
		}
	}
	return false
}
