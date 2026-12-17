package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/internal/commandpanel"
	"nekocode/client/tui/internal/taskpanel"
	"nekocode/internal/slash"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

// Keep the original TUI status command local, including on runtimes without
// task management. A query needs only the read capability.
func (m *Model) backgroundStatus(args, scope string) string {
	tr := m.language.Text
	id, extra := slash.CutWord(args)
	if extra != "" {
		return tr("用法：/background [任务 ID]", "Usage: /background [task ID]")
	}
	reader, ok := m.Runtime.(interface {
		CurrentSessionID() string
		BackgroundTasks(string) ([]controlruntime.BackgroundTask, error)
	})
	if !ok {
		return tr("当前运行时无法查询后台任务", "Background task queries are unavailable in this runtime")
	}
	session := reader.CurrentSessionID()
	if session != scope {
		return tr("会话已切换，请重新查询", "Session changed. Run the query again.")
	}
	if session == "" {
		return tr("此命令需要已建立的会话。", "This command requires an active session.")
	}
	tasks, err := reader.BackgroundTasks(session)
	if err != nil {
		return err.Error()
	}
	var lines []string
	for _, task := range tasks {
		if id != "" && id != task.ID {
			continue
		}
		line := fmt.Sprintf(tr("%s  %s  %s · 待接收追加 %d · 验收 %s (%d 次) · %d tokens", "%s  %s  %s · %d pending instructions · review %s (%d attempts) · %d tokens"),
			task.ID, taskpanel.Status(m.language, task.Status), task.Title, len(task.PendingUpdates), task.Delivery, task.DeliveryAttempts, task.Usage.TotalTokens)
		lines = append(lines, strings.TrimSpace(line+" "+task.DeliveryError))
	}
	if len(lines) == 0 {
		return tr("暂无后台任务", "No background tasks")
	}
	return strings.Join(lines, "\n")
}

func (m *Model) backgroundCommand(value, sessionID string) (bool, tea.Cmd) {
	command, args := slash.CutWord(value)
	switch command {
	case "/btw":
		return true, m.sideQuestion(args, sessionID)
	case "/background":
		m.showCommandResult(value, m.backgroundStatus(args, sessionID))
		return true, nil
	case "/task-review", "/task-find", "/task-export", "/task-add", "/task-stop", "/tasks-stop", "/inbox", "/demand-resume", "/demand-discard":
	default:
		return false, nil
	}
	if sessionID == "" {
		m.showCommandResult(value, m.language.Text("此命令需要已建立的会话。", "This command requires an active session."))
		return true, nil
	}
	id, tail := slash.CutWord(args)
	var out string
	var err error
	switch command {
	case "/inbox":
		if tail != "" {
			out = m.language.Text("用法：/inbox [请求 ID]", "Usage: /inbox [request ID]")
			break
		}
		return true, m.openInbox(sessionID, controlruntime.RunID(id))
	case "/demand-resume", "/demand-discard":
		inbox, supported := m.Runtime.(taskpanel.DemandController)
		if !supported {
			out = m.language.Text("需求收件箱不可用", "Request inbox unavailable")
			break
		}
		if id == "" || tail != "" {
			out = m.language.Text("用法：", "Usage: ") + command + m.language.Text(" <需求 ID>", " <request ID>")
			break
		}
		if command == "/demand-resume" {
			err = inbox.ResumeBackgroundDemand(context.Background(), sessionID, controlruntime.RunID(id))
			out = m.language.Text("需求已重新排队。", "Request queued again.")
		} else {
			err = inbox.DiscardBackgroundDemand(context.Background(), sessionID, controlruntime.RunID(id))
			out = m.language.Text("已忽略需求记录。", "Request discarded.")
		}

	case "/tasks-stop":
		if args != "" {
			out = m.language.Text("用法：/tasks-stop", "Usage: /tasks-stop")
			break
		}
		controller, supported := m.Runtime.(interface {
			StopBackgroundTasks(context.Context, string) error
		})
		_, canList := m.Runtime.(taskpanel.BackgroundController)
		if !supported || !canList {
			out = m.language.Text("停止全部任务不可用", "Stopping all tasks is unavailable")
			break
		}
		err = controller.StopBackgroundTasks(protocol.WithCommandStatusDisplay(context.Background()), sessionID)
		out = m.language.Text("已请求停止协调轮次、后台任务和排队需求。", "Requested a stop for coordination, background tasks and queued requests.")
	default:

		action, usage := taskpanel.ParseAction(m.language, command, sessionID, id, tail)
		if action == nil {
			m.showCommandResult(command, usage)
			return true, nil
		}
		return true, m.openAction(action, nil)
	}
	if err != nil {
		out = err.Error()
	}
	m.showCommandResult(value, out)
	return true, nil
}

func (m *Model) openInbox(session string, id controlruntime.RunID) tea.Cmd {
	p, cmd := commandpanel.NewInbox(m.Runtime, m.language, session, id)
	m.openPanel(p)
	return cmd
}

func (m *Model) openTaskAction(item controlruntime.SubagentSummary, op string) tea.Cmd {
	if op == "diff" || op == "verify" {
		return m.inspectWorktree(item, op)
	}

	action, focus := m.tasks.NewAction(item, op, m.Width)
	if action == nil {
		return nil
	}
	return m.openAction(action, focus)
}

func (m *Model) openAction(a *taskpanel.Action, focus tea.Cmd) tea.Cmd {
	p := commandpanel.NewText(a.Title)
	p.Action = a
	m.openPanel(p)
	if a.AutoRun() {
		return p.RunAction(m.Runtime, m.language)
	}
	return focus
}

func (m *Model) applyTaskAction(msg taskpanel.ActionResult) {
	p := m.panel
	if p == nil || p.Action == nil || p.Action != msg.Action {
		return
	}
	if p.Action.Stale(m.displayedSession, m.Runtime.CurrentSessionID()) {
		m.returnFromPanel(p)
		return
	}
	if path := msg.ExportedPath(); path != "" {
		m.showCopyNotice(m.language.Text("任务输出已导出", "Task output exported"), path)
		m.returnFromPanel(p)
		return
	}
	p.Busy = false
	if text, replace := msg.Apply(); replace {
		p.SetContent(text)
	}
	if msg.ChangedTask() {
		m.tasks.MarkDirty()
	}
}

func (m *Model) inspectWorktree(item controlruntime.SubagentSummary, op string) tea.Cmd {
	if (op != "diff" && op != "verify") || !taskpanel.CanInspectWorktree(m.Runtime, m.displayedSession, item) {
		return nil
	}
	reader := m.Runtime
	input := "/worktree " + op + " " + item.ID
	tr := m.language.Text
	if !m.showCommandResult(input, tr("正在检查工作区…", "Checking workspace…")) {
		return nil
	}
	p := m.panel
	ctx, cancel := context.WithCancel(context.Background())
	p.Cancel, p.Busy = cancel, true
	return func() tea.Msg {
		defer cancel()
		out, status, err := reader.ExecuteInteractiveCommandIfCurrent(ctx, item.SessionID, input)
		if err != nil {
			out = err.Error()
		} else if status != controlruntime.LocalCommandExecuted {
			out = tr("当前无法检查工作区", "Workspace check unavailable")
		}
		return panelContentMsg{p, item.SessionID, ansi.Strip(out)}
	}
}
