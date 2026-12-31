package commandpanel

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/internal/i18n"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/tui/components"
	"nekocode/tui/components/message"
	"nekocode/tui/styles"
)

type activityLevel int

const (
	turnList activityLevel = iota
	turnOverview
	callList
	callDetail
)

type activityBrowser struct {
	Origin           *protocol.ShellProcess
	Language         i18n.Language
	reader           api.SessionActivityReader
	Session          string
	level            activityLevel
	turns            []api.SessionTurn
	turn, call       int
	Overview         *components.List
	inspector        *components.List
	answered         bool
	hasReasoning     bool
	callHasReasoning bool
	request          int
	cancel           context.CancelFunc
	err              error
}

type ActivityLoaded struct {
	panel    *Model
	request  int
	turns    []api.SessionTurn
	turnText *api.TurnText
	detail   *api.CallDetail
	err      error
}

func (a *activityBrowser) StopLoad() {
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	a.request++
}

func (a *activityBrowser) load(p *Model, refreshIndex bool) tea.Cmd {
	a.StopLoad()
	p.Busy, a.err = true, nil
	p.Body.SetContent("")
	request, reader, id := a.request, a.reader, a.Session
	if a.level == turnOverview && !refreshIndex {
		turn := a.turns[a.turn]
		return func() tea.Msg {
			text, err := reader.SessionTurnText(id, turn)
			return ActivityLoaded{panel: p, request: request, turnText: &text, err: err}
		}
	}
	if a.level == callDetail {
		call := a.turns[a.turn].Calls[a.call]
		return func() tea.Msg {
			block, err := reader.SessionCallDetail(id, call)
			return ActivityLoaded{panel: p, request: request, detail: &block, err: err}
		}
	}
	ctx, cancel := context.WithCancel(i18n.WithLanguage(context.Background(), a.Language))
	a.cancel = cancel
	return func() tea.Msg {
		defer cancel()
		turns, err := reader.SessionTurns(ctx, id)
		return ActivityLoaded{panel: p, request: request, turns: turns, err: err}
	}
}

func (p *Model) ApplyActivity(msg ActivityLoaded, session string) tea.Cmd {
	if p != msg.panel {
		return nil
	}
	a := p.Activity
	if a == nil || a.request != msg.request {
		return nil
	}
	if session != a.Session {
		a.StopLoad()
		p.Activity = nil
		return nil
	}
	p.Busy, a.err = false, msg.err
	if msg.err != nil {
		return nil
	}
	if msg.turnText != nil {
		p.showTurnOverview(*msg.turnText)
		return nil
	}
	if msg.detail == nil {
		a.turns = msg.turns
		if origin := a.Origin; origin != nil {
			for i, turn := range a.turns {
				for j, call := range turn.Calls {
					if call.Name == "shell" && call.ID == origin.CallID && (origin.RunID == "" || origin.RunID == call.RunID) {
						a.Origin = nil
						a.turn, a.call, a.level = i, j, callList
						return nil
					}
				}
			}
			a.err = errors.New(p.Activity.Language.Text("尚未找到这次调用的轮次记录", "The originating call is not available in the turn history yet"))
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
		out = p.Activity.Language.Text("尚无结果记录", "No result recorded")
	} else if out == "" {
		out = p.Activity.Language.Text("（空输出）", "(empty output)")
	}
	args := components.CleanText(block.Args)
	out = components.CleanText(out)
	call := a.turns[a.turn].Calls[a.call]
	a.callHasReasoning = strings.TrimSpace(components.CleanText(block.Reasoning)) != ""
	a.inspector = components.ToolInspectorList(components.ToolInspector{
		Name:      components.CleanText(call.Name),
		ID:        call.ID,
		Args:      args,
		Content:   out,
		Reasoning: block.Reasoning,
		Failed:    block.IsError,
		ShowArgs:  true,
		Language:  p.Activity.Language,
	})
	p.Content = args + "\n\n" + out
	return nil
}

func (p *Model) activityCallRow(index int, c api.SessionCall, selected bool) components.ProcessRow {
	tr := p.Activity.Language.Text
	state := tr("已返回", "Returned")
	if c.ResultSequence == 0 {
		state = tr("尚无结果", "No result")
	} else if c.IsError {
		state = tr("错误", "Error")
	}
	return components.ProcessRow{Number: index + 1, Name: components.CleanText(c.Name), Status: state, Failed: c.IsError, Args: components.CleanText(c.ArgsPreview), Selected: selected}
}

func (p *Model) showTurnOverview(text api.TurnText) {
	a := p.Activity
	tr := p.Activity.Language.Text
	sty := styles.DefaultStyles()
	var items []components.Item
	if text.Prompt != "" {
		items = append(items, message.NewUserMessageItem(&sty, components.CleanText(text.Prompt)))
	} else if a.turns[a.turn].BackgroundReview {
		items = append(items, message.NewSystemMessageItem(&sty, tr("子任务结果触发的后台续跑，当前记录中缺少原提问。", "A subtask result resumed execution. The original question is unavailable in this history.")))
	} else {
		items = append(items, message.NewSystemMessageItem(&sty, tr("本轮没有用户提问记录", "No user question recorded for this turn")))
	}
	a.answered = strings.TrimSpace(text.Answer) != ""
	if a.answered {
		reply := message.NewAssistantMessageItem(&sty, components.CleanText(text.Answer))
		reply.SetLanguage(p.Activity.Language)
		items = append(items, reply)
	} else {
		items = append(items, message.NewSystemMessageItem(&sty, tr("尚无最终回答记录", "No final answer recorded yet")))
	}
	reasoning := strings.TrimSpace(components.CleanText(text.Reasoning))
	a.hasReasoning = reasoning != ""
	if a.hasReasoning {
		thought := message.NewReasoningMessageItem(&sty, reasoning)
		thought.SetLanguage(p.Activity.Language)
		items = append(items, thought)
	}
	if a.Overview == nil {
		a.Overview = components.NewList(items...)
		a.Overview.SetGap(1)
	} else {
		idx, line := a.Overview.ViewportAnchor()
		a.Overview.SetItems(items...)
		a.Overview.RestoreViewportAnchor(idx, line)
	}
}

func (p *Model) activityKey(msg tea.KeyPressMsg, w, h int) tea.Cmd {
	key := msg.String()
	a := p.Activity
	switch key {
	case "ctrl+c", "alt+t", "esc", "left":
		a.StopLoad()
		p.Busy, a.err = false, nil
		if a.level == turnList || key == "ctrl+c" || key == "alt+t" {
			p.Activity = nil
		} else {
			a.level--
			if a.level == turnOverview && a.Overview == nil {
				return a.load(p, false)
			}
		}
		return nil
	case "r":
		// Refresh the index first so newly settled calls acquire their result position.
		if a.level == callList || a.level == callDetail {
			a.Overview = nil
		}
		if a.level == callDetail {
			a.level = callList
		}
		return a.load(p, true)
	}
	if p.Busy || a.err != nil {
		return nil
	}
	if a.level == turnOverview {
		switch key {
		case "p", "enter", "right":
			a.level = callList
		case "/":
			a.level = turnList
		default:
			components.ScrollList(a.Overview, key)
		}
		return nil
	}
	if a.level == callDetail {
		if key == "c" {
			return tea.SetClipboard(p.Content)
		}
		components.ScrollList(a.inspector, key)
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
	width, height := components.ContentSize(w, h)
	if a.level == callList {
		height = components.VisibleRows(width, height)
	}
	if key == "enter" || key == "right" || key == "p" {
		if a.level == turnList {
			a.level, a.call, a.Overview = turnOverview, 0, nil
			return a.load(p, false)
		}
		a.level = callDetail
		return a.load(p, false)
	}
	*cursor = components.MoveSelection(key, *cursor, count, height)
	return nil
}

func (p *Model) activityBody(width, height int) (status, body, hint string) {
	a := p.Activity
	tr := p.Activity.Language.Text
	hint = tr("↑↓ 选择 · Enter 展开 · r 刷新 · Esc 返回", "↑↓ select · Enter open · r refresh · Esc back")
	if p.Busy {
		return "", tr("读取中…", "Loading…"), tr("Esc 返回", "Esc back")
	}
	if a.err != nil {
		return "", components.CleanText(a.err.Error()), tr("r 重试 · Esc 返回", "r retry · Esc back")
	}
	if len(a.turns) == 0 {
		return "", tr("当前会话还没有轮次", "No turns in this session yet"), hint
	}
	turn := a.turns[a.turn]
	round := fmt.Sprintf(tr("第 %d 轮", "Turn %d"), a.turn+1)
	if a.level == callDetail {
		a.inspector.SetSize(width, height)
		rendered := a.inspector.Render()
		status := round + " / " + components.CleanText(turn.Calls[a.call].Name)
		if a.callHasReasoning {
			status += tr(" · 含思考", " · thinking")
		}
		footer := scrollHint(a.inspector, p.Activity.Language) + tr(" · c 复制 · Esc 返回", " · c copy · Esc back")
		return status, rendered, footer
	}
	count := len(turn.Calls)
	visible := components.VisibleRows(width, height)
	status = round + "  " + components.CleanText(turn.Prompt)
	if count == 0 {
		return status, tr("本轮没有工具调用", "No tool calls in this turn"), hint
	}
	start := max(0, min(a.call-visible/2, count-visible))
	rows := make([]string, 0, min(count, visible))
	for i := start; i < min(count, start+visible); i++ {
		rows = append(rows, p.activityCallRow(i, turn.Calls[i], i == a.call).Render(width))
	}
	return status, components.ListBody(strings.Join(rows, "\n"), width, height, p.Activity.Language), hint
}

func (p *Model) activityTurnListPanel(w, h int) string {
	a := p.Activity
	width, height := components.ContentSize(w, h)
	count := len(a.turns)
	tr := p.Activity.Language.Text
	header := components.OverviewTitle(p.Title, fmt.Sprintf(tr("共 %d 轮", "%d turns"), count), width)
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
		prompt := strings.Join(strings.Fields(components.CleanText(turn.Prompt)), " ")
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
	return components.RenderBody(w, h, height+1, header, strings.Join(rows, "\n"), components.FitHints(hint, width))
}

func (p *Model) activityOverviewPanel(w, h int) string {
	a := p.Activity
	width, height := components.ContentSize(w, h)
	tr := p.Activity.Language.Text
	title := components.OverviewTitle(tr("主会话", "Main session"), fmt.Sprintf(tr("第 %d 轮", "Turn %d"), a.turn+1), width)
	state := styles.MutedStyle.Render(tr("暂无回答", "No answer yet"))
	if a.answered {
		state = styles.GreenStyle.Bold(true).Render(tr("已回复", "Answered"))
	}
	if a.hasReasoning {
		state += styles.MutedStyle.Render(tr(" · 含思考", " · thinking"))
	}
	header := components.OverviewHeader(title, state, width)
	if !strings.Contains(header, "\n") {
		height++
	}
	a.Overview.SetSize(width, height)
	rendered := a.Overview.Render()
	footer := scrollHint(a.Overview, p.Activity.Language) + tr(" · / 轮次 · p 执行过程 · Esc 返回", " · / turns · p activity · Esc back")
	return components.RenderBody(w, h, height, header, rendered, components.FitHints(footer, width))
}

func scrollHint(list *components.List, lang i18n.Language) string {
	base := lang.Text("↑↓ 滚动", "↑↓ scroll")
	if list == nil || list.TotalContentHeight() <= list.Height() {
		return base
	}
	switch {
	case list.ScrollY() == 0:
		return base + " ↓"
	case list.AtBottom():
		return base + " ↑"
	default:
		return base + " ↕"
	}
}

func (p *Model) StartActivity(lang i18n.Language, reader api.SessionActivityReader, id string) tea.Cmd {
	p.Activity = &activityBrowser{Language: lang, reader: reader, Session: id, turn: -1}
	return p.Activity.load(p, false)
}
