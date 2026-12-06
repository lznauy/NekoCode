package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"nekocode/interaction/tui/components/message"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/util/i18n"
	"nekocode/util/text"
)

// Only the command verb and safe navigation targets belong in panel chrome.
// In particular, connector arguments can contain credentials.
type commandPanel struct {
	inbox                    *inboxPage
	actions                  *taskActions
	activity                 *activityBrowser
	title, parent, selection string
	content, copyText, draft string
	body                     viewport.Model
	busy                     bool
	confirm                  func() tea.Cmd
	nextPage                 func() tea.Cmd
	cancel                   func()
	dismissed                bool
}

func newCommandPanel(input string) *commandPanel {
	f := strings.Fields(input)
	if len(f) == 0 || !(protocol.IsSlashCommandInput(input) || strings.HasPrefix(f[0], "$")) {
		return nil
	}
	name := strings.ToLower(f[0])
	if name == "/compact" {
		return nil
	}
	p := &commandPanel{title: name, body: viewport.New()}
	p.body.SoftWrap = true
	args := f[1:]
	switch name {
	case "/im":
		p.parent = "/im"
		if len(args) > 0 {
			verb := strings.ToLower(args[0])
			switch verb {
			case "connect", "disconnect":
				p.parent += " " + verb
				if len(args) > 1 && verb == "connect" {
					p.parent += " " + args[1]
				} else if verb == "disconnect" {
					p.selection = strings.TrimSpace(input)
				}
			}
		}
	case "/mcp-login", "/mcp-cancel", "/mcp-logout":
		p.parent, p.selection = "/mcp", strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), f[0]))
	case "/mcp":
		p.parent = name
		if len(args) > 0 && strings.HasPrefix(args[0], "--if-match=") {
			args = args[1:]
		}
		if len(args) > 1 {
			p.selection = strings.Join(args[1:], " ")
		}
	case "/disconnect":
		p.parent, p.selection = name, strings.TrimSpace(input)
	case "/connect":
		p.parent = name
		if len(args) > 0 {
			p.parent = "/connect " + args[0]
		}
	case "/a2a", "/worktree", "/index":
		p.parent = name
		if len(args) > 0 {
			p.title += " " + args[0]
		}
		if len(args) > 1 {
			p.selection = args[1]
			if name == "/a2a" && args[0] == "status" {
				p.parent = "/a2a tasks"
			}
			if name == "/worktree" && args[0] != "list" {
				p.parent += " " + args[0]
				p.selection = strings.Join(f[:3], " ")
			}
		}
	case "/background", "/inbox", "/demand-resume", "/demand-discard", "/task-find", "/task-export", "/task-add", "/task-review", "/task-stop", "/tasks-stop",
		"/context", "/todos", "/plan", "/export", "/new", "/fork": // Standalone result.
	default:
		p.parent = name
		if strings.HasPrefix(name, "$") {
			p.parent = "/skills"
		}
	}
	return p
}

func cleanPanelText(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, text.NormalizeTerminalOutput(s))
}

func (p *commandPanel) setContent(s string) {
	p.content = strings.TrimSpace(cleanPanelText(s))
	p.copyText = p.content
	if url := message.LastBareURL(p.content); p.title != "/todos" && url != "" {
		p.copyText = url
	}
	p.busy = false
	body := p.content
	switch p.title {
	case "/context":
		body = message.ColorizeContextGlyphs(body)
	case "/todos":
		body = todoPanelRows(body, p.body.Width())
	}
	p.body.SetContent(body)
	p.body.GotoTop()
}

func (m *Model) showCommandResult(input, content string) bool {
	p := newCommandPanel(input)
	if p == nil {
		return false
	}
	p.setContent(content)
	p.draft = m.Input.Value()
	m.panel = p
	m.clipboardGeneration++
	return true
}

func (m *Model) returnFromPanel(p *commandPanel) {
	p.dismissed = true
	m.panel = nil
	if p.cancel != nil {
		p.cancel()
		return
	}
	if p.parent == "" || len(m.Input.ImageAttachments()) != 0 || (m.tasks != nil && m.tasks.open) {
		return
	}
	// Keep a draft composed while an operation was running.
	if m.Input.Value() != "" && m.Input.Value() != p.parent && m.Input.Value() != p.draft {
		return
	}
	if m.openCommandMenu(p.parent) {
		m.Input.SetValue(p.parent)
		m.Input.SetCursorEnd()
		m.Suggestions.SelectValue(p.selection)
	}
}

func (m *Model) handlePanelKey(msg tea.KeyPressMsg) tea.Cmd {
	p := m.panel
	if p.inbox != nil {
		return m.inboxKey(msg)
	}
	if p.actions != nil {
		return m.taskActionKey(msg)
	}
	if p.activity != nil {
		return m.activityKey(msg)
	}
	switch msg.String() {
	case "alt+p":
		if p.title == "/todos" {
			m.returnFromPanel(p)
		}
	case "ctrl+c", "esc", "left":
		m.returnFromPanel(p)
	case "y", "Y":
		if p.confirm != nil {
			m.panel = nil
			return p.confirm()
		}
	case "n", "N":
		if p.nextPage != nil {
			return p.nextPage()
		}
		if p.confirm != nil {
			m.returnFromPanel(p)
		}
	case "c":
		if p.confirm == nil && p.copyText != "" {
			return tea.SetClipboard(p.copyText)
		}
	default:
		p.body, _ = p.body.Update(msg)
	}
	return nil
}

func (m *Model) panelView() tea.View {
	p := m.panel
	w, h := m.commandPanelSize()
	width, height := taskContentSize(w, h)
	if p.body.Width() != width {
		p.body.SetWidth(width)
	}
	if p.body.Height() != height {
		p.body.SetHeight(height)
	}
	status := ""
	if p.busy {
		status = m.Spinner.View() + m.language.Text(" 正在执行…", " Running…")
	}
	hint := m.language.Text("Esc 返回 · c 复制", "Esc back · c copy")
	if p.busy {
		hint = m.language.Text("Esc 返回，操作继续", "Esc back (operation continues)")
	}
	if !p.busy && p.body.TotalLineCount() > height {
		hint += m.language.Text(" · ↑↓ 滚动 · PgUp/PgDn 翻页", " · ↑↓ scroll · PgUp/PgDn page")
	}
	if p.nextPage != nil {
		hint = m.language.Text("n 下一页 · ", "n next page · ") + hint
	}
	if p.confirm != nil {
		hint = m.language.Text("y 确认 · Esc 取消", "y confirm · Esc cancel")
	}
	var panel string
	if a := p.activity; a != nil && a.level == turnOverview && !p.busy && a.err == nil && a.overview != nil {
		panel = m.activityOverviewPanel(w, h)
	} else if a != nil && a.level == turnList && !p.busy && a.err == nil && len(a.turns) > 0 {
		panel = m.activityTurnListPanel(w, h)
	} else {
		var body string
		if p.inbox != nil {
			status, body, hint = m.inboxBody(width, height)
		} else if p.actions != nil {
			status, body, hint = m.taskActionBody(width, height)
		} else if p.activity != nil {
			status, body, hint = m.activityBody(width, height)
		} else {
			body = p.body.View()
		}
		panel = renderPanelFrame(w, h, p.title, status, body, hint)
	}
	v := tea.NewView(m.centeredPanel(panel))
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

func (m *Model) centeredPanel(panel string) string {
	w, h := m.taskTerminalSize()
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, panel)
}

// Model work is identified by the runtime's input acknowledgement. Until then,
// a slash or skill command may return just validation or management output.
func (m *Model) trackCommand(id controlruntime.RunID, input string) {
	p := newCommandPanel(input)
	m.commandRun, m.runPanel = id, p
	if p != nil && strings.HasPrefix(p.title, "$") && m.browsePage == "/skills" && len(strings.Fields(input)) == 1 {
		p.selection = strings.TrimPrefix(p.title, "$")
		p.parent = m.browsePage
	}
	if id == "" || p == nil {
		return
	}
	switch p.title {
	case "/plan", "/goal", "/new", "/sessions", "/fork", "/mode", "/model", "/permission", "/effort", "/export":
		return
	}
	if strings.HasPrefix(p.title, "$") {
		return
	}
	p.busy = true
	m.panel = p
	if p.title == "/index rebuild" {
		p.body.SetContent(m.language.Text("正在重建项目索引…", "Rebuilding the project index…"))
	}
}

// A dismissed pending panel consumes only its own command's reply. Separate
// clients and goal notifications still use their ordinary conversation route.
func (m *Model) commandReply(text string) {
	p := m.runPanel
	p.setContent(text)
	if p.title == "/export" && filepath.IsAbs(p.content) && !strings.Contains(p.content, "\n") {
		m.showCopyNotice(m.language.Text("会话已导出", "Session exported"), p.content)
		return
	}
	if strings.HasPrefix(p.title, "$") && strings.HasPrefix(p.content, "Loaded skill ") {
		if p.selection != "" && m.canOpenResultMenu("") && m.openCommandMenu(p.parent) {
			m.Input.SetValue(p.parent)
			m.Suggestions.SelectValue(p.selection)
		} else {
			m.commandNotice = p.content
		}
		return
	}
	if p.title == "/a2a check" && p.selection != "" && m.panel == p && m.canOpenResultMenu("") && m.openCommandMenu(p.parent) {
		m.panel = nil
		m.Input.SetValue(p.parent)
		m.Suggestions.SelectValue(p.selection)
		if m.Suggestions.SetSelectedDetail(p.selection, p.content) {
			m.checkedAgent = p
			return
		}
	}
	if !p.dismissed && (m.panel == nil || m.panel == p) {
		m.panel = p
	} else {
		m.commandNotice = p.title + " · " + strings.Join(strings.Fields(p.content), " ")
	}
}

func (m *Model) showCopyNotice(label, value string) {
	m.noticeCopy = value
	m.commandNotice = label + m.language.Text(" · Ctrl+Y 复制 · ", " · Ctrl+Y copy · ") + value
}

// All entry points (typed, selected and queued) confirm against the same
// displayed session before submitting the original operation.
func (m *Model) confirmCommand(value string, owner *string, run func() tea.Cmd) bool {
	f := strings.Fields(value)
	if len(f) == 0 {
		return false
	}
	var description string
	switch {
	case strings.EqualFold(f[0], "/rewind") && len(f) <= 2:
		description = m.language.Text("将工作区文件恢复到最近的检查点。", "Restore workspace files to the latest checkpoint.")
		if len(f) == 2 {
			description = fmt.Sprintf(m.language.Text("将工作区文件恢复到检查点 %s。", "Restore workspace files to checkpoint %s."), f[1])
		}
		if menu, ok := m.Runtime.CommandMenu(i18n.WithLanguage(context.Background(), m.language), "/rewind"); ok {
			for _, item := range menu.Items {
				if item.Value == strings.TrimSpace(value) {
					description += "\n" + item.Label + " · " + item.Description
					break
				}
			}
		}
	case strings.EqualFold(f[0], "/worktree") && len(f) == 4 && f[1] == "remove" && f[3] == "--discard":
		description = fmt.Sprintf(m.language.Text("永久丢弃任务 %s 尚未应用的修改并移除工作树。", "Permanently discard unapplied changes and remove the worktree for task %s."), f[2])
	case f[0] == "/tasks-stop" && len(f) == 1:
		rt, ok := m.Runtime.(backgroundController)
		if !ok {
			return false
		}
		id := rt.CurrentSessionID()
		if owner != nil {
			id = *owner
		}
		owner = &id
		targets, err := m.batchStopTargets(id)
		if err != nil {
			return m.showCommandResult(value, err.Error())
		}
		if len(targets) == 0 {
			return m.showCommandResult(value, m.language.Text("当前会话没有可停止的后台工作。", "No background work to stop in this session."))
		}
		description = m.language.Text("将停止本会话的 Super Agent 协调轮次和全部后台子任务，取消排队请求，并结束这批结果的自动验收。", "Stop this session’s Super Agent coordination turn and all background subtasks, cancel queued requests, and end automatic review for this batch.") + "\n\n" + strings.Join(targets, "\n")
	default:
		return false
	}
	p := newCommandPanel(value)
	p.setContent(description)
	p.draft = m.Input.Value()
	p.confirm = func() tea.Cmd {
		if src, ok := m.Runtime.(sessionSelectionReader); owner != nil && ok && src.CurrentSessionID() != *owner {
			m.commandNotice = m.language.Text("会话已切换，操作已取消。", "Session changed. Operation cancelled.")
			return nil
		}
		return run()
	}
	m.panel = p
	m.clipboardGeneration++
	return true
}

// Menu feedback may arrive while another draft owns the composer.
func (m *Model) canOpenResultMenu(command string) bool {
	return len(m.Input.ImageAttachments()) == 0 && (m.Input.Value() == "" || strings.TrimSpace(m.Input.Value()) == strings.TrimSpace(command))
}

func (m *Model) mcpNotice(server, content string) {
	if p := m.panel; p != nil && p.parent == "/mcp" && p.selection == server {
		p.setContent(content)
		return
	}
	if url := message.LastBareURL(content); url != "" {
		m.noticeCopy = url
		m.commandNotice = server + m.language.Text(" 授权链接已就绪 · Ctrl+Y 复制", " authorization link ready · Ctrl+Y copy")
	} else {
		m.commandNotice = cleanPanelText(content)
		m.noticeCopy = ""
	}
	if page := strings.TrimSpace(m.Input.Value()); page == "/mcp" && m.Suggestions.IsMenu() {
		m.loadCommandMenu(page, true)
	}
}
