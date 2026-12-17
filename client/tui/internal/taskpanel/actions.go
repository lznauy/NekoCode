package taskpanel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components"
	"nekocode/internal/cleanup"
	"nekocode/internal/i18n"
	"nekocode/internal/slash"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/api"
)

type outputSearcher interface {
	SearchSubagentOutputs(context.Context, string, string, string, int, int) (api.TaskSearchPage, error)
}

type outputExporter interface {
	ExportSubagentOutputs(context.Context, string, string, io.Writer) error
}

type reviewer interface {
	RetryBackgroundNotification(context.Context, string, string) error
}

type BackgroundController interface {
	CurrentSessionID() string
	BackgroundTasks(string) ([]controlruntime.BackgroundTask, error)
	AppendBackgroundTask(context.Context, string, string, string) error
	CancelBackgroundTask(context.Context, string, string) error
}

type DemandController interface {
	CurrentSessionID() string
	BackgroundDemands(string) ([]controlruntime.BackgroundDemand, error)
	ResumeBackgroundDemand(context.Context, string, controlruntime.RunID) error
	DiscardBackgroundDemand(context.Context, string, controlruntime.RunID) error
}

func currentBackgroundTask(rt Runtime, item api.SubagentSummary) bool {
	_, ok := rt.(BackgroundController)
	return ok && item.Background && item.ID != "" && item.SessionID != "" && item.SessionID == rt.CurrentSessionID()
}

func canEdit(rt Runtime, item api.SubagentSummary) bool {
	return currentBackgroundTask(rt, item) && protocol.TaskActive(item.Status)
}

func canRetry(rt Runtime, item api.SubagentSummary) bool {
	_, ok := rt.(reviewer)
	return ok && item.Delivery == "failed" && currentBackgroundTask(rt, item)
}

func CanInspectWorktree(rtClient Runtime, session string, item controlruntime.SubagentSummary) bool {
	return (item.Isolation == "snapshot" || item.Isolation == "worktree") &&
		!protocol.TaskActive(item.Status) && item.SessionID != "" && item.SessionID == session &&
		item.SessionID == rtClient.CurrentSessionID() && item.ID != "" && components.SingleLine(item.ID) == item.ID && !strings.Contains(item.ID, " ")
}

func exportTaskOutput(rt outputExporter, session, id, path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	original, statErr := f.Stat()
	err = rt.ExportSubagentOutputs(context.Background(), session, id, f)
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		// A long export can fail after another writer has replaced this path.
		return errors.Join(err, statErr, cleanup.RemoveSameFile(path, original))
	}
	return nil
}

type Action struct {
	Title                   string
	session, id, op, prompt string
	argument                *string // non-nil for a submitted slash command, including a stop with no argument
	Result                  bool
	input                   textinput.Model
	Instructions            *components.Input
	pasteRejected           bool
	Err                     string
	next                    int
}

type ActionResult struct {
	Action *Action
	text   string
	err    error
	next   int
}

// A form targets the task that was selected when it opened, even if the list refreshes.
func (m *Model) NewAction(item api.SubagentSummary, op string, width int) (*Action, tea.Cmd) {
	if !m.IsOpen() {
		return nil, nil
	}
	rt, lang := m.Runtime, m.language
	tr := lang.Text
	a := &Action{session: item.SessionID, id: item.ID, op: op}
	if a.session == "" {
		a.session = m.overlay.sessionID
	}
	if a.id == "" || a.session == "" {
		return nil, nil
	}
	var title string
	switch op {
	case "add", "stop":
		if !canEdit(rt, item) {
			return nil, nil
		}
		title = tr("停止此任务", "Stop this task")
		if op == "add" {
			title, a.prompt = tr("追加指示", "Add instructions"), tr("发给该子任务的要求", "Instructions for this subtask")
		}
	case "review":
		if !canRetry(rt, item) {
			return nil, nil
		}
		title = tr("重试验收", "Retry review")
	case "find":
		if _, ok := rt.(outputSearcher); !ok {
			return nil, nil
		}
		title, a.prompt = tr("搜索工具输出", "Search tool output"), tr("搜索此任务所有轮次的输出", "Search output across all attempts")
	case "export":
		if _, ok := rt.(outputExporter); !ok {
			return nil, nil
		}
		title, a.prompt = tr("导出工具输出", "Export tool output"), tr("将所有轮次的输出保存到新文件", "Save output from all attempts to a new file")
	default:
		return nil, nil
	}

	a.Title = title + " / " + components.CleanText(ansi.Strip(Name(lang, item)))
	if op == "add" {
		a.Instructions = components.NewInlineEditor(width)
	} else if a.prompt != "" {
		a.input = textinput.New()
		a.input.CharLimit = 8192
		return a, a.input.Focus()
	}
	return a, nil
}

// The form and the slash command share execution and result paging. Keep
// the original argument verbatim instead of rebuilding a command per page.
func ParseAction(lang i18n.Language, command, session, id, arg string) (*Action, string) {
	tr := lang.Text
	after := 0
	var usage string
	switch command {
	case "/task-find":
		if flag, rest := slash.CutWord(arg); strings.HasPrefix(flag, "--after=") {
			var err error
			after, err = strconv.Atoi(strings.TrimPrefix(flag, "--after="))
			arg = rest
			if err != nil || after < 0 {
				arg = ""
			}
		}
		if arg == "" {
			usage = tr("用法：/task-find <任务 ID> [--after=序号] <关键词>", "Usage: /task-find <task ID> [--after=sequence] <query>")
		}
	case "/task-export":
		if arg == "" {
			usage = tr("用法：/task-export <任务 ID> <新文件路径>", "Usage: /task-export <task ID> <new path>")
		}
	case "/task-add":
		if arg == "" {
			usage = tr("用法：/task-add <任务 ID> <追加内容>", "Usage: /task-add <task ID> <instructions>")
		}
	case "/task-review", "/task-stop":
		if id == "" || arg != "" {
			usage = tr("用法：", "Usage: ") + command + tr(" <任务 ID>", " <task ID>")
		}
	}

	if usage != "" {
		return nil, usage
	}
	return &Action{Title: command, session: session, id: id, op: strings.TrimPrefix(command, "/task-"), argument: &arg, next: after}, ""
}

func (a *Action) FromCommand() bool { return a.argument != nil }
func (a *Action) HasNext() bool     { return a.next > 0 }
func (a *Action) AutoRun() bool     { return a.FromCommand() || a.op == "review" }

// Only a confirmed stop or a valid form can start a mutation.
func (a *Action) Submit(key string, lang i18n.Language) bool {
	if a.op == "stop" {
		return key == "y" || key == "Y"
	}
	if key != "enter" {
		return false
	}
	if a.pasteRejected {
		return false
	}
	value := a.Value()
	if a.prompt != "" && value == "" {
		a.Err = lang.Text("请先填写内容", "Enter a value first")
		return false
	}
	if a.Instructions != nil && len(value) > protocol.MaxBackgroundUpdateBytes {
		a.Err = fmt.Sprintf(lang.Text("指示为 %d 字节，上限为 %d 字节", "Instructions contain %d bytes; limit is %d"), len(value), protocol.MaxBackgroundUpdateBytes)
		return false
	}

	return true
}

func (a *Action) Value() string {
	if a.argument != nil {
		return *a.argument
	}
	if a.Instructions != nil {
		return strings.TrimSpace(a.Instructions.UntrimmedValue())
	}
	return strings.TrimSpace(a.input.Value())
}

func (a *Action) UpdateInput(msg tea.Msg, lang i18n.Language, readClipboard func() tea.Cmd) tea.Cmd {
	if a.prompt == "" || a.Result {
		return nil
	}
	var cmd tea.Cmd
	if a.Instructions == nil {
		a.input, cmd = a.input.Update(msg)
		return cmd
	}
	if key, ok := msg.(tea.KeyPressMsg); ok && (key.String() == "ctrl+v" || key.String() == "alt+v") {
		return readClipboard()
	}
	if paste, ok := msg.(tea.PasteMsg); ok {
		if paste.Content == "" {
			return readClipboard()
		}
		var accepted bool
		cmd, accepted = a.Instructions.PasteVerbatim(paste.Content)
		if !accepted {
			a.pasteRejected = true
			a.Err = fmt.Sprintf(lang.Text("未插入粘贴内容，请缩短到 %d 字节后重试", "Paste was not inserted. Shorten it to %d bytes and retry."), protocol.MaxBackgroundUpdateBytes)
			return cmd
		}
	} else {
		var oldValue string
		if a.pasteRejected {
			oldValue = a.Instructions.UntrimmedValue()
		}
		_, cmd = a.Instructions.Update(msg)
		if a.pasteRejected && a.Instructions.UntrimmedValue() == oldValue {
			return cmd
		}
	}
	a.pasteRejected = false
	a.Err = ""
	return cmd
}

func (a *Action) Run(rt Runtime, lang i18n.Language) tea.Cmd {
	after := a.next
	op, session, id, value := a.op, a.session, a.id, a.Value()
	// A task browser may read an archived session. Commands and mutations
	// always target the conversation selected when the user submitted them.
	currentOnly := a.argument != nil || (op != "find" && op != "export")
	tr := lang.Text
	return func() tea.Msg {
		msg := ActionResult{Action: a}
		if currentOnly && rt.CurrentSessionID() != session {
			msg.err = errors.New(tr("会话已切换，请重新选择任务", "Session changed. Select the task again."))
			return msg
		}
		ctx := context.Background()
		switch op {
		case "find":
			if reader, ok := rt.(outputSearcher); ok {
				page, err := reader.SearchSubagentOutputs(ctx, session, id, value, after, 20)
				msg.err = err
				var rows []string
				for _, hit := range page.Hits {
					rows = append(rows, fmt.Sprintf("#%d %s", hit.Sequence, hit.Preview))
				}
				msg.text = strings.Join(rows, "\n")
				if msg.text == "" {
					msg.text = tr("没有匹配输出。", "No matching output.")
				}
				if page.HasMore && page.Next > after {
					msg.next = page.Next
				}
				return msg
			}
		case "export":
			if writer, ok := rt.(outputExporter); ok {
				msg.err = exportTaskOutput(writer, session, id, value)
				msg.text = tr("已导出到 ", "Exported to ") + value
				return msg
			}
		case "add":
			if bg, ok := rt.(BackgroundController); ok {
				msg.err = bg.AppendBackgroundTask(ctx, session, id, value)
				msg.text = tr("指示已排队，将在子任务下次请求前送达。", "Instructions queued for the next subtask request.")
				return msg
			}
		case "stop":
			if bg, ok := rt.(BackgroundController); ok {
				msg.err = bg.CancelBackgroundTask(ctx, session, id)
				msg.text = tr("已请求停止此任务。", "Stop requested for this task.")
				return msg
			}
		case "review":
			if handler, ok := rt.(reviewer); ok {
				msg.err = handler.RetryBackgroundNotification(ctx, session, id)
				msg.text = tr("已有结果已重新排队验收，不会重新执行任务。", "The saved result is queued for review. The task will not run again.")
				return msg
			}
		}
		msg.err = errors.New(tr("当前运行时不支持此任务操作", "This task action is unavailable in this runtime"))
		return msg
	}
}

func (a *Action) Stale(displayed, current string) bool {
	return a.FromCommand() && (displayed != a.session || current != a.session)
}

func (msg ActionResult) ExportedPath() string {
	a := msg.Action
	if msg.err == nil && a.op == "export" && a.FromCommand() {
		return *a.argument
	}
	return ""
}

func (msg ActionResult) ChangedTask() bool {
	return msg.err == nil && msg.Action.op != "find" && msg.Action.op != "export"
}

// Command errors are displayed as output. Interactive errors keep the form editable.
func (msg ActionResult) Apply() (text string, replace bool) {
	a := msg.Action
	if msg.err != nil {
		if !a.FromCommand() {
			a.Err = msg.err.Error()
			return "", false
		}
		msg.text, msg.next = msg.err.Error(), 0
	}
	a.Result, a.next, a.Err = true, msg.next, ""
	return ansi.Strip(msg.text), true
}

func (a *Action) View(width, height int, lang i18n.Language, busy bool, viewport string) (status, body, hint string) {
	tr := lang.Text
	switch {
	case busy:
		body, hint = tr("正在执行…", "Working…"), tr("Esc 返回", "Esc back")
	case a.Result:
		body = viewport
		hint = tr("↑↓ 滚动 · c 复制 · Esc 返回", "↑↓ scroll · c copy · Esc back")
		if a.next > 0 {
			hint = tr("n 下一页 · ", "n next page · ") + hint
		}
	case a.op == "stop":
		body = tr("请求停止这个后台子任务？", "Request a stop for this background subtask?")
		hint = tr("y 停止 · Esc 取消", "y stop · Esc cancel")
	case a.op == "review":
		hint = tr("Enter 重试 · Esc 返回", "Enter retry · Esc back")
	case a.Instructions != nil:
		body = a.prompt + "\n" + a.Instructions.InlineEditorView(max(1, width-1), height-1)
		hint = tr("Enter 提交 · Alt+Enter 换行 · Esc 返回", "Enter submit · Alt+Enter newline · Esc back")
	default:
		a.input.SetWidth(max(1, width-3))
		body = a.prompt + "\n" + a.input.View()
		hint = tr("Enter 提交 · Esc 返回", "Enter submit · Esc back")
	}
	return components.CleanText(ansi.Strip(a.Err)), body, hint
}
