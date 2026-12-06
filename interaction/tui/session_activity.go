package tui

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/interaction/tui/components"
	"nekocode/interaction/tui/components/message"
	"nekocode/interaction/tui/styles"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/util/i18n"
)

type activitySource interface {
	CurrentSessionID() string
	SessionActivityReader() api.SessionActivityReader
}

type activityLevel int

const (
	turnList activityLevel = iota
	turnOverview
	callList
	callDetail
)

type activityBrowser struct {
	origin     *protocol.ShellProcess
	language   i18n.Language
	reader     api.SessionActivityReader
	session    string
	level      activityLevel
	turns      []api.SessionTurn
	turn, call int
	overview   *components.List
	inspector  *components.List
	answered   bool
	request    int
	cancel     context.CancelFunc
	err        error
}

type activityLoaded struct {
	panel    *commandPanel
	request  int
	turns    []api.SessionTurn
	turnText *api.TurnText
	detail   *api.DisplayBlock
	err      error
}

func (m *Model) openActivity() tea.Cmd {
	source, ok := m.Runtime.(activitySource)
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
	a := &activityBrowser{language: m.language, reader: reader, session: id, turn: -1}
	p := &commandPanel{activity: a, body: viewport.New(), title: m.language.Text("主 Agent 执行记录", "Main agent history")}
	p.body.SoftWrap = true
	m.panel = p
	m.Suggestions.Hide()
	return a.load(p, false)
}

func (a *activityBrowser) stopLoad() {
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	a.request++
}

func (a *activityBrowser) load(p *commandPanel, refreshIndex bool) tea.Cmd {
	a.stopLoad()
	p.busy, a.err = true, nil
	p.body.SetContent("")
	request, reader, id := a.request, a.reader, a.session
	if a.level == turnOverview && !refreshIndex {
		turn := a.turns[a.turn]
		return func() tea.Msg {
			text, err := reader.SessionTurnText(id, turn)
			return activityLoaded{panel: p, request: request, turnText: &text, err: err}
		}
	}
	if a.level == callDetail {
		call := a.turns[a.turn].Calls[a.call]
		return func() tea.Msg {
			block, err := reader.SessionCallDetail(id, call)
			return activityLoaded{panel: p, request: request, detail: &block, err: err}
		}
	}
	ctx, cancel := context.WithCancel(i18n.WithLanguage(context.Background(), a.language))
	a.cancel = cancel
	return func() tea.Msg {
		defer cancel()
		turns, err := reader.SessionTurns(ctx, id)
		return activityLoaded{panel: p, request: request, turns: turns, err: err}
	}
}

func (m *Model) applyActivity(msg activityLoaded) tea.Cmd {
	if m.panel != msg.panel || m.panel == nil {
		return nil
	}
	p, a := m.panel, m.panel.activity
	if a == nil || a.request != msg.request {
		return nil
	}
	if m.Runtime.(activitySource).CurrentSessionID() != a.session {
		a.stopLoad()
		m.panel = nil
		return nil
	}
	p.busy, a.err = false, msg.err
	if msg.err != nil {
		return nil
	}
	if msg.turnText != nil {
		m.showTurnOverview(*msg.turnText)
		return nil
	}
	if msg.detail == nil {
		a.turns = msg.turns
		if origin := a.origin; origin != nil {
			for i, turn := range a.turns {
				for j, call := range turn.Calls {
					if call.Name == "shell" && call.ID == origin.CallID && (origin.RunID == "" || origin.RunID == call.RunID) {
						a.origin = nil
						a.turn, a.call, a.level = i, j, callList
						return nil
					}
				}
			}
			a.err = errors.New(m.language.Text("尚未找到这次调用的轮次记录", "The originating call is not available in the turn history yet"))
			return nil
		}
		if a.turn < 0 || a.turn >= len(a.turns) {
			a.turn = len(a.turns) - 1
		}
		if a.turn < 0 {
			a.level = turnList
		} else {
			a.call = max(0, min(a.call, len(a.turns[a.turn].Calls)-1))
			if a.level == turnOverview {
				return a.load(p, false)
			}
		}
		return nil
	}
	block := msg.detail
	out := block.Content
	if a.turns[a.turn].Calls[a.call].ResultSequence == 0 {
		out = m.language.Text("尚无结果记录", "No result recorded")
	} else if out == "" {
		out = m.language.Text("（空输出）", "(empty output)")
	}
	args := cleanPanelText(block.Args)
	out = cleanPanelText(out)
	call := a.turns[a.turn].Calls[a.call]
	a.inspector = toolInspectorList(cleanPanelText(call.Name), call.ID, args, out, block.IsError, true, m.language.Text("参数", "Arguments"))
	p.content = args + "\n\n" + out
	return nil
}

func (m *Model) activityCallRow(index int, c api.SessionCall, selected bool) taskProcessRow {
	tr := m.language.Text
	state := tr("已返回", "Returned")
	if c.ResultSequence == 0 {
		state = tr("尚无结果", "No result")
	} else if c.IsError {
		state = tr("错误", "Error")
	}
	return taskProcessRow{number: index + 1, name: cleanPanelText(c.Name), status: state, failed: c.IsError, args: cleanPanelText(c.ArgsPreview), selected: selected}
}

func (m *Model) showTurnOverview(text api.TurnText) {
	p := m.panel
	a := p.activity
	tr := m.language.Text
	sty := styles.DefaultStyles()
	var items []components.Item
	if text.Prompt != "" {
		items = append(items, message.NewUserMessageItem(&sty, cleanPanelText(text.Prompt)))
	} else if a.turns[a.turn].BackgroundReview {
		items = append(items, message.NewSystemMessageItem(&sty, tr("子任务结果触发的后台续跑，当前记录中缺少原提问。", "A subtask result resumed execution. The original question is unavailable in this history.")))
	} else {
		items = append(items, message.NewSystemMessageItem(&sty, tr("本轮没有用户提问记录", "No user question recorded for this turn")))
	}
	a.answered = strings.TrimSpace(text.Answer) != ""
	if a.answered {
		reply := message.NewAssistantMessageItem(&sty, cleanPanelText(text.Answer))
		reply.SetLanguage(m.language)
		items = append(items, reply)
	} else {
		items = append(items, message.NewSystemMessageItem(&sty, tr("尚无最终回答记录", "No final answer recorded yet")))
	}
	if a.overview == nil {
		a.overview = components.NewList(items...)
	} else {
		idx, line := a.overview.ViewportAnchor()
		a.overview.SetItems(items...)
		a.overview.RestoreViewportAnchor(idx, line)
	}
}

func (m *Model) activityKey(msg tea.KeyPressMsg) tea.Cmd {
	p, key := m.panel, msg.String()
	a := p.activity
	switch key {
	case "ctrl+c", "alt+t", "esc", "left":
		a.stopLoad()
		p.busy, a.err = false, nil
		if a.level == turnList || key == "ctrl+c" || key == "alt+t" {
			m.panel = nil
		} else {
			a.level--
			if a.level == turnOverview && a.overview == nil {
				return a.load(p, false)
			}
		}
		return nil
	case "r":
		// Refresh the index first so newly settled calls acquire their result position.
		if a.level == callList || a.level == callDetail {
			a.overview = nil
		}
		if a.level == callDetail {
			a.level = callList
		}
		return a.load(p, true)
	}
	if p.busy || a.err != nil {
		return nil
	}
	if a.level == turnOverview {
		switch key {
		case "p", "enter", "right":
			a.level = callList
		case "/":
			a.level = turnList
		default:
			scrollTaskList(a.overview, key)
		}
		return nil
	}
	if a.level == callDetail {
		if key == "c" {
			return tea.SetClipboard(p.content)
		}
		scrollTaskList(a.inspector, key)
		return nil
	}
	if a.turn < 0 {
		return nil
	}
	cursor, count := &a.turn, len(a.turns)
	if a.level == callList {
		cursor, count = &a.call, len(a.turns[a.turn].Calls)
	}
	if count == 0 {
		return nil
	}
	width, height := taskContentSize(m.commandPanelSize())
	if a.level == callList {
		height = max(1, processListHeight(width, height)/processRowHeight(width))
	}
	switch key {
	case "enter", "right", "p":
		if a.level == turnList {
			a.level, a.call, a.overview = turnOverview, 0, nil
			return a.load(p, false)
		}
		a.level = callDetail
		return a.load(p, false)
	case "up":
		*cursor--
	case "down":
		*cursor++
	case "pgup":
		*cursor -= height
	case "pgdown":
		*cursor += height
	case "home":
		*cursor = 0
	case "end":
		*cursor = count - 1
	}
	*cursor = max(0, min(count-1, *cursor))
	return nil
}

func (m *Model) activityBody(width, height int) (status, body, hint string) {
	p := m.panel
	a := p.activity
	tr := m.language.Text
	hint = tr("↑↓ 选择 · Enter 展开 · r 刷新 · Esc 返回", "↑↓ select · Enter open · r refresh · Esc back")
	if p.busy {
		return "", tr("读取中…", "Loading…"), tr("Esc 返回", "Esc back")
	}
	if a.err != nil {
		return "", cleanPanelText(a.err.Error()), tr("r 重试 · Esc 返回", "r retry · Esc back")
	}
	if len(a.turns) == 0 {
		return "", tr("当前会话还没有轮次", "No turns in this session yet"), hint
	}
	turn := a.turns[a.turn]
	round := fmt.Sprintf(tr("第 %d 轮", "Turn %d"), a.turn+1)
	if a.level == callDetail {
		a.inspector.SetSize(width, height)
		return round + " / " + cleanPanelText(turn.Calls[a.call].Name), a.inspector.Render(), tr("↑↓ 滚动 · c 复制 · Esc 返回", "↑↓ scroll · c copy · Esc back")
	}
	count := len(turn.Calls)
	visible := max(1, processListHeight(width, height)/processRowHeight(width))
	status = round + "  " + cleanPanelText(turn.Prompt)
	if count == 0 {
		return status, tr("本轮没有工具调用", "No tool calls in this turn"), hint
	}
	start := max(0, min(a.call-visible/2, count-visible))
	rows := make([]string, 0, min(count, visible))
	for i := start; i < min(count, start+visible); i++ {
		rows = append(rows, m.activityCallRow(i, turn.Calls[i], i == a.call).Render(width))
	}
	return status, processListBody(strings.Join(rows, "\n"), width, height, m.language), hint
}

func (m *Model) activityTurnListPanel(w, h int) string {
	a := m.panel.activity
	width, height := taskContentSize(w, h)
	count := len(a.turns)
	tr := m.language.Text
	header := overviewTitle(m.panel.title, fmt.Sprintf(tr("共 %d 轮", "%d turns"), count), width)
	label := tr("轮次", "Turn")
	numberWidth := max(ansi.StringWidth(label), len(strconv.Itoa(count)))
	centerNumber := lipgloss.NewStyle().Width(numberWidth).Align(lipgloss.Center)
	const gutter, gap = "  ", "  "
	promptColumn := len(gutter) + numberWidth + len(gap)
	columns := gutter + centerNumber.Render(label) + gap + tr("提问", "Question")
	rows := []string{styles.MutedStyle.Render(ansi.Truncate(columns, width, "…"))}
	start := max(0, min(a.turn-height/2, count-height))
	for i := start; i < min(count, start+height); i++ {
		turn := a.turns[i]
		prompt := strings.Join(strings.Fields(cleanPanelText(turn.Prompt)), " ")
		if prompt == "" {
			if turn.BackgroundReview {
				prompt = tr("子任务结果续跑", "Subtask result follow-up")
			} else {
				prompt = tr("无提问记录", "No question recorded")
			}
		}
		number := centerNumber.Render(strconv.Itoa(i + 1))
		prompt = ansi.Truncate(prompt, max(0, width-promptColumn), "…")
		if i == a.turn {
			highlight := lipgloss.NewStyle().Background(lipgloss.Color("#303a3a"))
			marker := highlight.Foreground(lipgloss.Color(styles.Primary)).Bold(true).Render("› " + number)
			content := highlight.Foreground(lipgloss.Color("#e0e0e0")).Render(gap + prompt + strings.Repeat(" ", max(0, width-promptColumn-ansi.StringWidth(prompt))))
			rows = append(rows, marker+content)
		} else {
			rows = append(rows, gutter+styles.MutedStyle.Render(number)+gap+styles.BaseStyle.Render(prompt))
		}
	}
	hint := tr("↑↓ 选择 · Enter 展开 · r 刷新 · Esc 返回", "↑↓ select · Enter open · r refresh · Esc back")
	return renderPanelBody(w, h, height+1, header, strings.Join(rows, "\n"), fitTaskHints(hint, width))
}

func (m *Model) activityOverviewPanel(w, h int) string {
	a := m.panel.activity
	width, height := taskContentSize(w, h)
	tr := m.language.Text
	title := overviewTitle(tr("主会话", "Main session"), fmt.Sprintf(tr("第 %d 轮", "Turn %d"), a.turn+1), width)
	state := styles.MutedStyle.Render(tr("暂无回答", "No answer yet"))
	if a.answered {
		state = styles.GreenStyle.Bold(true).Render(tr("已回复", "Answered"))
	}
	header := overviewHeader(title, state, width)
	if !strings.Contains(header, "\n") {
		height++
	}
	a.overview.SetSize(width, height)
	footer := tr("↑↓ 滚动 · / 轮次 · p 执行过程 · Esc 返回", "↑↓ scroll · / turns · p activity · Esc back")
	return renderPanelBody(w, h, height, header, a.overview.Render(), fitTaskHints(footer, width))
}
