package taskpanel

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components"
	"nekocode/client/tui/components/processing"
	"nekocode/client/tui/styles"
	"nekocode/internal/text"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func (m *Model) Resize(w, h int) {
	m.width, m.height = w, h
	if m.overlay != nil {
		m.overlay.renderedView = ""
	}
	m.resizeTasks()
}

func (m *Model) resizeTasks() {
	if m.overlay == nil || m.overlay.detail == nil {
		return
	}
	d := m.overlay.detail
	inner, height := components.ContentSize(m.width, m.height)
	if d.inspector != nil {
		d.inspector.SetSize(inner, height)
	}
	if d.list != nil {
		m.layoutTaskOverview(d, inner, height)
	}
}

// The overview alone can use a single-line header. Keep its scroll anchor
// stable when a resize or a status change moves that header onto two lines.
func (m *Model) layoutTaskOverview(d *taskDetail, width, height int) (string, int) {
	header := m.taskOverviewHeader(d, width)
	if !strings.Contains(header, "\n") {
		height++
	}
	if d.list != nil && (d.list.Height() != height || d.list.Width() != width) {
		d.list.SetSize(width, height)
		if d.follow {
			d.list.ScrollToBottom()
		}
	}
	return header, height
}

func (m *Model) View(w, h int) string {
	s := m.overlay
	if w <= 0 || h <= 0 {
		return ""
	}
	if w < 20 || h < 6 {
		lines := make([]string, h)
		lines[0] = m.language.Text("子任务", "Subtasks")
		if h > 2 {
			lines[1] = m.language.Text("请放大终端查看", "Enlarge the terminal to view")
		}
		lines[h-1] = m.language.Text("Esc 返回", "Esc back")
		return components.FillBackground(components.FitPanelBody(strings.Join(lines, "\n"), w, h), w, h)
	}
	if s.shell != nil {
		return m.shellPageView(w, h)
	}
	if s.detail != nil {
		return m.taskDetailView(w, h)
	}
	return m.taskListView(w, h)
}

func (m *Model) taskDetailView(w, h int) string {
	d := m.overlay.detail
	if d.showingOverview() {
		return m.taskOverviewView(w, h)
	}
	inner, bodyHeight := components.ContentSize(w, h)
	var title, status, footer, body string
	if d.showAttempts {
		title = m.language.Text("‹ 子任务 / 轮次", "‹ Subtasks / Attempts")
		status = fmt.Sprintf(m.language.Text("%d 个已保存轮次", "Saved attempts: %d"), max(d.attempts.Total, len(d.attempts.Attempts)))
		body = m.taskAttemptsView(inner, bodyHeight)
		footer = m.language.Text("↑↓ 选择 · Enter 查看 · / 收起 · Esc 返回", "↑↓ select · Enter view · / collapse · Esc back")
	} else if d.inspector != nil {
		title = m.language.Text("‹ 子任务 / 工具详情", "‹ Subtasks / Tool details")
		if e := d.inspectedEntry; e != nil {
			var meta []string
			if e.number > 0 {
				meta = append(meta, fmt.Sprintf("#%d", e.number))
			}
			if e.sequence > 0 {
				meta = append(meta, fmt.Sprintf(m.language.Text("消息 #%d", "msg #%d"), e.sequence))
			}
			if len(meta) > 0 {
				title += " / " + strings.Join(meta, " · ") + " · " + e.call.Name
			} else {
				title += " / " + e.call.Name
			}
		}
		body = d.inspector.Render()
		footer = m.language.Text("↑↓ 滚动 · PgUp/PgDn 翻页 · End 跟随 · Esc 返回", "↑↓ scroll · PgUp/PgDn page · End follow · Esc back")
		if output := d.output; output != nil {
			label := m.language.Text("完整输出", "Full output")
			if output.page.Incomplete || d.inspectedEntry != nil && d.inspectedEntry.outputIncomplete {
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
		} else {
			status = strings.Join(m.taskDetailFields(d, false), " · ")
		}
	} else {
		status = strings.Join(m.taskDetailFields(d, false), " · ")
		p := d.process
		title = m.language.Text("‹ 子任务 / 执行过程 / ", "‹ Subtasks / Activity / ") + m.taskLabel(d.info)
		if d.attempt != nil {
			title += fmt.Sprintf(m.language.Text(" · 第 %d 轮", " · Attempt %d"), d.attempt.Seq)
		}
		status += fmt.Sprintf(m.language.Text(" · 已载入 %d 次调用", " · Calls loaded: %d"), len(p.calls))
		if !p.follow {
			status += fmt.Sprintf(m.language.Text(" · 查看历史 · 新增 %d 次调用 · End 回到现场", " · History · %d new calls · End to follow"), p.unread)
		} else if d.active() {
			status += m.language.Text(" · 跟随最新", " · Following latest")
		}
		body = m.taskProcessBody(d, inner, bodyHeight)
		footer = m.taskProcessHints(d)
		if d.err != "" {
			status = m.taskDetailError(d)
		}
	}
	return components.RenderFrame(w, h, title, status, body, components.FitHints(footer, inner))
}

func (m *Model) taskOverviewView(w, h int) string {
	d := m.overlay.detail
	inner, height := components.ContentSize(w, h)
	header, bodyHeight := m.layoutTaskOverview(d, inner, height)
	tr := m.language.Text
	footer := tr("Enter 执行过程 · ", "Enter activity · ")
	if d.isLatestAttempt() {
		if d.info.Background {
			footer += tr("? 任务信息 · ", "? task info · ")
		}
		if CanInspectWorktree(m.Runtime, m.DisplayedSession, d.info) {
			footer = tr("w 差异 · i 检查补丁 · ", "w diff · i verify patch · ") + footer
		} else if canEdit(m.Runtime, d.info) {
			footer = tr("+ 追加 · x 停止 · ", "+ instruct · x stop · ") + footer
		}
		if canRetry(m.Runtime, d.info) {
			footer = tr("v 重试验收 · ", "v retry review · ") + footer
		}
	}
	footer += tr("/ 轮次 · ↑↓ 滚动 · Esc 返回", "/ attempts · ↑↓ scroll · Esc back")
	var body string
	if d.list != nil {
		body = d.list.Render()
	}
	if body == "" {
		if protocol.TaskQueued(d.info.Status) && !d.info.Recorded {
			reason := QueueReason(m.language, d.info.QueueReason)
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
	return components.RenderBody(w, h, bodyHeight, header, body, components.FitHints(footer, inner))
}

func (m *Model) taskDetailFields(d *taskDetail, overview bool) []string {
	fields := []string{Status(m.language, d.detailStatus())}
	if overview && d.isLatestAttempt() && d.info.Status == d.detailStatus() {
		if attention := m.taskRowStatus(d.info); attention != fields[0] {
			fields = append(fields, attention)
		}
	}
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
		if reason := QueueReason(m.language, d.info.QueueReason); reason != "" {
			fields = append(fields, reason)
		}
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

func (m *Model) taskOverviewHeader(d *taskDetail, width int) string {
	sty := styles.DefaultStyles()
	clean := func(s string) string { return strings.Join(strings.Fields(ansi.Strip(s)), " ") }
	attempt := ""
	if d.attempt != nil {
		attempt = fmt.Sprintf(m.language.Text("第 %d 轮", "Attempt %d"), d.attempt.Seq)
	}
	title := components.OverviewTitle(clean(Name(m.language, d.info)), attempt, width)
	if errText := m.taskDetailError(d); errText != "" {
		return title + "\n" + sty.Red.Render(ansi.Truncate(clean(errText), width, "…"))
	}
	fields := m.taskDetailFields(d, true)
	_, label, _ := strings.Cut(fields[0], " ")
	style := lipgloss.NewStyle().Foreground(statusColor(d.detailStatus()))
	if d.isLatestAttempt() && d.info.Status == d.detailStatus() {
		style = BoardStatusStyle(d.info)
	}
	state := style.Bold(true).Render(clean(label))
	for _, field := range fields[1:] {
		state += "  " + sty.Muted.Render(clean(field))
	}
	if d.attempt != nil {
		usage := m.taskUsage(d.attempt, width)
		if ansi.StringWidth(state+"  "+usage) <= width {
			state += "  " + sty.Muted.Render(usage)
		}
	}
	return components.OverviewHeader(title, state, width)
}

func (m *Model) taskLabel(info controlruntime.SubagentSummary) string {
	return text.TruncateByRune(info.ID, 8) + " · " + Name(m.language, info)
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
			if attempt.Status != "running" && !protocol.TaskAwaitingInteraction(attempt.Status) {
				return ""
			}
			end = now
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
	parts = append(parts, m.taskUsage(attempt, width))
	if elapsed := m.taskAttemptElapsed(attempt, time.Now()); elapsed != "" {
		parts = append(parts, elapsed)
	}
	return strings.Join(parts, " · ")
}

func (m *Model) taskUsage(attempt *controlruntime.SubagentAttemptSummary, width int) string {
	var parts []string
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
	return strings.Join(parts, " · ")
}
