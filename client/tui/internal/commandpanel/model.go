package commandpanel

import (
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/components"
	"nekocode/client/tui/components/message"
	"nekocode/client/tui/internal/taskpanel"
	"nekocode/internal/slash"
	"nekocode/protocol"
)

// Only the command verb and safe navigation targets belong in panel chrome.
// In particular, connector arguments can contain credentials.
type Model struct {
	inbox                    *inboxPage
	Action                   *taskpanel.Action
	Draft                    string
	Confirm                  func() tea.Cmd
	Cancel                   func()
	Dismissed                bool
	Activity                 *activityBrowser
	Title, Parent, Selection string
	Content, CopyText        string
	Body                     viewport.Model
	Busy                     bool
}

func NewText(title string) *Model {
	p := &Model{Title: title, Body: viewport.New()}
	p.Body.SoftWrap = true
	return p
}

func New(input string) *Model {
	head, args := slash.CutWord(input)
	if !protocol.IsSlashCommandInput(head) && !strings.HasPrefix(head, "$") {
		return nil
	}
	name := strings.ToLower(head)
	if name == "/compact" {
		return nil
	}
	p := NewText(name)
	switch name {
	case "/im":
		p.Parent = "/im"
		verb, rest := slash.CutWord(args)
		switch strings.ToLower(verb) {
		case "connect":
			p.Parent += " connect"
			if platform, _ := slash.CutWord(rest); platform != "" {
				p.Parent += " " + platform
			}
		case "disconnect":
			p.Parent += " disconnect"
			p.Selection = strings.TrimSpace(input)
		}
	case "/mcp":
		p.Parent, p.Selection = "/mcp", slash.ParseMCP(args).Server
	case "/mcp-login", "/mcp-cancel", "/mcp-logout":
		p.Parent, p.Selection = "/mcp", args
	case "/disconnect":
		p.Parent, p.Selection = name, strings.TrimSpace(input)
	case "/connect":
		p.Parent = name
		if platform, _ := slash.CutWord(args); platform != "" {
			p.Parent += " " + platform
		}
	case "/a2a", "/worktree", "/index":
		p.Parent = name
		action, rest := slash.CutWord(args)
		if action != "" {
			p.Title += " " + action
		}
		if target, _ := slash.CutWord(rest); target != "" {
			p.Selection = target
			if name == "/a2a" && action == "status" {
				p.Parent = "/a2a tasks"
			}
			if name == "/worktree" && action == "list" && target == "--all" {
				p.Title += " --all"
			}
			if name == "/worktree" && action != "list" {
				p.Parent += " " + action
				p.Selection = name + " " + action + " " + target
			}
		}
	case "/background", "/inbox", "/demand-resume", "/demand-discard", "/task-find", "/task-export", "/task-add", "/task-review", "/task-stop", "/tasks-stop",
		"/btw", "/context", "/todos", "/plan", "/export", "/new", "/fork": // Standalone result.
	default:
		p.Parent = name
		if strings.HasPrefix(name, "$") {
			p.Parent = "/skills"
			if args == "" {
				p.Selection = strings.TrimPrefix(head, "$")
			}
		}
	}
	return p
}

func (p *Model) SetContent(s string) {
	p.Content = strings.TrimSpace(components.CleanText(s))
	p.CopyText = p.Content
	if url := message.LastBareURL(p.Content); p.Title != "/todos" && url != "" {
		p.CopyText = url
	}
	p.Busy = false
	body := p.Content
	switch p.Title {
	case "/context":
		body = message.ColorizeContextGlyphs(body)
	case "/todos":
		body = todoPanelRows(body, p.Body.Width())
	}
	p.Body.SetContent(body)
	p.Body.GotoTop()
}

func (p *Model) Resize(width, height int) {
	if p.Body.Width() != width {
		p.Body.SetWidth(width)
	}
	if p.Body.Height() != height {
		p.Body.SetHeight(height)
	}
}
