package tui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"nekocode/mode"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

type backgroundController interface {
	CurrentSessionID() string
	BackgroundTasks(string) ([]controlruntime.BackgroundTask, error)
	AppendBackgroundTask(context.Context, string, string, string) error
	CancelBackgroundTask(context.Context, string, string) error
}

// Read the full session, including work outside the current task browser page.
type batchStopWork struct {
	coordination bool
	tasks        []controlruntime.BackgroundTask
	demands      []controlruntime.BackgroundDemand
}

func readBatchStopWork(rt backgroundController, session string) (batchStopWork, error) {
	var work batchStopWork
	if session == "" || session != rt.CurrentSessionID() {
		return work, nil
	}
	if source, ok := rt.(interface {
		Status() controlruntime.RuntimeStatus
		InteractionMode() controlruntime.InteractionMode
	}); ok {
		work.coordination = source.Status().ActiveRun != "" && source.InteractionMode().Selected == mode.SuperAgent
	}
	var err error
	work.tasks, err = rt.BackgroundTasks(session)
	if err == nil {
		if inbox, ok := rt.(demandController); ok {
			work.demands, err = inbox.BackgroundDemands(session)
		}
	}
	return work, err
}

func stoppableTask(row controlruntime.BackgroundTask) bool {
	return activeTaskStatus(row.Status) || (!row.Notified && row.Delivery != "delivered" && row.Delivery != "stopped")
}

func stoppableDemand(d controlruntime.BackgroundDemand) bool {
	return d.Status == "queued" || d.Status == "claimed" || d.Status == "pending"
}

func (w batchStopWork) available() bool {
	return w.coordination || slices.ContainsFunc(w.tasks, stoppableTask) || slices.ContainsFunc(w.demands, stoppableDemand)
}

func (m *Model) batchStopTargets(session string) ([]string, error) {
	work, err := readBatchStopWork(m.Runtime.(backgroundController), session)
	if err != nil {
		return nil, err
	}
	var lines []string
	if work.coordination {
		lines = append(lines, m.language.Text("当前协调轮次", "Current coordination turn"))
	}
	for _, row := range work.tasks {
		if stoppableTask(row) {
			lines = append(lines, row.ID+" · "+m.taskStatus(row.Status)+" · "+row.Title)
		}
	}
	for _, d := range work.demands {
		if stoppableDemand(d) {
			lines = append(lines, string(d.ID)+" · "+d.Input.Text)
		}
	}
	return lines, nil
}

// Keep the original TUI status command local, including on runtimes without
// task management. A query needs only the read capability.
func (m *Model) backgroundStatus(fields []string, scope *string) string {
	tr := m.language.Text
	if len(fields) > 2 {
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
	if scope != nil && session != *scope {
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
		if len(fields) == 2 && fields[1] != task.ID {
			continue
		}
		line := fmt.Sprintf(tr("%s  %s  %s · 待接收追加 %d · 验收 %s (%d 次) · %d tokens", "%s  %s  %s · %d pending instructions · review %s (%d attempts) · %d tokens"),
			task.ID, m.taskStatus(task.Status), task.Title, len(task.PendingUpdates), task.Delivery, task.DeliveryAttempts, task.Usage.TotalTokens)
		lines = append(lines, strings.TrimSpace(line+" "+task.DeliveryError))
	}
	if len(lines) == 0 {
		return tr("暂无后台任务", "No background tasks")
	}
	return strings.Join(lines, "\n")
}

func (m *Model) backgroundCommand(value string, scope *string) (bool, tea.Cmd) {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return false, nil
	}
	command := fields[0]
	if command == "/background" {
		m.showCommandResult(value, m.backgroundStatus(fields, scope))
		return true, nil
	}
	if command != "/task-review" && command != "/task-find" && command != "/task-export" && command != "/task-add" && command != "/task-stop" && command != "/tasks-stop" && command != "/inbox" && command != "/demand-resume" && command != "/demand-discard" {
		return false, nil
	}
	source, ok := m.Runtime.(sessionSelectionReader)
	if !ok {
		return false, nil
	}
	sessionID := ""
	if scope != nil {
		sessionID = *scope
		if sessionID == "" {
			m.showCommandResult(value, m.language.Text("此命令需要已建立的会话。", "This command requires an active session."))
			return true, nil
		}
	} else {
		sessionID = source.CurrentSessionID()
	}
	rt, background := m.Runtime.(backgroundController)
	if !background && command != "/inbox" && command != "/demand-resume" && command != "/demand-discard" {
		return false, nil
	}
	var out string
	var exportPath string
	var nextPage string
	var err error
	switch command {
	case "/task-review":
		controller, ok := m.Runtime.(taskReviewer)
		if !ok || len(fields) != 2 {
			out = m.language.Text("用法：/task-review <任务 ID>", "Usage: /task-review <task ID>")
			break
		}
		err = controller.RetryBackgroundNotification(context.Background(), sessionID, fields[1])
		out = m.language.Text("验收已重新排队；不会重新执行任务。", "Review queued again. The task will not run again.")
	case "/task-find":
		controller, ok := m.Runtime.(outputSearcher)
		if !ok || len(fields) < 3 {
			out = m.language.Text("用法：/task-find <任务 ID> [--after=序号] <关键词>", "Usage: /task-find <task ID> [--after=sequence] <query>")
			break
		}
		after := 0
		args := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), command))
		query := strings.TrimSpace(strings.TrimPrefix(args, fields[1]))
		if strings.HasPrefix(fields[2], "--after=") {
			after, err = strconv.Atoi(strings.TrimPrefix(fields[2], "--after="))
			query = strings.TrimSpace(strings.TrimPrefix(query, fields[2]))
			if err != nil || after < 0 || len(query) == 0 {
				out = m.language.Text("用法：/task-find <任务 ID> [--after=序号] <关键词>", "Usage: /task-find <task ID> [--after=sequence] <query>")
				err = nil
				break
			}
		}
		var page controlruntime.TaskSearchPage
		page, err = controller.SearchSubagentOutputs(context.Background(), sessionID, fields[1], query, after, 20)
		for _, hit := range page.Hits {
			out += fmt.Sprintf("#%d %s\n", hit.Sequence, hit.Preview)
		}
		if page.HasMore {
			nextPage = fmt.Sprintf("/task-find %s --after=%d %s", fields[1], page.Next, query)
		}
		if out == "" {
			out = m.language.Text("没有匹配输出。", "No matching output.")
		}
	case "/task-export":
		controller, ok := m.Runtime.(outputExporter)
		if !ok || len(fields) < 3 {
			out = m.language.Text("用法：/task-export <任务 ID> <新文件路径>", "Usage: /task-export <task ID> <new path>")
			break
		}
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), command)), fields[1]))
		err = exportTaskOutput(controller, sessionID, fields[1], target)
		if err == nil {
			exportPath = target
		}

	case "/inbox":
		if len(fields) > 2 {
			out = m.language.Text("用法：/inbox [请求 ID]", "Usage: /inbox [request ID]")
			break
		}
		var requestID controlruntime.RunID
		if len(fields) == 2 {
			requestID = controlruntime.RunID(fields[1])
		}
		return true, m.openInbox(sessionID, requestID)
	case "/demand-resume", "/demand-discard":
		inbox, supported := m.Runtime.(demandController)
		if !supported {
			out = m.language.Text("需求收件箱不可用", "Request inbox unavailable")
			break
		}
		if len(fields) != 2 {
			out = m.language.Text("用法：", "Usage: ") + command + m.language.Text(" <需求 ID>", " <request ID>")
			break
		}
		if command == "/demand-resume" {
			err = inbox.ResumeBackgroundDemand(context.Background(), sessionID, controlruntime.RunID(fields[1]))
			out = m.language.Text("需求已重新排队。", "Request queued again.")
		} else {
			err = inbox.DiscardBackgroundDemand(context.Background(), sessionID, controlruntime.RunID(fields[1]))
			out = m.language.Text("已忽略需求记录。", "Request discarded.")
		}

	case "/tasks-stop":
		if len(fields) != 1 {
			out = m.language.Text("用法：/tasks-stop", "Usage: /tasks-stop")
			break
		}
		controller, supported := m.Runtime.(interface {
			StopBackgroundTasks(context.Context, string) error
		})
		if !supported {
			out = m.language.Text("停止全部任务不可用", "Stopping all tasks is unavailable")
			break
		}
		err = controller.StopBackgroundTasks(protocol.WithCommandStatusDisplay(context.Background()), sessionID)
		out = m.language.Text("已请求停止协调轮次、后台任务和排队需求。", "Requested a stop for coordination, background tasks and queued requests.")
	case "/task-add":
		if len(fields) < 3 {
			out = m.language.Text("用法：/task-add <任务 ID> <追加内容>", "Usage: /task-add <task ID> <instructions>")
			break
		}
		text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), command)), fields[1]))
		err = rt.AppendBackgroundTask(context.Background(), sessionID, fields[1], text)
		out = m.language.Text("追加内容已排队，子任务将在下一轮请求前接收。", "Instructions queued for the next subtask turn.")
	case "/task-stop":
		if len(fields) != 2 {
			out = m.language.Text("用法：/task-stop <任务 ID>", "Usage: /task-stop <task ID>")
			break
		}
		err = rt.CancelBackgroundTask(context.Background(), sessionID, fields[1])
		out = m.language.Text("已请求停止该子任务。", "Requested a stop for this subtask.")
	}
	if err != nil {
		out = err.Error()
	}
	m.showCommandResult(value, out)
	if err == nil && nextPage != "" {
		m.panel.nextPage = func() tea.Cmd {
			if source.CurrentSessionID() != sessionID {
				m.showCommandResult(value, m.language.Text("会话已切换，请重新搜索", "Session changed. Search again."))
				return nil
			}
			_, cmd := m.backgroundCommand(nextPage, &sessionID)
			return cmd
		}
	}
	if exportPath != "" {
		m.showCopyNotice(m.language.Text("任务输出已导出", "Task output exported"), exportPath)
		m.panel = nil
	}
	return true, nil
}

type demandController interface {
	CurrentSessionID() string
	BackgroundDemands(string) ([]controlruntime.BackgroundDemand, error)
	ResumeBackgroundDemand(context.Context, string, controlruntime.RunID) error
	DiscardBackgroundDemand(context.Context, string, controlruntime.RunID) error
}
