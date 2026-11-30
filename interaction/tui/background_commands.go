package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

type backgroundController interface {
	CurrentSessionID() string
	BackgroundTasks(string) ([]controlruntime.BackgroundTask, error)
	AppendBackgroundTask(context.Context, string, string, string) error
	CancelBackgroundTask(context.Context, string, string) error
}

func (m *Model) backgroundCommand(value string, scope *string) (bool, tea.Cmd) {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return false, nil
	}
	command := fields[0]
	if command != "/task-review" && command != "/task-find" && command != "/task-export" && command != "/task-add" && command != "/task-stop" && command != "/background" && command != "/tasks-stop" && command != "/inbox" && command != "/demand-resume" && command != "/demand-discard" {
		return false, nil
	}
	rt, ok := m.Runtime.(backgroundController)
	if !ok {
		return false, nil
	}
	sessionID := ""
	if scope != nil {
		sessionID = *scope
		if sessionID == "" {
			m.showCommandResult(value, "此命令需要已建立的会话。")
			return true, nil
		}
	} else {
		sessionID = rt.CurrentSessionID()
	}
	var out string
	var updated bool
	var exportPath string
	var nextPage string
	var err error
	switch command {
	case "/task-review":
		controller, ok := m.Runtime.(interface {
			RetryBackgroundNotification(context.Context, string, string) error
		})
		if !ok || len(fields) != 2 {
			out = "用法：/task-review <任务 ID>"
			break
		}
		updated = true
		err = controller.RetryBackgroundNotification(context.Background(), sessionID, fields[1])
		out = "验收已重新排队；不会重新执行任务。"
	case "/task-find":
		controller, ok := m.Runtime.(interface {
			SearchSubagentOutputs(context.Context, string, string, string, int, int) (controlruntime.TaskSearchPage, error)
		})
		if !ok || len(fields) < 3 {
			out = "用法：/task-find <任务 ID> [--after=序号] <关键词>"
			break
		}
		after := 0
		query := fields[2:]
		if strings.HasPrefix(query[0], "--after=") {
			after, err = strconv.Atoi(strings.TrimPrefix(query[0], "--after="))
			query = query[1:]
			if err != nil || after < 0 || len(query) == 0 {
				out = "用法：/task-find <任务 ID> [--after=序号] <关键词>"
				err = nil
				break
			}
		}
		var page controlruntime.TaskSearchPage
		page, err = controller.SearchSubagentOutputs(context.Background(), sessionID, fields[1], strings.Join(query, " "), after, 20)
		for _, hit := range page.Hits {
			out += fmt.Sprintf("#%d %s\n", hit.Sequence, hit.Preview)
		}
		if page.HasMore {
			nextPage = fmt.Sprintf("/task-find %s --after=%d %s", fields[1], page.Next, strings.Join(query, " "))
		}
		if out == "" {
			out = "没有匹配输出。"
		}
	case "/task-export":
		controller, ok := m.Runtime.(interface {
			ExportSubagentOutputs(context.Context, string, string, io.Writer) error
		})
		if !ok || len(fields) < 3 {
			out = "用法：/task-export <任务 ID> <新文件路径>"
			break
		}
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), command)), fields[1]))
		var file *os.File
		file, err = os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			err = controller.ExportSubagentOutputs(context.Background(), sessionID, fields[1], file)
			closeErr := file.Close()
			if err == nil {
				err = closeErr
			}
			if err != nil {
				_ = os.Remove(target)
			}
		}
		if err == nil {
			exportPath = target
		}

	case "/inbox", "/demand-resume", "/demand-discard":
		inbox, supported := m.Runtime.(demandController)
		if !supported {
			out = "需求收件箱不可用"
			break
		}
		if command == "/inbox" {
			var demands []controlruntime.BackgroundDemand
			demands, err = inbox.BackgroundDemands(sessionID)
			var lines []string
			for _, d := range demands {
				if len(fields) > 1 && string(d.ID) != fields[1] {
					continue
				}
				lines = append(lines, fmt.Sprintf("%s  %s  %s", d.ID, d.Status, d.Input.Text))
			}
			out = strings.Join(lines, "\n")
			if out == "" {
				out = "暂无排队需求记录"
			}
		} else {
			if len(fields) != 2 {
				out = "用法：" + command + " <需求 ID>"
				break
			}
			if command == "/demand-resume" {
				updated = true
				err = inbox.ResumeBackgroundDemand(context.Background(), sessionID, controlruntime.RunID(fields[1]))
				out = "需求已重新排队。"
			} else {
				updated = true
				err = inbox.DiscardBackgroundDemand(context.Background(), sessionID, controlruntime.RunID(fields[1]))
				out = "已忽略需求记录。"
			}
		}

	case "/tasks-stop":
		if len(fields) != 1 {
			out = "用法：/tasks-stop"
			break
		}
		controller, supported := m.Runtime.(interface {
			StopBackgroundTasks(context.Context, string) error
		})
		if !supported {
			out = "停止全部任务不可用"
			break
		}
		updated = true
		err = controller.StopBackgroundTasks(protocol.WithCommandStatusDisplay(context.Background()), sessionID)
		out = "已请求停止协调轮次、后台任务和排队需求。"
	case "/background":
		var tasks []controlruntime.BackgroundTask
		tasks, err = rt.BackgroundTasks(sessionID)
		var lines []string
		for _, task := range tasks {
			if len(fields) > 1 && fields[1] != task.ID {
				continue
			}
			lines = append(lines, fmt.Sprintf("%s  %s  %s · 待接收追加 %d · 验收 %s (%d 次) · %d tokens %s", task.ID, taskStatus(task.Status), task.Title, len(task.PendingUpdates), task.Delivery, task.DeliveryAttempts, task.Usage.TotalTokens, task.DeliveryError))
		}
		out = strings.Join(lines, "\n")
		if out == "" {
			out = "暂无后台任务"
		}
	case "/task-add":
		if len(fields) < 3 {
			out = "用法：/task-add <任务 ID> <追加内容>"
			break
		}
		text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), command)), fields[1]))
		updated = true
		err = rt.AppendBackgroundTask(context.Background(), sessionID, fields[1], text)
		out = "追加内容已排队，子任务将在下一轮请求前接收。"
	case "/task-stop":
		if len(fields) != 2 {
			out = "用法：/task-stop <任务 ID>"
			break
		}
		updated = true
		err = rt.CancelBackgroundTask(context.Background(), sessionID, fields[1])
		out = "已请求停止该子任务。"
	}
	if err != nil {
		out = err.Error()
	}
	m.showCommandResult(value, out)
	if err == nil && nextPage != "" {
		m.panel.nextPage = func() tea.Cmd {
			if rt.CurrentSessionID() != sessionID {
				m.showCommandResult(value, "会话已切换，请重新搜索")
				return nil
			}
			_, cmd := m.backgroundCommand(nextPage, &sessionID)
			return cmd
		}
	}
	if err == nil && updated {
		p := m.panel
		if p != nil && m.canOpenResultMenu(value) && m.openCommandMenu(p.parent) {
			m.panel = nil
			m.Input.SetValue(p.parent)
			m.Suggestions.SetStatusHint(out)
		}
	}
	if exportPath != "" {
		m.showCopyNotice("任务输出已导出", exportPath)
		m.panel = nil
	}
	return true, nil
}

type demandController interface {
	BackgroundDemands(string) ([]controlruntime.BackgroundDemand, error)
	ResumeBackgroundDemand(context.Context, string, controlruntime.RunID) error
	DiscardBackgroundDemand(context.Context, string, controlruntime.RunID) error
}

func (m *Model) taskManagementMenu(input string, owner *string) (controlruntime.CommandMenu, bool) {
	f := strings.Fields(input)
	if len(f) == 0 || len(f) > 2 || (f[0] != "/background" && f[0] != "/inbox") {
		return controlruntime.CommandMenu{}, false
	}
	rt, ok := m.Runtime.(backgroundController)
	if !ok {
		return controlruntime.CommandMenu{}, false
	}
	id := rt.CurrentSessionID()
	if owner != nil {
		id = *owner
	}
	menu := controlruntime.CommandMenu{Title: "后台任务", Empty: "暂无后台任务"}
	item := func(label, value, desc string, submit bool) {
		menu.Items = append(menu.Items, controlruntime.CommandMenuItem{Label: label, Value: value, Description: desc, Submit: submit})
	}
	if f[0] == "/inbox" {
		menu.Title, menu.Empty = "需求收件箱", "暂无排队需求记录"
		inbox, ok := rt.(demandController)
		if !ok {
			menu.Empty = "需求收件箱不可用"
			return menu, true
		}
		ds, err := inbox.BackgroundDemands(id)
		if err != nil {
			menu.Empty = err.Error()
			return menu, true
		}
		for _, d := range ds {
			ref := string(d.ID)
			if len(f) == 1 {
				item(ref, "/inbox "+ref, d.Status+" · "+strings.Join(strings.Fields(d.Input.Text), " "), false)
				continue
			}
			if ref != f[1] {
				continue
			}
			// A submitted detail leaf reads one receipt. It never queues the demand.
			item("查看需求", "/inbox "+ref, d.Status, true)
			if d.Status == "pending" {
				item("重新排队", "/demand-resume "+ref, "", true)
			}
			if d.Status == "pending" || d.Status == "interrupted" || d.Status == "failed" {
				item("忽略需求", "/demand-discard "+ref, "", true)
			}
			return menu, true
		}
		if len(f) == 2 {
			menu.Empty = "找不到该需求"
		}
		return menu, true
	}
	tasks, err := rt.BackgroundTasks(id)
	if err != nil {
		menu.Empty = err.Error()
		return menu, true
	}
	for _, t := range tasks {
		if len(f) == 1 {
			item(t.ID, "/background "+t.ID, taskStatus(t.Status)+" · "+t.Title, false)
			continue
		}
		if t.ID != f[1] {
			continue
		}
		menu.Title = "后台任务 · " + t.Title
		item("查看状态", "/background "+t.ID, taskStatus(t.Status), true)
		item("搜索输出", "/task-find "+t.ID, "输入关键词", false)
		item("导出输出", "/task-export "+t.ID, "输入新文件路径", false)
		item("追加指示", "/task-add "+t.ID, "输入追加内容", false)
		item("重新验收", "/task-review "+t.ID, "只重新排队验收", true)
		item("停止任务", "/task-stop "+t.ID, "", true)
		return menu, true
	}
	if len(f) == 2 {
		menu.Empty = "找不到该后台任务"
		return menu, true
	}
	item("需求收件箱", "/inbox", "查看排队和恢复的需求", false)
	item("停止全部", "/tasks-stop", "协调轮次、后台任务和排队需求", true)
	return menu, true
}
