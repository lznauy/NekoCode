package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/agent/mode"
	"nekocode/client/tui/components"
	"nekocode/client/tui/components/message"
	"nekocode/client/tui/internal/commandpanel"
	"nekocode/client/tui/internal/taskpanel"
	"nekocode/internal/i18n"
	"nekocode/internal/secrets"
	"nekocode/internal/slash"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func (m *Model) finishLocalCommandInput(value string) {
	if len(m.Input.ImageAttachments()) == 0 {
		m.Input.Reset()
		return
	}
	if !settingCommand(value) {
		m.commandNotice = m.language.Text("图片未发送，草稿已保留。", "Images were not sent; draft kept.")
	}
}

// tryLocalCommandForSession executes during-task-safe commands immediately, without a
// run lifecycle — the fork that keeps status queries and local toggles off
// the prompt FIFO. It reports whether the input was fully handled: either
// executed, or rejected because the command needs an idle runtime while a
// task is in progress. The returned command runs after the message lands
// (e.g. copying an emitted authorization link to the clipboard).
func (m *Model) tryLocalCommandForSession(value string, sessionID string) (bool, tea.Cmd) {
	if m.Runtime.CurrentSessionID() != sessionID {
		m.commandNotice = m.language.Text("会话已切换，消息已保留在输入框中。", "Session changed; message kept in input.")
		return true, nil
	}
	handled, cmd := m.clientCommand(value, sessionID)
	if !handled {
		handled = m.changeModelSetting(value)
	}
	if !handled {
		out, status, err := m.executeInteractiveCommand(value, sessionID)
		if err != nil {
			if !m.showCommandResult(value, err.Error()) {
				m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: err.Error()})
			}
			return true, nil
		}
		handled, cmd = m.showLocalCommandResult(value, out, status)
		if handled && status == controlruntime.LocalCommandRequiresIdle {
			// A menu action can differ from the text in the composer.
			// Keep the rejected command ready for retry or explicit queuing.
			if m.Input.Value() != value && len(m.Input.ImageAttachments()) == 0 {
				m.Input.SetValue(value)
				m.Input.SetCursorEnd()
			}
			return true, cmd
		}
	}
	if handled && !m.Suggestions.IsMenu() {
		m.finishLocalCommandInput(value)
	}
	return handled, cmd
}

func (m *Model) executeInteractiveCommand(value string, sessionID string) (string, controlruntime.LocalCommandResult, error) {
	ctx := protocol.WithCommandStatusDisplay(i18n.WithLanguage(context.Background(), m.language))
	return m.Runtime.ExecuteInteractiveCommandIfCurrent(ctx, sessionID, value)
}

func (m *Model) showLocalCommandResult(value, out string, status controlruntime.LocalCommandResult) (bool, tea.Cmd) {
	switch status {
	case controlruntime.LocalCommandExecuted:
		if strings.TrimSpace(out) != "" {
			m.showCommandResult(value, out)
		} else if p := commandpanel.New(value); p != nil && (p.Parent == "/mcp" || p.Parent == "/a2a") && commandpanel.CanOpenResultMenu(m.Input, value) {
			if m.openCommandMenu(p.Parent) {
				m.Input.SetValue(p.Parent)
				m.Suggestions.SelectValue(p.Selection)
			}
		}
		// Local commands emit no runtime events, so status fields they can
		// change (e.g. the permission mode) must be refreshed here.
		perm := m.Runtime.PermissionMode()
		m.Input.SetPermissionMode(perm)
		if name, args := slash.Split(value); args != "" {
			switch name {
			case "/permission":
				if perm == "" {
					perm = args
				}
				m.setPermissionNotice(perm)
			case "/mode":
				if source, ok := m.Runtime.(modeRuntime); ok {
					state := source.InteractionMode()
					m.applyModeStatus(state)
					m.setModeNotice(state.Selected)
				} else {
					m.setModeNotice(mode.ID(strings.ToLower(strings.TrimSpace(args))))
				}
			}
		}
		return true, nil
	case controlruntime.LocalCommandRequiresIdle:
		if m.state == stateProcessing {
			m.showCommandResult(value, m.language.Text("请在当前任务结束后执行此命令", "Wait for the current task to finish before running this command."))
			return true, nil
		}
	}
	return false, nil
}

func interactiveTool(toolName string) bool {
	return protocol.IsTodoTool(toolName) || toolName == "todo_write" || toolName == "question"
}

func isSideQuestion(value string) bool {
	name, _ := slash.CutWord(value)
	return name == "/btw"
}

func (m *Model) sideQuestion(question, session string) tea.Cmd {
	if question == "" {
		m.showCommandResult("/btw", m.language.Text("用法：/btw 问题（只读，不写入主对话）", "Usage: /btw question (read-only, outside main history)"))
		return nil
	}
	rt, ok := m.Runtime.(commandpanel.SideQuestionRuntime)
	if !ok {
		m.showCommandResult("/btw", m.language.Text("当前环境不支持旁路提问", "Side questions unavailable"))
		return nil
	}
	ask, err := rt.PrepareSideQuestion(session, question)
	if err != nil {
		m.showCommandResult("/btw", secrets.Redact(err.Error()))
		return nil
	}
	m.showCommandResult("/btw", ansi.Strip(secrets.Redact(question)))
	p := m.panel
	prompt := p.Content
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	p.Cancel = cancel
	p.Busy = true
	return func() tea.Msg {
		defer cancel()
		answer, err := ask(ctx)
		if err != nil {
			answer = err.Error()
		}
		return panelContentMsg{p, session, prompt + "\n\n" + ansi.Strip(secrets.Redact(answer))}
	}
}

// A menu can stay open while the displayed history changes.
func (m *Model) commandSession() string {
	if m.picker.Page != "" {
		return m.picker.Session
	}
	return m.displayedSession
}

// clientCommand handles TUI actions shared by Enter and the message queue.
// Model settings and runtime commands have different admission rules in the queue.
func (m *Model) clientCommand(value string, sessionID string) (bool, tea.Cmd) {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "/") {
		return false, nil
	}
	switch trimmed {
	case "/turns":
		return true, m.openActivity()
	case "/tasks":
		if taskpanel.CanObserve(m.Runtime) {
			return true, m.toggleTasks()
		}
		return false, nil
	}
	if m.changeLanguage(value) {
		return true, nil
	}
	return m.backgroundCommand(value, sessionID)
}

func (m *Model) refreshOpenSuggestions() {
	if !m.Suggestions.Visible() || m.picker.Mode {
		return
	}
	if m.Suggestions.IsMenu() {
		if m.picker.Page != "" && !m.loadCommandMenu(m.picker.Page, true) {
			m.closeSessionPickers()
		}
		return
	}
	selected, ok := m.Suggestions.Choice()
	m.refreshSuggestions()
	if ok {
		m.Suggestions.SelectValue(selected.Value)
	}
}

func (m *Model) refreshSuggestions() {
	m.picker.Complete(m.Runtime, m.displayedSession, m.Input.UntrimmedValue(), m.Suggestions)
	m.resizeMessages()
}

func (m *Model) closeSessionPickers() {
	m.picker.Close(m.Suggestions)
	m.resizeMessages()
}

func (m *Model) openCommandMenu(input string) bool { return m.loadCommandMenu(input, false) }

func (m *Model) loadCommandMenu(input string, refresh bool) bool {
	handled, notice := m.picker.Load(m.Runtime, m.displayedSession, input, refresh, m.Suggestions)
	if notice != "" {
		m.commandNotice = notice
	}
	if handled || refresh {
		m.resizeMessages()
	}
	return handled
}

func (m *Model) dismissCommandMenu() bool {
	if !m.picker.Dismiss(m.Input, m.Suggestions, m.openCommandMenu) {
		return false
	}
	m.resizeMessages()
	return true
}

// Apply an inline action without submitting the composer or moving the chat viewport.
func (m *Model) applyMenuAction(item controlruntime.CommandMenuItem) tea.Cmd {
	out, status, err := m.executeInteractiveCommand(item.Value, m.commandSession())
	if err != nil {
		m.Suggestions.SetStatusHint(err.Error())
		return nil
	}
	if status != controlruntime.LocalCommandExecuted {
		m.Suggestions.SetStatusHint(m.language.Text("当前无法执行，请稍后重试", "Action unavailable. Try again shortly."))
		return nil
	}
	if item.RefreshMenu == "/a2a" {
		m.picker.CheckedAgent = nil
	}
	m.loadCommandMenu(item.RefreshMenu, true)
	m.Suggestions.SetStatusHint(out)
	return nil
}

// All entry points (typed, selected and queued) confirm against the same
// displayed session before submitting the original operation.
func (m *Model) confirmCommand(value string, owner string, run func() tea.Cmd) bool {
	name, args := slash.CutWord(value)
	var description string
	switch {
	case strings.EqualFold(name, "/rewind"):
		id, extra := slash.CutWord(args)
		if extra != "" {
			return false
		}
		description = m.language.Text("将工作区文件恢复到最近的检查点。", "Restore workspace files to the latest checkpoint.")
		if id != "" {
			description = fmt.Sprintf(m.language.Text("将工作区文件恢复到检查点 %s。", "Restore workspace files to checkpoint %s."), id)
		}
		if menu, ok := m.Runtime.CommandMenuIfCurrent(i18n.WithLanguage(context.Background(), m.language), owner, "/rewind"); ok {
			for _, item := range menu.Items {
				if item.Value == strings.TrimSpace(value) {
					description += "\n" + item.Label + " · " + item.Description
					break
				}
			}
		}
	case strings.EqualFold(name, "/worktree"):
		action, rest := slash.CutWord(args)
		id, flag := slash.CutWord(rest)
		if action == "prune" && id == "--discard" && flag != "" {
			description = fmt.Sprintf(m.language.Text("永久删除孤立工作树 %s，包括未应用的修改和忽略文件。", "Permanently remove orphan %s, including unapplied edits and ignored files."), flag)
			break
		}
		if action != "remove" || flag != "--discard" {
			return false
		}
		description = fmt.Sprintf(m.language.Text("永久丢弃任务 %s 尚未应用的修改并移除工作树。", "Permanently discard unapplied changes and remove the worktree for task %s."), id)
	case name == "/tasks-stop" && args == "":
		source, ok := m.Runtime.(taskpanel.BackgroundController)
		if !ok {
			return false
		}
		targets, err := commandpanel.BatchStopTargets(source, m.language, owner)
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
	p := commandpanel.New(value)
	p.SetContent(description)
	p.Confirm = func() tea.Cmd {
		m.panel = nil
		if m.Runtime.CurrentSessionID() != owner {
			m.commandNotice = m.language.Text("会话已切换，操作已取消。", "Session changed. Operation cancelled.")
			return nil
		}
		return run()
	}
	m.openPanel(p)
	return true
}

// A session-scoped result belongs to both its original panel and session.
type panelContentMsg struct {
	panel            *commandpanel.Model
	session, content string
}

func (m *Model) applyPanelContent(msg panelContentMsg) {
	if msg.panel == nil || m.panel != msg.panel {
		return
	}
	if m.displayedSession != msg.session || m.Runtime.CurrentSessionID() != msg.session {
		m.returnFromPanel(msg.panel)
		return
	}
	msg.panel.SetContent(msg.content)
}

func (m *Model) showCommandResult(input, content string) bool {
	p := commandpanel.New(input)
	if p == nil {
		return false
	}
	p.SetContent(content)
	if m.showInlineCommandNotice(p.Title, p.Content) {
		return true
	}
	m.openPanel(p)
	return true
}

func isNoticeCommand(title string) bool {
	switch title {
	case "/plan", "/goal", "/new", "/sessions", "/fork", "/mode", "/model", "/permission", "/effort", "/export", "/language":
		return true
	default:
		return false
	}
}

func (m *Model) showInlineCommandNotice(title, content string) bool {
	if !isNoticeCommand(title) || strings.Contains(content, "\n") {
		return false
	}
	if strings.TrimSpace(content) == "" {
		return true
	}
	if title == "/sessions" {
		if dir, ok := extractForeignSessionDir(content); ok {
			m.showCopyNotice(
				m.language.Text("会话属于其他项目", "Session belongs to another project"),
				"cd "+shellQuote(dir),
			)
			return true
		}
	}
	m.noticeCopy = ""
	m.commandNotice = components.CleanText(strings.Join(strings.Fields(content), " "))
	return true
}

func extractForeignSessionDir(content string) (string, bool) {
	const prefix = "session belongs to "
	const suffix = "; open that project to resume it"
	_, rest, ok := strings.Cut(content, prefix)
	if !ok {
		return "", false
	}
	quoted, _, ok := strings.Cut(rest, suffix)
	if !ok {
		return "", false
	}
	dir, err := strconv.Unquote(quoted)
	if err != nil || strings.TrimSpace(dir) == "" {
		return "", false
	}
	return dir, true
}

func shellQuote(value string) string {
	if value == "" {
		return "''"
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		safe := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '/' || c == '.' || c == '_' || c == '-' || c == ':' || c == '@' || c == '+' || c == '=' || c == ','
		if !safe {
			return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
		}
	}
	return value
}

func (m *Model) showInfo(title, content string) {
	p := commandpanel.NewText(title)
	p.SetContent(content)
	// Copy the full report even when a verification link is on its own line.
	p.CopyText = p.Content
	m.openPanel(p)
}

func (m *Model) openPanel(p *commandpanel.Model) {
	p.Draft = m.Input.Value()
	m.panel = p
	m.clipboardGeneration++
}

func (m *Model) returnFromPanel(p *commandpanel.Model) {
	p.Dismissed = true
	m.panel = nil
	if p.Cancel != nil {
		p.Cancel()
		return
	}
	if p.Parent == "" || len(m.Input.ImageAttachments()) != 0 || m.tasks.IsOpen() {
		return
	}
	// Keep a draft composed while an operation was running.
	if m.Input.Value() != "" && m.Input.Value() != p.Parent && m.Input.Value() != p.Draft {
		return
	}
	if m.openCommandMenu(p.Parent) {
		m.Input.SetValue(p.Parent)
		m.Input.SetCursorEnd()
		m.Suggestions.SelectValue(p.Selection)
	}
}

func (m *Model) showCopyNotice(label, value string) {
	m.noticeCopy = value
	m.commandNotice = label + m.language.Text(" · Ctrl+Y 复制 · ", " · Ctrl+Y copy · ") + value
}

func (m *Model) openActivity() tea.Cmd {
	source, ok := m.Runtime.(commandpanel.ActivitySource)
	if !ok {
		m.commandNotice = m.language.Text("当前运行时不支持执行记录", "History inspection unavailable")
		return nil
	}
	reader := source.SessionActivityReader()
	if reader == nil {
		m.commandNotice = m.language.Text("当前运行时不支持执行记录", "History inspection unavailable")
		return nil
	}
	id := source.CurrentSessionID()
	if id != m.displayedSession && m.displayedSession != "" {
		m.commandNotice = m.language.Text("会话正在切换，请稍后重试", "Session changed, try again shortly")
		return nil
	}
	p := commandpanel.NewText(m.language.Text("主 Agent 执行记录", "Main agent history"))

	m.openPanel(p)
	m.closeSessionPickers()
	return p.StartActivity(m.language, reader, id)
}

func (m *Model) applyActivity(msg commandpanel.ActivityLoaded) tea.Cmd {
	if m.panel == nil || m.panel.Activity == nil {
		return nil
	}
	cmd := m.panel.ApplyActivity(msg, m.Runtime.CurrentSessionID())
	if m.panel.Activity == nil {
		m.panel = nil
	}
	return cmd
}
