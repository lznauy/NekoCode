package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"nekocode/interaction/tui/components"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

type outputSearcher interface {
	SearchSubagentOutputs(context.Context, string, string, string, int, int) (controlruntime.TaskSearchPage, error)
}
type outputExporter interface {
	ExportSubagentOutputs(context.Context, string, string, io.Writer) error
}
type taskReviewer interface {
	RetryBackgroundNotification(context.Context, string, string) error
}

func exportTaskOutput(rt outputExporter, session, id, path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = rt.ExportSubagentOutputs(context.Background(), session, id, f)
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

type taskActions struct {
	session, id, op, prompt string
	result                  bool
	input                   textinput.Model
	instructions            *components.Input
	pasteRejected           bool
	err                     string
	next                    int
}
type taskActionResult struct {
	panel *commandPanel
	text  string
	err   error
	next  int
}

func (m *Model) currentBackgroundTask(item controlruntime.SubagentSummary) bool {
	rt, ok := m.Runtime.(backgroundController)
	return ok && item.Background && item.ID != "" && item.SessionID != "" && item.SessionID == rt.CurrentSessionID()
}

func (m *Model) canEditTask(item controlruntime.SubagentSummary) bool {
	return m.currentBackgroundTask(item) && activeTaskStatus(item.Status)
}

func activeTaskStatus(status string) bool {
	return status == "running" || status == "queued" || strings.HasPrefix(status, "waiting_")
}

func (m *Model) canRetryTask(item controlruntime.SubagentSummary) bool {
	_, ok := m.Runtime.(taskReviewer)
	return ok && item.Delivery == "failed" && m.currentBackgroundTask(item)
}

// A form targets the task that was selected when it opened, even if the list refreshes.
func (m *Model) openTaskAction(item controlruntime.SubagentSummary, op string) tea.Cmd {
	tr := m.language.Text
	a := &taskActions{session: item.SessionID, id: item.ID, op: op}
	if a.session == "" {
		a.session = m.tasks.sessionID
	}
	if a.id == "" || a.session == "" {
		return nil
	}
	var title string
	switch op {
	case "add", "stop":
		if !m.canEditTask(item) {
			return nil
		}
		title = tr("停止此任务", "Stop this task")
		if op == "add" {
			title, a.prompt = tr("追加指示", "Add instructions"), tr("发给该子任务的要求", "Instructions for this subtask")
		}
	case "review":
		if !m.canRetryTask(item) {
			return nil
		}
		title = tr("重试验收", "Retry review")
	case "find":
		if _, ok := m.Runtime.(outputSearcher); !ok {
			return nil
		}
		title, a.prompt = tr("搜索工具输出", "Search tool output"), tr("搜索此任务所有轮次的输出", "Search output across all attempts")
	case "export":
		if _, ok := m.Runtime.(outputExporter); !ok {
			return nil
		}
		title, a.prompt = tr("导出工具输出", "Export tool output"), tr("将所有轮次的输出保存到新文件", "Save output from all attempts to a new file")
	default:
		return nil
	}
	m.clipboardGeneration++
	m.panel = &commandPanel{title: title + " / " + cleanPanelText(ansi.Strip(m.taskName(item))), actions: a, body: viewport.New()}
	m.panel.body.SoftWrap = true
	if op == "review" {
		return m.runTaskAction(0)
	}
	if op == "add" {
		a.instructions = components.NewInlineEditor(m.Width)
		return nil
	}
	if a.prompt != "" {
		a.input = textinput.New()
		a.input.CharLimit = 8192
		return a.input.Focus()
	}
	return nil
}

func (m *Model) taskActionKey(msg tea.KeyPressMsg) tea.Cmd {
	p := m.panel
	a := p.actions
	key := msg.String()
	switch key {
	case "ctrl+c", "ctrl+g", "esc":
		m.panel = nil
		if key == "ctrl+g" {
			m.closeTasks()
		}
		return nil
	}
	if p.busy {
		return nil
	}
	if a.result {
		if key == "n" && a.next > 0 {
			return m.runTaskAction(a.next)
		}
		if key == "c" {
			return tea.SetClipboard(p.content)
		}
		var cmd tea.Cmd
		p.body, cmd = p.body.Update(msg)
		return cmd
	}
	if a.op == "stop" {
		if key == "y" || key == "Y" {
			return m.runTaskAction(0)
		}
		return nil
	}
	if key == "enter" {
		if a.pasteRejected {
			return nil
		}
		value := a.value()
		if a.prompt != "" && value == "" {
			a.err = m.language.Text("请先填写内容", "Enter a value first")
			return nil
		}
		if a.instructions != nil && len(value) > protocol.MaxBackgroundUpdateBytes {
			a.err = fmt.Sprintf(m.language.Text("指示为 %d 字节，上限为 %d 字节", "Instructions contain %d bytes; limit is %d"), len(value), protocol.MaxBackgroundUpdateBytes)
			return nil
		}
		return m.runTaskAction(0)
	}
	if a.prompt == "" {
		return nil
	}
	return m.updateTaskInput(msg)
}

func (a *taskActions) value() string {
	if a.instructions != nil {
		return strings.TrimSpace(a.instructions.UntrimmedValue())
	}
	return strings.TrimSpace(a.input.Value())
}

func (m *Model) updateTaskInput(msg tea.Msg) tea.Cmd {
	a := m.panel.actions
	var cmd tea.Cmd
	if a.instructions == nil {
		a.input, cmd = a.input.Update(msg)
		return cmd
	}
	if key, ok := msg.(tea.KeyPressMsg); ok && (key.String() == "ctrl+v" || key.String() == "alt+v") {
		return m.readClipboardImage()
	}
	if paste, ok := msg.(tea.PasteMsg); ok {
		if paste.Content == "" {
			return m.readClipboardImage()
		}
		var accepted bool
		cmd, accepted = a.instructions.PasteVerbatim(paste.Content)
		if !accepted {
			a.pasteRejected = true
			a.err = fmt.Sprintf(m.language.Text("未插入粘贴内容，请缩短到 %d 字节后重试", "Paste was not inserted. Shorten it to %d bytes and retry."), protocol.MaxBackgroundUpdateBytes)
			return cmd
		}
	} else {
		var oldValue string
		if a.pasteRejected {
			oldValue = a.instructions.UntrimmedValue()
		}
		_, cmd = a.instructions.Update(msg)
		if a.pasteRejected && a.instructions.UntrimmedValue() == oldValue {
			return cmd
		}
	}
	a.pasteRejected = false
	a.err = ""
	return cmd
}

func (m *Model) runTaskAction(after int) tea.Cmd {
	p := m.panel
	a := p.actions
	op := a.op
	value := a.value()
	rt := m.Runtime
	tr := m.language.Text
	p.busy = true
	return func() tea.Msg {
		msg := taskActionResult{panel: p}
		ctx := context.Background()
		switch op {
		case "find":
			page, err := rt.(outputSearcher).SearchSubagentOutputs(ctx, a.session, a.id, value, after, 20)
			msg.err = err
			var rows []string
			for _, hit := range page.Hits {
				rows = append(rows, fmt.Sprintf("#%d %s", hit.Sequence, hit.Preview))
			}
			msg.text = strings.Join(rows, "\n")
			if msg.text == "" {
				msg.text = tr("没有匹配输出。", "No matching output.")
			}
			if page.HasMore {
				msg.next = page.Next
			}
		case "export":
			msg.err = exportTaskOutput(rt.(outputExporter), a.session, a.id, value)
			msg.text = tr("已导出到 ", "Exported to ") + value
		case "add", "stop", "review":
			bg := rt.(backgroundController)
			if bg.CurrentSessionID() != a.session {
				msg.err = fmt.Errorf("%s", tr("会话已切换，请重新选择任务", "Session changed; select the task again"))
				break
			}
			switch op {
			case "add":
				msg.err = bg.AppendBackgroundTask(ctx, a.session, a.id, value)
				msg.text = tr("指示已排队，将在子任务下次请求前送达。", "Instructions queued for the next subtask request.")
			case "stop":
				msg.err = bg.CancelBackgroundTask(ctx, a.session, a.id)
				msg.text = tr("已请求停止此任务。", "Stop requested for this task.")
			case "review":
				msg.err = rt.(taskReviewer).RetryBackgroundNotification(ctx, a.session, a.id)
				msg.text = tr("已有结果已重新排队验收。", "The saved result is queued for review.")
			}
		}
		return msg
	}
}

func (m *Model) taskActionBody(width, height int) (status, body, hint string) {
	p := m.panel
	a := p.actions
	tr := m.language.Text
	switch {
	case p.busy:
		body, hint = tr("正在执行…", "Working…"), tr("Esc 返回", "Esc back")
	case a.result:
		body = p.body.View()
		hint = tr("↑↓ 滚动 · c 复制 · Esc 返回", "↑↓ scroll · c copy · Esc back")
		if a.next > 0 {
			hint = tr("n 下一页 · ", "n next page · ") + hint
		}
	case a.op == "stop":
		body = tr("请求停止这个后台子任务？", "Request a stop for this background subtask?")
		hint = tr("y 停止 · Esc 取消", "y stop · Esc cancel")
	case a.op == "review":
		hint = tr("Enter 重试 · Esc 返回", "Enter retry · Esc back")
	case a.instructions != nil:
		body = a.prompt + "\n" + a.instructions.InlineEditorView(max(1, width-1), height-1)
		hint = tr("Enter 提交 · Alt+Enter 换行 · Esc 返回", "Enter submit · Alt+Enter newline · Esc back")
	default:
		a.input.SetWidth(max(1, width-3))
		body = a.prompt + "\n" + a.input.View()
		hint = tr("Enter 提交 · Esc 返回", "Enter submit · Esc back")
	}
	return cleanPanelText(ansi.Strip(a.err)), body, hint
}
