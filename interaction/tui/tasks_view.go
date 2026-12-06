package tui

import (
	"encoding/json"
	"fmt"
	"image/color"
	"reflect"
	"sort"
	"strings"
	"time"

	"nekocode/interaction/tui/components"
	"nekocode/interaction/tui/components/block"
	"nekocode/interaction/tui/components/message"
	"nekocode/interaction/tui/components/processing"
	"nekocode/interaction/tui/styles"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/util/text"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type taskEntry struct {
	key         string
	item        components.Item
	call        *controlruntime.SubagentToolCall
	result      controlruntime.SubagentRecord
	renderState any
}

func (m *Model) commandPanelSize() (int, int) {
	w, h := m.taskTerminalSize()
	if w >= 60 {
		w -= 6
	}
	if h >= 16 {
		h -= 4
	}
	return max(1, w), max(1, h)
}

func (m *Model) taskTerminalSize() (int, int) {
	w, h := m.Width, m.Height
	if m.terminalWidth > 0 {
		w = m.terminalWidth
	}
	if m.terminalHeight > 0 {
		h = m.terminalHeight
	}
	return max(1, w), max(1, h)
}

func (m *Model) resizeTasks() {
	if m.tasks == nil || m.tasks.detail == nil {
		return
	}
	w, h := m.commandPanelSize()
	d := m.tasks.detail
	if d.list != nil {
		inner, bodyHeight := taskContentSize(w, h)
		if !d.showAttempts && d.inspector == nil && d.process == nil {
			header := m.taskOverviewHeader(d, inner, m.taskDetailFields(d, true))
			if !strings.Contains(header, "\n") {
				bodyHeight++
			}
		}
		// SetSize preserves the anchor and clamps it to the new viewport.
		d.list.SetSize(inner, bodyHeight)
		if d.follow && d.process == nil {
			d.list.ScrollToBottom()
		}
	}
	if d.process != nil {
		inner, bodyHeight := taskContentSize(w, h)
		d.process.list.SetSize(inner, processListHeight(inner, bodyHeight))
		if d.process.follow {
			d.process.list.ScrollToBottom()
		}
	}
	if d.inspector != nil {
		inner, bodyHeight := taskContentSize(w, h)
		d.inspector.SetSize(inner, bodyHeight)
	}
}

func (m *Model) taskAttemptsView(width, height int) string {
	d := m.tasks.detail
	attempts := d.attemptDisplayList()
	hint := ""
	switch {
	case d.attemptsLoading:
		hint = m.language.Text("正在加载轮次…", "Loading attempts…")
	case d.attemptsErr != "":
		hint = fmt.Sprintf(m.language.Text("轮次加载失败：%s · r 重试", "Could not load attempts: %s · r retry"), d.attemptsErr)
	case len(attempts) > 0 && d.attempts.HasMore:
		hint = m.language.Text("↓ 加载更早轮次", "↓ load earlier attempts")
	}
	if len(attempts) == 0 {
		if hint != "" {
			return hint
		}
		return m.language.Text("尚无已保存的执行轮次。", "No saved attempts yet.")
	}
	visible := height
	if hint != "" {
		visible = max(1, height-1)
	}
	selected := d.selectedAttemptIndex(attempts)
	start := max(0, selected-visible+1)
	end := min(len(attempts), start+visible)
	lines := make([]string, 0, end-start+1)
	for i := start; i < end; i++ {
		attempt := attempts[i]
		prefix, current := "  ", " "
		if i == selected {
			prefix = "› "
		}
		if d.attempt != nil && d.attempt.ID == attempt.ID {
			current = "●"
		}
		summary := strings.Join(strings.Fields(ansi.Strip(attempt.Result)), " ")
		if summary == "" {
			summary = strings.Join(strings.Fields(ansi.Strip(attempt.Prompt)), " ")
		}
		line := fmt.Sprintf(m.language.Text("%s%s 第 %d 轮 · %-12s", "%s%s Attempt %d · %-12s"), prefix, current, attempt.Seq, m.taskStatus(attempt.Status))
		if elapsed := m.taskAttemptElapsed(&attempt, time.Now()); elapsed != "" {
			line += " · " + elapsed
		}
		line += " · " + summary
		lines = append(lines, renderTaskRow(line, m.taskStatus(attempt.Status), attempt.Status, width, i == selected))
	}
	if hint != "" {
		lines = append(lines, hint)
	}
	return strings.Join(lines, "\n")
}

func (m *Model) taskPanelView(w, h int) string {
	s := m.tasks
	if w < 20 || h < 6 {
		lines := make([]string, h)
		lines[0] = m.language.Text("子任务", "Subtasks")
		if h > 2 {
			lines[1] = m.language.Text("请放大终端查看", "Enlarge the terminal to view")
		}
		lines[h-1] = m.language.Text("Esc 返回", "Esc back")
		return fillTaskBackground(fitTaskBody(strings.Join(lines, "\n"), w, h), w, h)
	}
	if s.shell != nil {
		return m.shellPageView(w, h)
	}
	inner, bodyHeight := taskContentSize(w, h)
	title := m.language.Text("子任务", "Subtasks")
	var status, footer, body string
	if d := s.detail; d != nil {
		overview := !d.showAttempts && d.inspector == nil && d.process == nil
		fields := m.taskDetailFields(d, overview)
		footer = m.language.Text("p 执行过程 · / 轮次 · ↑↓ 滚动 · Esc 返回", "p activity · / attempts · ↑↓ scroll · Esc back")
		if overview && d.isLatestAttempt() && m.canRetryTask(d.info) {
			footer = m.language.Text("v 重试验收 · ", "v retry review · ") + footer
		}
		status = strings.Join(fields, " · ")
		var header string
		if overview {
			header = m.taskOverviewHeader(d, inner, fields)
			if !strings.Contains(header, "\n") {
				bodyHeight++
			}
		}
		if d.list != nil && overview && (d.list.Height() != bodyHeight || d.list.Width() != inner) {
			d.list.SetSize(inner, bodyHeight)
			if d.follow {
				d.list.ScrollToBottom()
			}
		}
		if d.showAttempts {
			title = m.language.Text("‹ 子任务 / 轮次", "‹ Subtasks / Attempts")
			status = fmt.Sprintf(m.language.Text("%d 个已保存轮次", "Saved attempts: %d"), max(d.attempts.Total, len(d.attempts.Attempts)))
			body = m.taskAttemptsView(inner, bodyHeight)
			footer = m.language.Text("↑↓ 选择 · Enter 查看 · / 收起 · Esc 返回", "↑↓ select · Enter view · / collapse · Esc back")
		} else if d.inspector != nil {
			title = m.language.Text("‹ 子任务 / 工具详情", "‹ Subtasks / Tool details")
			if d.inspectedEntry != nil && d.inspectedEntry.call != nil {
				title += " / " + d.inspectedEntry.call.Name
			}
			body = d.inspector.Render()
			footer = m.language.Text("↑↓ 滚动 · PgUp/PgDn 翻页 · End 跟随 · Esc 返回", "↑↓ scroll · PgUp/PgDn page · End follow · Esc back")
			if output := d.output; output != nil {
				label := m.language.Text("完整输出", "Full output")
				if output.page.Incomplete || d.inspectedEntry != nil && d.inspectedEntry.result.OutputIncomplete {
					label = m.language.Text("已保存的部分输出", "Saved partial output")
				}
				status = fmt.Sprintf(m.language.Text("%s · %d–%d / %d 字节", "%s · %d–%d of %d bytes"), label, output.page.Offset, output.page.NextOffset, output.page.Total)
				if output.loading {
					status = m.language.Text("正在读取", "Reading ") + label + "…"
				}
				if output.page.HasMore {
					footer = m.language.Text("↑↓ 滚动 · PgDn 继续输出 · Esc 返回", "↑↓ scroll · PgDn more output · Esc back")
				}
				if output.err != "" {
					status = m.language.Text("输出不可用：", "Output unavailable: ") + output.err + m.language.Text(" · r 重试", " · r retry")
				}
			}
		} else if d.process != nil {
			p := d.process
			listHeight := processListHeight(inner, bodyHeight)
			if p.list.Width() != inner || p.list.Height() != listHeight {
				p.list.SetSize(inner, listHeight)
				if p.follow {
					p.list.ScrollToBottom()
				}
			}
			title = m.language.Text("‹ 子任务 / 执行过程 / ", "‹ Subtasks / Activity / ") + m.taskLabel(d.info)
			if d.attempt != nil {
				title += fmt.Sprintf(m.language.Text(" · 第 %d 轮", " · Attempt %d"), d.attempt.Seq)
			}
			status += fmt.Sprintf(m.language.Text(" · 已载入 %d 次调用", " · Calls loaded: %d"), len(p.calls))
			if p.follow {
				status += m.language.Text(" · 跟随最新", " · Following latest")
			} else {
				status += fmt.Sprintf(m.language.Text(" · 查看历史 · 新增 %d 次调用 · End 回到现场", " · History · %d new calls · End to follow"), p.unread)
			}
			body = processListBody(p.list.Render(), inner, bodyHeight, m.language)
			if len(p.calls) == 0 {
				body = m.language.Text("尚无工具调用，执行记录会实时更新。", "No tool calls yet. Activity updates live.")
				if d.historyHasMore() {
					body = m.language.Text("当前页没有工具调用。按 PgUp 查看更早记录。", "No tool calls on this page. Press PgUp for earlier records.")
				}
			}
			footer = m.language.Text("Enter 工具详情 · ", "Enter details · ")
			if _, ok := m.Runtime.(outputSearcher); ok {
				footer += m.language.Text("/ 搜索输出 · ", "/ find output · ")
			}
			if _, ok := m.Runtime.(outputExporter); ok {
				footer += m.language.Text("e 导出输出 · ", "e export output · ")
			}
			footer += m.language.Text("↑↓ 选择 · PgUp/PgDn 翻页 · End 跟随 · Esc 概览", "↑↓ select · PgUp/PgDn page · End follow · Esc overview")
		} else if d.list != nil {
			body = d.list.Render()
		}
		if errText := m.taskDetailError(d); errText != "" {
			status = errText
		}
		if body == "" {
			if taskAwaitingStart(d.info.Status) && !d.info.Recorded {
				reason := m.taskQueueReason(d.info.QueueReason)
				if reason == "" {
					reason = m.language.Text("等待调度", "Waiting to start")
				}
				body = reason + m.language.Text("，满足条件后自动开始。\n", "; starts automatically when ready.\n") + d.info.Prompt
			} else if d.info.Recorded {
				body = m.language.Text("正在加载执行记录…", "Loading activity…")
			} else {
				body = m.language.Text("尚无已保存的执行记录。\n", "No saved activity yet.\n") + d.info.Prompt
				if d.info.Error != "" {
					body += "\n" + d.info.Error
				}
			}
		}
		if overview {
			return renderPanelBody(w, h, bodyHeight, header, body, fitTaskHints(footer, inner))
		}
	} else {
		if len(s.items) > 0 {
			footer = m.language.Text("Enter 详情 · ", "Enter view · ")
		}
		if m.canEditTask(s.selectedItem()) {
			footer += m.language.Text("+ 追加指示 · x 停止此任务 · ", "+ add instructions · x stop task · ")
		}
		if len(s.items) > 0 {
			footer += m.language.Text("↑↓ 选择 · ", "↑↓ select · ")
		}
		footer += m.language.Text("a 范围 · ", "a scope · ")
		if _, ok := m.Runtime.(taskDeleter); ok && s.selected != "" && len(s.items) > 0 {
			footer += m.language.Text("d 删除 · ", "d delete · ")
		}
		if _, ok := m.Runtime.(demandController); ok {
			footer += m.language.Text("i 请求队列 · ", "i requests · ")
		}
		footer += m.language.Text("/ 搜索 · Esc 关闭", "/ search · Esc close")
		scope := m.language.Text("当前会话", "Current session")
		if s.allSessions {
			scope = m.language.Text("全部会话", "All sessions")
			title = m.language.Text("子任务 / 全部会话", "Subtasks / All sessions")
		}
		if s.listPage.Total > 0 {
			status = fmt.Sprintf(m.language.Text("%s  ·  %d 个任务", "%s  ·  Tasks: %d"), scope, s.listPage.Total)
		} else if s.listLoading && !s.listLoaded {
			status = scope
		}
		if s.query != "" || s.searching {
			if status != "" {
				status += " · "
			}
			status += m.language.Text("搜索：", "Search: ") + s.query
			if s.searching {
				status += "▏"
				footer = m.language.Text("Enter 完成 · Backspace 删除字符 · Esc 结束搜索", "Enter done · Backspace erase · Esc end search")
			}
		}
		if s.listError != "" {
			status = m.language.Text("读取失败：", "Could not load: ") + s.listError + m.language.Text(" · r 重试", " · r retry")
		}
		var header string
		if _, ok := m.Runtime.(shellProcessReader); ok {
			header, bodyHeight = m.taskTabHeader(false, status, w, h)
		}
		if len(s.items) == 0 {
			body = m.language.Text("当前会话还没有子任务。", "No subtasks in this session yet.")
			if s.allSessions {
				body = m.language.Text("还没有已保存的子任务。", "No saved subtasks yet.")
			}
			if s.listLoading && !s.listLoaded {
				body = m.language.Text("正在加载子任务…", "Loading subtasks…")
			}
			if s.query != "" && s.listLoaded {
				body = m.language.Text("没有匹配的子任务。", "No matching subtasks.")
			}
			body = styles.MutedStyle.Render(body)
		} else {
			selected := 0
			for i, item := range s.items {
				if s.selectionKey(item) == s.selected {
					selected = i
					break
				}
			}
			visible := max(1, bodyHeight)
			start := max(0, selected-visible+1)
			end := min(len(s.items), start+visible)
			statusWidth := 2
			if inner >= 45 {
				statusWidth = 12
				for _, item := range s.items[start:end] {
					statusWidth = max(statusWidth, ansi.StringWidth(m.taskStatus(item.Status)))
				}
				statusWidth = min(statusWidth, inner/3)
			}
			var rows []string
			for i := start; i < end; i++ {
				item := s.items[i]
				prefix := "  "
				if s.selectionKey(item) == s.selected {
					prefix = "› "
				}
				status, label := m.taskStatus(item.Status), m.taskLabel(item)
				if inner < 45 {
					status = strings.Fields(status)[0]
					label = m.taskName(item)
				}
				if s.allSessions {
					label = "[" + item.SessionID + "] " + label
				}
				label = m.taskExecutionLabel(item.Background) + " · " + label
				line := prefix + lipgloss.NewStyle().Width(statusWidth).Render(ansi.Truncate(status, statusWidth, "…")) + "  " + label
				if reason := m.taskQueueReason(item.QueueReason); reason != "" && inner >= 45 {
					line += " · " + reason
				}
				if inner >= 100 && item.Phase != "" {
					line += " · " + processing.PhaseLabel(item.Phase, m.language)
				}
				if inner >= 45 {
					metrics := m.taskListMetrics(item, inner)
					if metrics != "" {
						separator := " · "
						available := inner - ansi.StringWidth(metrics) - ansi.StringWidth(separator)
						if available >= 16 {
							left := ansi.Truncate(line, available, "…")
							line = left + strings.Repeat(" ", max(0, available-ansi.StringWidth(left))) + separator + metrics
						}
					}
				}
				rows = append(rows, renderTaskRow(line, ansi.Truncate(status, statusWidth, "…"), item.Status, inner, s.selectionKey(item) == s.selected))
			}
			body = strings.Join(rows, "\n")
		}
		if header != "" {
			return renderPanelBody(w, h, bodyHeight, header, body, fitTaskHints(footer, inner))
		}
	}
	return renderPanelFrame(w, h, title, status, body, fitTaskHints(footer, inner))
}

// Each hint starts with its key. Keep the keys visible first, then use spare
// columns for descriptions, starting with the primary action on this page.
func fitTaskHints(hints string, width int) string {
	if ansi.StringWidth(hints) <= width {
		return hints
	}
	actions := strings.Split(hints, " · ")
	keys := make([]string, len(actions))
	for i, action := range actions {
		keys[i], _, _ = strings.Cut(action, " ")
	}
	const gap = "  "
	for len(keys) > 1 && ansi.StringWidth(strings.Join(keys, gap)) > width {
		// Preserve the final Escape action while dropping secondary shortcuts.
		i := len(keys) - 2
		keys = append(keys[:i], keys[i+1:]...)
		actions = append(actions[:i], actions[i+1:]...)
	}
	room := width - ansi.StringWidth(strings.Join(keys, gap))
	for i, key := range keys {
		extra := ansi.StringWidth(actions[i]) - ansi.StringWidth(key)
		if extra <= room {
			keys[i] = actions[i]
			room -= extra
		}
	}
	return strings.Join(keys, gap)
}

// Color just the status column. Render the text around it in the same row
// background so selecting a failed task retains both visual cues.
func renderTaskRow(line, label, status string, width int, selected bool) string {
	line = ansi.Truncate(ansi.Strip(line), width, "…")
	base := lipgloss.NewStyle()
	if selected {
		base = base.Foreground(lipgloss.Color("#e0e0e0")).Background(lipgloss.Color("#303a3a"))
		line += strings.Repeat(" ", max(0, width-ansi.StringWidth(line)))
	}
	before, after, found := strings.Cut(line, label)
	if !found || label == "" {
		return base.Render(line)
	}
	renderedBefore := base.Render(before)
	if selected && strings.HasPrefix(before, "› ") {
		renderedBefore = base.Foreground(lipgloss.Color(styles.Primary)).Bold(true).Render("› ") + base.Render(before[len("› "):])
	}
	return renderedBefore + base.Foreground(taskStatusColor(status)).Render(label) + base.Render(after)
}

func taskStatusColor(status string) color.Color {
	switch status {
	case "completed", "done":
		return lipgloss.Color(styles.Green)
	case "running":
		return lipgloss.Color(styles.Primary)
	case "blocked", "failed", "unavailable":
		return lipgloss.Color(styles.Red)
	case "waiting_question", "waiting_approval", "partial", "timeout", "killed":
		return lipgloss.Color(styles.Yellow)
	}
	return styles.MutedStyle.GetForeground()
}

func (m *Model) taskExecutionLabel(background bool) string {
	if background {
		return m.language.Text("后台", "Background")
	}
	return m.language.Text("前台", "Foreground")
}

func (m *Model) taskDetailFields(d *taskDetail, overview bool) []string {
	fields := []string{m.taskStatus(d.detailStatus())}
	if d.isLatestAttempt() && d.info.Phase != "" {
		fields = append(fields, processing.PhaseLabel(d.info.Phase, m.language))
	}
	if elapsed := m.taskAttemptElapsed(d.attempt, time.Now()); elapsed != "" {
		fields = append(fields, elapsed)
	}
	if !overview && d.info.Isolation == "worktree" {
		switch d.info.WorkspaceKind {
		case "snapshot":
			fields = append(fields, m.language.Text("工作区快照", "Workspace snapshot"))
		case "head":
			fields = append(fields, m.language.Text("HEAD 独立副本", "Isolated HEAD copy"))
		default:
			fields = append(fields, m.language.Text("独立副本", "Isolated copy"))
		}
	} else if !overview && d.info.Isolation == "shared" {
		fields = append(fields, m.language.Text("共享工作区", "Shared workspace"))
	}
	if !overview && d.info.Profile != "" {
		fields = append(fields, d.info.Profile)
	}
	if d.isLatestAttempt() {
		if reason := m.taskQueueReason(d.info.QueueReason); reason != "" {
			fields = append(fields, reason)
		}
	}
	if d.showProcess && d.process == nil && d.currentCursor() > 0 {
		fields = append(fields, fmt.Sprintf(m.language.Text("记录 %d–%d / %d", "Records %d–%d of %d"), d.page.Before, d.page.End, d.page.Total))
	}
	if d.process == nil && !d.follow && d.newRecords > 0 {
		fields = append(fields, fmt.Sprintf(m.language.Text("新增 %d 条", "%d new records"), d.newRecords))
	}
	if d.newAttempt {
		fields = append(fields, m.language.Text("有新轮次，按 ] 查看", "New attempt, press ] to view"))
	}
	if !d.historyLoaded && (d.loading || d.attemptsLoading) {
		fields = append(fields, m.language.Text("加载中", "Loading"))
	}
	return fields
}

func (m *Model) taskDetailError(d *taskDetail) string {
	if d.err != "" {
		return m.language.Text("读取失败：", "Could not load: ") + d.err + m.language.Text(" · r 重试", " · r retry")
	}
	if failure := d.promptErr; failure != nil {
		if failure.cause != nil {
			return fmt.Sprintf(m.language.Text("读取完整任务提示词失败：%v · r 重试", "Could not read the full task prompt: %v · r retry"), failure.cause)
		}
		return fmt.Sprintf(m.language.Text("未找到本轮完整任务提示词（起始记录 %d） · r 重试", "Full prompt for this attempt not found (starting record %d) · r retry"), failure.start)
	}
	return ""
}

func (m *Model) taskOverviewHeader(d *taskDetail, width int, fields []string) string {
	sty := styles.DefaultStyles()
	clean := func(s string) string { return strings.Join(strings.Fields(ansi.Strip(s)), " ") }
	attempt := ""
	if d.attempt != nil {
		attempt = fmt.Sprintf(m.language.Text("第 %d 轮", "Attempt %d"), d.attempt.Seq)
	}
	title := overviewTitle(clean(m.taskName(d.info)), attempt, width)
	if errText := m.taskDetailError(d); errText != "" {
		return title + "\n" + sty.Red.Render(ansi.Truncate(clean(errText), width, "…"))
	}
	_, label, _ := strings.Cut(fields[0], " ")
	state := lipgloss.NewStyle().Foreground(taskStatusColor(d.detailStatus())).Bold(true).Render(clean(label))
	for _, field := range fields[1:] {
		state += "  " + sty.Muted.Render(clean(field))
	}
	return overviewHeader(title, state, width)
}

func overviewTitle(name, round string, width int) string {
	sty := styles.DefaultStyles()
	title := sty.Teal.Bold(true).Render(ansi.Truncate(name, width, "…"))
	if round != "" && ansi.StringWidth(name)+2+ansi.StringWidth(round) <= width {
		title += "  " + sty.Muted.Render(round)
	}
	return title
}

func overviewHeader(title, state string, width int) string {
	line := title + "   " + state
	if ansi.StringWidth(line) <= width {
		return line
	}
	return title + "\n" + ansi.Truncate(state, width, "…")
}

func renderPanelFrame(w, h int, title, status, body, footer string) string {
	inner, bodyHeight := taskContentSize(w, h)
	sty := styles.DefaultStyles()
	row := func(text string) string { return ansi.Truncate(text, inner, "…") }
	header := sty.Teal.Bold(true).Render(row(ansi.Strip(title))) + "\n" + sty.Muted.Render(row(ansi.Strip(status)))
	return renderPanelBody(w, h, bodyHeight, header, body, footer)
}

func renderPanelBody(w, h, bodyHeight int, header, body, footer string) string {
	inner, _ := taskContentSize(w, h)
	sty := styles.DefaultStyles()
	gap := "\n"
	if h >= 16 {
		gap = "\n\n"
	}
	content := header + gap + fitTaskBody(body, inner, bodyHeight) + gap + sty.Muted.Render(ansi.Truncate(footer, inner, "…"))
	style := lipgloss.NewStyle().Background(lipgloss.Color("#1b1e1e")).Width(w).Height(h)
	if w >= 32 && h >= 10 {
		style = style.Border(lipgloss.RoundedBorder()).BorderForeground(sty.Subtle.GetForeground()).Padding(0, 1)
	}
	return fillTaskBackground(style.Render(content), w, h)
}

// Nested message/Markdown styles can reset the terminal background. Fill only
// default-background cells after parsing those styles, retaining explicit
// backgrounds such as code blocks and the selected task row.
func fillTaskBackground(content string, width, height int) string {
	canvas := lipgloss.NewCanvas(width, height).Compose(lipgloss.NewLayer(content))
	background := lipgloss.Color("#1b1e1e")
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			cell := canvas.CellAt(x, y)
			if cell == nil || cell.Width == 0 {
				continue
			}
			filled := *cell
			if cell.Style.Bg == nil {
				filled.Style.Bg = background
			} else {
				continue
			}
			canvas.SetCell(x, y, &filled)
		}
	}
	return canvas.Render()
}

func taskContentSize(w, h int) (int, int) {
	spacing := 0
	if h >= 16 {
		spacing = 2
	}
	if w < 32 || h < 10 {
		return max(1, w), max(1, h-3-spacing)
	}
	return max(1, w-4), max(1, h-5-spacing)
}

func fitTaskBody(body string, width, height int) string {
	lines := strings.Split(body, "\n")
	if len(lines) > height {
		lines = lines[:height]
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "…")
	}
	return strings.Join(lines, "\n")
}

func (m *Model) taskLabel(info controlruntime.SubagentSummary) string {
	return text.TruncateByRune(info.ID, 8) + " · " + m.taskName(info)
}

func (m *Model) taskName(info controlruntime.SubagentSummary) string {
	name := strings.Join(strings.Fields(ansi.Strip(info.Title)), " ")
	if name == "" {
		name = info.Profile
	}
	if name == "" {
		name = m.language.Text("子任务", "Subtasks")
	}
	return name
}

func (d *taskDetail) visibleRecords() []controlruntime.SubagentRecord {
	if d.attempt == nil {
		return d.page.Records
	}
	inside := func(sequence int) bool {
		return sequence >= d.attempt.TranscriptStart && sequence <= d.attempt.TranscriptEnd
	}
	records := make([]controlruntime.SubagentRecord, 0, len(d.page.Records))
	for i, record := range d.page.Records {
		if record.ContextOnly {
			if i+1 < len(d.page.Records) && inside(d.page.Records[i+1].Sequence) {
				records = append(records, record)
			}
			continue
		}
		if inside(record.Sequence) {
			records = append(records, record)
		}
	}
	return records
}

func formatTaskTokens(count int) string {
	if count < 1000 {
		return fmt.Sprint(count)
	}
	value, unit := float64(count)/1000, "K"
	if count >= 1_000_000 {
		value, unit = float64(count)/1_000_000, "M"
	}
	text := strings.TrimSuffix(fmt.Sprintf("%.1f", value), ".0")
	return text + unit
}

// taskAttemptElapsed uses persisted usage when available and timestamps for live attempts.
func (m *Model) taskAttemptElapsed(attempt *controlruntime.SubagentAttemptSummary, now time.Time) string {
	if attempt == nil {
		return ""
	}
	elapsed := time.Duration(attempt.DurationMs) * time.Millisecond
	if elapsed <= 0 {
		if attempt.StartedAt.IsZero() {
			return ""
		}
		end := attempt.EndedAt
		if end.IsZero() {
			switch attempt.Status {
			case "running", "waiting_approval", "waiting_question":
				end = now
			default:
				return ""
			}
		}
		elapsed = end.Sub(attempt.StartedAt)
	}
	if elapsed < 0 {
		elapsed = 0
	}
	return m.language.Text("耗时 ", "Elapsed ") + elapsed.Round(100*time.Millisecond).String()
}

func (m *Model) taskListMetrics(info controlruntime.SubagentSummary, width int) string {
	if info.RunCount == 0 {
		return m.language.Text("尚未执行", "Not started")
	}
	parts := []string{fmt.Sprintf(m.language.Text("轮次 %d", "Attempts %d"), info.RunCount)}
	attempt := info.LatestAttempt
	if attempt == nil {
		return strings.Join(parts, " · ")
	}
	if total := attempt.CacheHitTokens + attempt.CacheMissTokens; total > 0 {
		parts = append(parts, fmt.Sprintf(m.language.Text("缓存 %.0f%%", "Cache %.0f%%"), float64(attempt.CacheHitTokens)*100/float64(total)))
	}
	if width >= 100 {
		if attempt.ContextWindow > 0 {
			parts = append(parts, m.language.Text("上下文 ", "Context ")+formatTaskTokens(attempt.ContextTokens)+"/"+formatTaskTokens(attempt.ContextWindow))
		} else if attempt.ContextTokens > 0 {
			parts = append(parts, m.language.Text("上下文 ", "Context ")+formatTaskTokens(attempt.ContextTokens))
		}
	}
	parts = append(parts, fmt.Sprintf(m.language.Text("工具 %d", "Tools %d"), attempt.ToolUseCount))
	if elapsed := m.taskAttemptElapsed(attempt, time.Now()); elapsed != "" {
		parts = append(parts, elapsed)
	}
	return strings.Join(parts, " · ")
}

func (m *Model) rebuildTaskDetail() {
	d := m.tasks.detail
	if d == nil {
		return
	}
	if d.process != nil {
		m.rebuildTaskProcess()
		return
	}
	sty := styles.DefaultStyles()
	anchor, line := d.list.ViewportAnchor()
	anchorKey := ""
	if anchor < len(d.entries) {
		anchorKey = d.entries[anchor].key
	}
	records := d.visibleRecords()
	results := make(map[string]controlruntime.SubagentRecord, len(d.committedResults)+len(records))
	for id, result := range d.committedResults {
		results[id] = result
	}
	calls := make(map[string]controlruntime.SubagentToolCall)
	callSequences := make(map[string]int)
	for _, record := range records {
		if record.ToolCallID != "" {
			results[record.ToolCallID] = record
		}
		for _, call := range record.ToolCalls {
			calls[call.ID] = call
			callSequences[call.ID] = record.Sequence
		}
	}
	rejected := rejectedTaskHandoffs(records, d.committedResults)
	var entries []taskEntry
	prefix := "task:"
	if d.attempt != nil {
		prefix = "attempt:" + d.attempt.ID + ":"
	}
	previous := make(map[string]taskEntry, len(d.entries))
	for _, entry := range d.entries {
		previous[entry.key] = entry
	}
	add := func(key string, state any, create func() components.Item) {
		key = prefix + key
		entry := taskEntry{key: key, renderState: state}
		if old, ok := previous[key]; ok && reflect.DeepEqual(old.renderState, state) {
			entry.item = old.item
		} else {
			entry.item = create()
		}
		entries = append(entries, entry)
	}
	addText := func(key, role, text, reasoning string) {
		state := struct{ Role, Text, Reasoning string }{role, text, reasoning}
		add(key, state, func() components.Item {
			switch role {
			case "user":
				return message.NewUserMessageItem(&sty, text)
			case "system":
				return message.NewSystemMessageItem(&sty, text)
			default:
				item := message.NewAssistantMessageItem(&sty, text)
				item.SetReasoning(reasoning)
				return item
			}
		})
	}
	makeBlock := func(call controlruntime.SubagentToolCall) (block.ContentBlock, controlruntime.SubagentRecord) {
		result, done := results[call.ID]
		if live, ok := d.tools[call.ID]; ok && !done {
			result = controlruntime.SubagentRecord{Content: live.payload.Preview, ToolCallID: call.ID}
			if live.done {
				result.Content = live.payload.Output
				result.IsError = live.payload.IsError
				done = true
			}
		}
		content := result.Content
		if !done && content == "" {
			content = m.language.Text("执行中…", "Running…")
			if d.detailStatus() != "running" && !strings.HasPrefix(d.detailStatus(), "waiting_") {
				end := d.info.TranscriptSeq
				if d.attempt != nil {
					end = d.attempt.TranscriptEnd
				}
				content = m.language.Text("结果在后续记录中", "Result appears in later records")
				if callSequences[call.ID] >= end {
					content = m.language.Text("未记录到工具结果", "No tool result recorded")
				}
			}
		}
		if result.OutputPath != "" && call.Name != "shell" {
			label := m.language.Text("完整输出", "Full output")
			if result.OutputIncomplete {
				label = m.language.Text("已保存的部分输出", "Saved partial output")
			}
			content += "\n" + label + "：" + result.OutputPath
		}
		tool := m.liveToolBlock(call.Name, call.ID, call.Arguments)
		tool.Content, tool.Done, tool.IsError = content, done, result.IsError
		return tool, result
	}
	addTool := func(call controlruntime.SubagentToolCall, sequence int) {
		failure, failed := rejected[taskHandoffKey{sequence, call.ID}]
		if call.Name == "nekocode_submit_result" && !failed {
			addText("result:"+call.ID, "assistant", m.taskResultText(call.Arguments), "")
			return
		}
		toolBlock, result := makeBlock(call)
		key := "tool:" + call.ID
		if failed {
			result = failure
			toolBlock.Content, toolBlock.IsError, toolBlock.Done = failure.Content, true, true
			key = fmt.Sprintf("rejected:%d:%s", sequence, call.ID)
		}
		add(key, toolBlock, func() components.Item {
			item := message.NewAssistantMessageItem(&sty, "")
			item.SetBlocks([]block.ContentBlock{toolBlock})
			return item
		})
		copyCall := call
		entries[len(entries)-1].call, entries[len(entries)-1].result = &copyCall, result
	}
	if d.showProcess {
		for _, record := range records {
			key := fmt.Sprintf("record:%d", record.Sequence)
			switch record.Role {
			case "user":
				if !record.ContextOnly {
					if record.RuntimeEvent {
						content := record.Content
						if strings.HasPrefix(content, "[Sub-agent completion protocol]") {
							content = m.language.Text("任务结果需要补全，正在继续执行。", "The task is continuing to complete its result.")
						}
						addText(key, "system", content, "")
					} else {
						addText(key, "user", strings.TrimPrefix(record.Content, "[Current delegated task]\n"), "")
					}
				}
			case "assistant":
				content, reasoning := processing.DisplayText(record.Content), processing.DisplayText(record.Reasoning)
				if !record.ContextOnly && (content != "" || reasoning != "") {
					addText(key, "assistant", content, reasoning)
				}
				for _, call := range record.ToolCalls {
					if record.ContextOnly {
						if _, ok := results[call.ID]; !ok {
							continue
						}
					}
					addTool(call, record.Sequence)
				}
			case "system":
				if !record.ContextOnly {
					addText(key, "system", record.Content, "")
				}
			}
		}
		var liveIDs []string
		for id, live := range d.tools {
			if _, ok := calls[id]; !ok && !live.done {
				liveIDs = append(liveIDs, id)
			}
		}
		sort.Strings(liveIDs)
		for _, id := range liveIDs {
			live := d.tools[id]
			addTool(controlruntime.SubagentToolCall{ID: id, Name: live.payload.ToolName, Arguments: live.payload.Args}, 0)
		}
	} else {
		status := d.detailStatus()
		prompt := d.info.Prompt
		if d.attempt != nil {
			prompt = d.attempt.Prompt
		}
		if d.fullPromptLoaded {
			prompt = d.fullPrompt
		}
		if prompt != "" {
			addText("delegated-prompt", "user", prompt, "")
		}
		if note := m.taskSchedulingNote(d.info.SchedulingNote); note != "" {
			if d.info.Isolation == "shared" {
				note += m.language.Text("；具有写入能力的任务按顺序执行。", "; tasks with write access run in sequence.")
			}
			addText("workspace-note", "system", note, "")
		}
		if !d.active() {
			result := ""
			role := "assistant"
			for _, record := range records {
				for _, call := range record.ToolCalls {
					if _, failed := rejected[taskHandoffKey{record.Sequence, call.ID}]; call.Name == "nekocode_submit_result" && !failed {
						var reply struct{ Summary string }
						if json.Unmarshal([]byte(call.Arguments), &reply) == nil && strings.TrimSpace(reply.Summary) != "" {
							result = reply.Summary
						}
					}
				}
			}
			if result == "" && d.loading && (d.attempt != nil || !taskBeforeAttempt(d.info)) {
				result = m.language.Text("正在加载完整结果…", "Loading full result…")
			}
			if result == "" {
				if d.attempt != nil {
					result = block.TaskReplySummary(d.attempt.Result)
				} else if !taskBeforeAttempt(d.info) {
					result = block.TaskReplySummary(d.info.Result)
				}
				if status == "partial" {
					if reason, missing := strings.CutPrefix(result, "Sub-agent did not submit a structured result: "); missing {
						role = "system"
						result = m.language.Text("子任务结束时未提交最终回复。", "The subtask ended without a final reply.")
						if strings.HasPrefix(reason, "step_limit reached") {
							result = m.language.Text("子任务已达到步数上限，未提交最终回复。", "The subtask reached its step limit without submitting a final reply.")
						}
					}
				}
			}
			if result == "" && d.isLatestAttempt() {
				result = d.info.Error
			}
			if result == "" {
				result = m.taskStatus(status) + m.language.Text("，按 p 查看本次过程。", ". Press p to view activity.")
			}
			addText("final", role, result, "")
		}
		if d.info.Background && d.isLatestAttempt() {
			info := d.info
			fields := []string{"ID " + info.ID}
			if info.BackgroundTokens > 0 {
				fields = append(fields, fmt.Sprintf("%d tok", info.BackgroundTokens))
			}
			if info.PendingInstructions > 0 {
				fields = append(fields, fmt.Sprintf(m.language.Text("%d 条指示待接收", "%d unread instructions"), info.PendingInstructions))
			}
			var review string
			switch info.Delivery {
			case "pending":
				review = m.language.Text("等待验收", "Awaiting review")
			case "claimed":
				review = m.language.Text("验收中", "Reviewing")
			case "delivered":
				review = m.language.Text("结果已送达", "Result delivered")
			case "failed":
				review = m.language.Text("验收失败", "Review failed")
			case "stopped":
				review = m.language.Text("验收已停止", "Review stopped")
			}
			if review != "" {
				if info.DeliveryAttempts > 0 {
					review += fmt.Sprintf(m.language.Text("（%d 次）", " (%d attempts)"), info.DeliveryAttempts)
				}
				fields = append(fields, review)
			}
			text := strings.Join(fields, "  ·  ")
			if info.Delivery == "failed" && info.DeliveryError != "" {
				text += "\n" + cleanPanelText(ansi.Strip(info.DeliveryError))
			}
			addText("background-status", "system", text, "")
		}
	}
	if d.atLatestTail() && d.showProcess {
		if d.follow || d.inspector != nil {
			d.livePreview = nil
			if live := d.liveMessage; live != nil {
				content, reasoning := processing.DisplayText(live.text.String()), processing.DisplayText(live.reasoning.String())
				if content != "" || reasoning != "" {
					addText(fmt.Sprintf("record:%d", live.sequence), "assistant", content, reasoning)
					d.livePreview = &taskLivePreview{sequence: live.sequence, entry: entries[len(entries)-1]}
				}
			}
		} else if d.livePreview != nil {
			// Paused reading freezes the displayed preview, while new deltas
			// continue accumulating separately until following resumes.
			entries = append(entries, d.livePreview.entry)
		}
	}
	if d.active() {
		if d.processing == nil {
			d.processing = processing.NewProcessingItem(&sty)
		}
		p := d.processing
		output, thinking := p.OutputText(), p.ThinkingText()
		if d.follow || d.inspector != nil {
			output, thinking = taskProcessingText(records, d.liveMessage)
		}
		p.UseHistorySummary(m.language)
		phase := m.taskStatus(d.detailStatus())
		if d.detailStatus() == "running" && d.isLatestAttempt() && d.info.Phase != "" {
			phase = d.info.Phase
		}
		p.SetStatusText(phase)
		toolCalls := d.processingToolCalls(records)
		blocks := make([]block.ContentBlock, 0, len(toolCalls))
		for _, call := range toolCalls {
			toolBlock, _ := makeBlock(call)
			blocks = append(blocks, toolBlock)
		}
		if !reflect.DeepEqual(p.Blocks(), blocks) {
			p.SetBlocks(blocks)
		}
		p.SetStreamText(output, thinking)
		p.SetTodos(taskProcessingTodos(records, results))
		p.SetSkill(strings.Join(d.info.Skills, ", "))
		entries = append(entries, taskEntry{key: "processing", item: p})
	} else {
		d.processing = nil
	}
	items := make([]components.Item, len(entries))
	for i, entry := range entries {
		if assistant, ok := entry.item.(*message.AssistantMessageItem); ok {
			assistant.SetLanguage(m.language)
		}
		items[i] = entry.item
	}
	// Keep cached renders and offsets when the page structure is stable.
	stable := len(entries) >= len(d.entries)
	for i := 0; stable && i < len(d.entries); i++ {
		stable = entries[i].key == d.entries[i].key
	}
	if stable {
		for i, old := range d.entries {
			if old.item != entries[i].item || entries[i].key == "processing" {
				d.list.ReplaceItem(i, entries[i].item)
			}
		}
		d.list.AppendItems(items[len(d.entries):]...)
	} else {
		d.list.SetItems(items...)
	}
	d.entries = entries
	d.list.SetGap(1)
	m.resizeTasks()
	if d.follow {
		d.list.ScrollToBottom()
	} else {
		for i, entry := range entries {
			if entry.key == anchorKey {
				anchor = i
				break
			}
		}
		d.list.RestoreViewportAnchor(anchor, line)
	}
}

type taskHandoffKey struct {
	sequence int
	callID   string
}

// Associate each submission with replies from its exchange. On an older
// page the immediately following result may already be cached.
func rejectedTaskHandoffs(records []controlruntime.SubagentRecord, cached map[string]controlruntime.SubagentRecord) map[taskHandoffKey]controlruntime.SubagentRecord {
	failures := make(map[taskHandoffKey]controlruntime.SubagentRecord)
	replies := make(map[string]controlruntime.SubagentRecord)
	if len(records) > 0 {
		next := records[len(records)-1].Sequence + 1
		for id, reply := range cached {
			if reply.Sequence == next {
				replies[id] = reply
			}
		}
	}
	for i := len(records) - 1; i >= 0; i-- {
		record := records[i]
		if record.Role == "tool" {
			replies[record.ToolCallID] = record
			continue
		}
		if record.Role == "user" && record.RuntimeEvent {
			continue
		}
		for _, call := range record.ToolCalls {
			if reply := replies[call.ID]; call.Name == "nekocode_submit_result" && reply.IsError {
				failures[taskHandoffKey{record.Sequence, call.ID}] = reply
			}
		}
		clear(replies)
	}
	return failures
}

func (m *Model) taskResultText(arguments string) string {
	var result struct {
		protocol.TaskReport
		VerificationChecks []protocol.TaskReviewCheck `json:"verification_checks"`
	}
	if json.Unmarshal([]byte(arguments), &result) != nil {
		return arguments
	}
	var out strings.Builder
	out.WriteString(m.language.Text("**结果**\n\n", "**Result**\n\n") + result.Summary)
	if result.Outcome != "" {
		fmt.Fprintf(&out, m.language.Text("\n\n**交接状态**\n\n%s", "\n\n**Handoff status**\n\n%s"), result.Outcome)
	}
	if result.NextAction != "" {
		fmt.Fprintf(&out, m.language.Text("\n\n**下一步**\n\n%s", "\n\n**Next step**\n\n%s"), result.NextAction)
	}
	if result.Verification != "" {
		out.WriteString(m.language.Text("\n\n**验证**\n\n", "\n\n**Verification**\n\n") + result.Verification)
	}
	for _, check := range result.VerificationChecks {
		fmt.Fprintf(&out, "\n\n**%s** · %s", check.Name, check.Status)
		if check.Method != "" {
			fmt.Fprintf(&out, " · %s", check.Method)
		}
		fmt.Fprintf(&out, m.language.Text("\n\n证据：%s\n\n入口：%s\n\n范围：%s", "\n\nEvidence: %s\n\nEntry point: %s\n\nScope: %s"), check.Evidence, check.Entrypoint, check.Scope)
		for _, limitation := range check.Limitations {
			fmt.Fprintf(&out, m.language.Text("\n\n限制：%s", "\n\nLimitation: %s"), limitation)
		}
	}
	for _, section := range []struct {
		name  string
		items []string
	}{{m.language.Text("验证缺口", "Verification gaps"), result.VerificationGaps}, {m.language.Text("证据", "Evidence"), result.Evidence}, {m.language.Text("执行凭证", "Execution receipts"), result.EvidenceIDs}, {m.language.Text("文件", "Files"), result.Files}, {m.language.Text("未完成", "Unfinished"), result.Unfinished}, {m.language.Text("风险", "Risks"), result.Risks}} {
		if len(section.items) > 0 {
			out.WriteString("\n\n**" + section.name + "**\n")
			for _, item := range section.items {
				out.WriteString("\n- " + item)
			}
		}
	}
	return out.String()
}

type taskToolRecord struct {
	call     *controlruntime.SubagentToolCall
	result   *controlruntime.SubagentRecord
	sequence int
}

func (d *taskDetail) indexToolRecords(records []controlruntime.SubagentRecord) map[string]taskToolRecord {
	byID := make(map[string]taskToolRecord)
	for i := range records {
		record := &records[i]
		sequence := record.Sequence
		if record.ContextOnly {
			// An upper bound until the owning assistant record is loaded.
			sequence = d.page.Before - 1
		}
		for j := range record.ToolCalls {
			call := &record.ToolCalls[j]
			entry := byID[call.ID]
			entry.call, entry.sequence = call, sequence
			byID[call.ID] = entry
		}
		if id := record.ToolCallID; id != "" {
			entry := byID[id]
			entry.result = record
			byID[id] = entry
		}
	}
	return byID
}

func (d *taskDetail) findToolSnapshot(records []controlruntime.SubagentRecord, call controlruntime.SubagentToolCall) (controlruntime.SubagentToolCall, controlruntime.SubagentRecord) {
	var saved taskToolRecord
	for i := range records {
		record := &records[i]
		for j := range record.ToolCalls {
			if record.ToolCalls[j].ID == call.ID {
				saved.call = &record.ToolCalls[j]
			}
		}
		if record.ToolCallID == call.ID {
			saved.result = record
		}
	}
	return d.toolSnapshot(call, saved)
}

func (d *taskDetail) toolSnapshot(call controlruntime.SubagentToolCall, saved taskToolRecord) (controlruntime.SubagentToolCall, controlruntime.SubagentRecord) {
	if saved.call != nil {
		call = *saved.call
	}
	result := d.committedResults[call.ID]
	if saved.result != nil {
		result = *saved.result
	}
	if live, ok := d.tools[call.ID]; ok {
		if saved.call == nil && live.payload.Args != "" {
			call.Arguments = live.payload.Args
		}
		if result.ToolCallID != "" || result.Sequence > 0 {
			return call, result
		}
		if live.done {
			result.Content = live.payload.Output
			result.IsError = live.payload.IsError
		} else if result.Content == "" {
			result.Content = live.payload.Preview
		}
	}
	return call, result
}

func (m *Model) inspectVisibleTaskTool() tea.Cmd {
	d := m.tasks.detail
	if d == nil {
		return nil
	}
	index, skipped := d.list.ViewportAnchor()
	// Enter targets the first visible tool, rather than an off-screen call.
	remaining := d.list.Height() + skipped
	processingVisible := false
	for i := index; i < len(d.entries) && remaining > 0; i++ {
		entry := d.entries[i]
		processingVisible = processingVisible || entry.key == "processing"
		if entry.call != nil {
			return m.inspectTaskTool(entry)
		}
		remaining -= lipgloss.Height(entry.item.Render(d.list.Width())) + 1
	}
	if d.processing != nil && processingVisible {
		records := d.visibleRecords()
		withOutput := make(map[string]bool)
		for _, record := range records {
			if record.OutputPath != "" {
				withOutput[record.ToolCallID] = true
			}
		}
		calls := d.processingToolCalls(records)
		candidate := -1
		for i, call := range calls {
			candidate = i
			if withOutput[call.ID] || d.committedResults[call.ID].OutputPath != "" {
				break
			}
		}
		if candidate >= 0 {
			call, result := d.findToolSnapshot(records, calls[candidate])
			return m.inspectTaskTool(taskEntry{key: "processing:tool:" + call.ID, call: &call, result: result})
		}
	}
	return nil
}

func (m *Model) inspectTaskTool(entry taskEntry) tea.Cmd {
	d := m.tasks.detail
	if d.process != nil {
		d.process.follow = false
	}
	d.inspectedEntry = &entry
	d.inspectedKey = entry.key
	d.output = nil
	m.renderTaskInspector()
	d.inspectorFollow = d.inspector.AtBottom()
	if entry.result.OutputPath != "" && entry.result.Sequence > 0 {
		if _, ok := m.Runtime.(controlruntime.SubagentOutputReader); ok {
			d.inspectorFollow = false
			d.output = &taskOutputWindow{sequence: entry.result.Sequence, offsets: []int64{0}}
			return m.loadTaskOutput(0)
		}
	}
	return nil
}
