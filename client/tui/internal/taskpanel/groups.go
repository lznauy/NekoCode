package taskpanel

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components"
	"nekocode/client/tui/styles"
	"nekocode/internal/text"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func (m *Model) taskAttemptsView(width, height int) string {
	d := m.overlay.detail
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
		line := fmt.Sprintf(m.language.Text("%s%s 第 %d 轮 · %-12s", "%s%s Attempt %d · %-12s"), prefix, current, attempt.Seq, Status(m.language, attempt.Status))
		if elapsed := m.taskAttemptElapsed(&attempt, time.Now()); elapsed != "" {
			line += " · " + elapsed
		}
		line += " · " + summary
		lines = append(lines, RenderRow(line, Status(m.language, attempt.Status), attempt.Status, width, i == selected))
	}
	if hint != "" {
		lines = append(lines, hint)
	}
	return strings.Join(lines, "\n")
}

func (m *Model) reportedChecks(e protocol.ReportedEvidence, separator string) string {
	tr := m.language.Text
	line := fmt.Sprintf(tr("检查通过 %d/%d", "Checks passed %d/%d"), e.Passed, e.Checks())
	if e.Checks() == 0 {
		line = tr("检查详情见任务报告", "See task reports for check details")
	}
	for _, metric := range []struct {
		label string
		count int
	}{
		{tr("失败", "failed"), e.Failed},
		{tr("受阻", "blocked"), e.Blocked},
		{tr("未运行", "not run"), e.NotRun},
		{tr("未知", "unknown"), e.Unknown},
		{tr("验证缺口", "gaps"), e.Gaps},
		{tr("风险", "risks"), e.Risks},
		{tr("未完成项", "unfinished"), e.Unfinished},
	} {
		if metric.count > 0 {
			line += separator + fmt.Sprintf("%s %d", metric.label, metric.count)
		}
	}
	return line
}

func (s *overlayState) groupReview() *protocol.GroupReview {
	g := s.listPage.GroupReview
	if s.groupID == "" || s.listError != "" || g == nil || g.GroupID != s.groupID {
		return nil
	}
	return g
}

func (m *Model) groupReviewText(g *protocol.GroupReview) string {
	tr := m.language.Text
	lines := []string{fmt.Sprintf(tr("整组 %d 个任务", "Group of %d tasks"), g.Tasks)}
	add := func(label string, n int) {
		if n > 0 {
			lines = append(lines, fmt.Sprintf("%s %d", label, n))
		}
	}
	add(tr("进行中", "Active"), g.Active)
	add(tr("未成功", "Incomplete"), g.Incomplete)
	add(tr("验收中或待验收", "Pending or in review"), g.PendingDelivery)
	add(tr("投递失败", "Failed delivery"), g.FailedDelivery)
	lines = append(lines, "", tr("执行者报告", "Worker reports"))
	lines = append(lines, m.reportedChecks(g.ReportedEvidence, "\n"))
	add(tr("未单列检查项的任务", "Tasks without separate check entries"), g.WithoutChecks)
	add(tr("文件条目", "File entries"), g.Files)
	add(tr("隔离任务", "Isolated tasks"), g.IsolatedFileTasks)
	if g.IsolatedFileTasks > 0 {
		lines = append(lines, tr("报告文件不代表改动已合入主工作区。", "Reported files do not establish integration in the main workspace."))
	}
	lines = append(lines, "", tr("任务组 ID  ", "Group ID  ")+components.SingleLine(g.GroupID))
	return strings.Join(lines, "\n")
}

func (m *Model) groupScope(s *overlayState) string {
	if s.parentTitle != "" {
		return s.parentTitle
	}
	for _, item := range s.listPage.Items {
		if item.GroupID == s.groupID && item.SessionID == s.sessionID {
			if title := components.SingleLine(item.GroupTitle); title != "" {
				return title
			}
		}
	}
	if m.GroupTitle != nil {
		if title := m.GroupTitle(s.sessionID, s.groupID); title != "" {
			return title
		}
	}
	return m.language.Text("当前任务组", "Current group")
}

// Keep titles and statuses in separate columns. The title may contain
// the status text itself, so don't search for a substring to color it.
func (m *Model) groupTaskRows(items []controlruntime.SubagentSummary, selected, width int, headings bool) string {
	if len(items) == 0 {
		return ""
	}
	// Keep status close to the title even on an ultrawide terminal.
	statusWidth, longest, progressWidth := 0, 32, 0
	names := make([]string, len(items))
	counts := make(map[string]int, len(items))
	for i, item := range items {
		statusWidth = max(statusWidth, ansi.StringWidth(BoardStatus(m.language, item)))
		names[i] = components.SingleLine(Name(m.language, item))
		if item.GroupSize > 0 {
			if demand := components.SingleLine(item.GroupTitle); demand != "" {
				names[i] = demand
			} else if item.GroupSize > 1 {
				names[i] += m.language.Text(" 等", " and others")
			}
		}
		if item.Title == "" && item.GroupSize == 0 && item.ID != "" {
			names[i] = text.TruncateByRune(item.ID, 8) + " · " + names[i]
		}
		if item.GroupSize > 1 {
			progressWidth = max(progressWidth, len(fmt.Sprintf("%d/%d", item.GroupDone, item.GroupSize)))
		}
		counts[names[i]]++
		longest = max(longest, ansi.StringWidth(names[i]))
	}
	tr := m.language.Text
	if headings {
		statusWidth = max(statusWidth, ansi.StringWidth(tr("状态", "Status")))
		if progressWidth > 0 {
			progressWidth = max(progressWidth, ansi.StringWidth(tr("进度", "Done")))
		}
	}
	statusWidth = min(statusWidth, width/2)
	available := width - statusWidth - 4
	if progressWidth > 0 && available-progressWidth >= 10 {
		available -= progressWidth + 2
	} else {
		progressWidth = 0
	}
	nameWidth := max(0, min(longest, available))
	rows := make([]string, 0, len(items))
	if headings {
		label := tr("任务名称", "Task")
		if m.overlay != nil && m.overlay.groupID != "" {
			label = tr("子任务", "Subtask")
		}
		heading := "  " + label + strings.Repeat(" ", max(0, nameWidth-ansi.StringWidth(label)))
		if progressWidth > 0 {
			progressLabel := tr("进度", "Done")
			heading += "  " + progressLabel + strings.Repeat(" ", progressWidth-ansi.StringWidth(progressLabel))
		}
		rows = append(rows, styles.MutedStyle.Render(heading+"  "+tr("状态", "Status")))
	}
	for i, item := range items {
		name := names[i]
		if counts[name] > 1 && nameWidth >= 16 {
			suffix := fmt.Sprintf(" (%d)", i+1)
			if item.GroupSize == 0 && item.ID != "" {
				suffix = " · " + ansi.Truncate(components.SingleLine(item.ID), 8, "")
			}
			name = ansi.Truncate(name, nameWidth-ansi.StringWidth(suffix), "…") + suffix
		}
		progress := ""
		if progressWidth > 0 {
			if item.GroupSize > 1 {
				progress = fmt.Sprintf("%d/%d", item.GroupDone, item.GroupSize)
			}
			progress = "  " + progress + strings.Repeat(" ", progressWidth-len(progress))
		}
		status := ansi.Truncate(BoardStatus(m.language, item), statusWidth, "…")
		base := lipgloss.NewStyle()
		state := BoardStatusStyle(item)
		marker := "  "
		if i == selected {
			bg := lipgloss.Color("#303a3a")
			base = base.Background(bg).Foreground(lipgloss.Color("#e0e0e0"))
			state = state.Background(bg)
			marker = base.Foreground(lipgloss.Color(styles.Primary)).Bold(true).Render("› ")
		}
		name = ansi.Truncate(name, nameWidth, "…")
		row := marker + base.Render(name+strings.Repeat(" ", nameWidth-ansi.StringWidth(name))+progress+"  ") + state.Render(status)
		if i == selected {
			row += base.Render(strings.Repeat(" ", max(0, width-ansi.StringWidth(row))))
		}
		rows = append(rows, row)
	}
	return strings.Join(rows, "\n")
}

func (m *Model) taskRowStatus(item controlruntime.SubagentSummary) string {
	switch item.Attention {
	case "repeated_issues":
		return m.language.Text("! 问题重复", "! Repeated issues")
	case "check_failed":
		return m.language.Text("× 检查失败", "× Check failed")
	case "delivery_failed":
		return m.language.Text("× 投递失败", "× Delivery failed")
	case "decision":
		return m.language.Text("? 待决策", "? Decision needed")
	case "blocked":
		if item.Status == "partial" {
			return m.language.Text("■ 执行受阻", "■ Worker blocked")
		}
	}
	return Status(m.language, item.Status)
}

func (m *Model) taskListHints(compact bool, selected int) string {
	s := m.overlay
	var item controlruntime.SubagentSummary
	if selected >= 0 {
		item = s.listPage.Items[selected]
	}
	footer := ""
	if len(s.listPage.Items) > 0 {
		footer = m.language.Text("Enter 详情 · ", "Enter view · ")
	}
	if s.groupReview() != nil {
		footer += m.language.Text("v 执行统计 · ", "v execution stats · ")
	}
	if compact && !s.allSessions {
		if canEdit(m.Runtime, item) {
			footer += m.language.Text("+ 追加指示 · ", "+ instruct · ")
		}
		if s.attentionOnly {
			footer += m.language.Text("f 退出筛选 · ", "f clear filter · ")
		}
		if len(s.listPage.Items) > 0 {
			footer += m.language.Text("↑↓ 选择 · ", "↑↓ select · ")
		}
		return footer + m.language.Text("/ 搜索 · ? 快捷键 · Esc 返回", "/ search · ? keys · Esc back")
	}
	if canEdit(m.Runtime, item) {
		footer += m.language.Text("+ 追加指示 · x 停止此任务 · ", "+ add instructions · x stop task · ")
	}
	if len(s.listPage.Items) > 0 {
		footer += m.language.Text("↑↓ 选择 · ", "↑↓ select · ")
	}
	if s.attentionOnly {
		footer += m.language.Text("f 退出筛选 · ", "f clear filter · ")
	} else {
		footer += m.language.Text("f 异常和待处理 · ", "f issues · ")
	}
	if s.groupID != "" {
		footer += m.language.Text("g 查看全部任务 · ", "g all tasks · ")
	} else if !s.allSessions && item.GroupID != "" {
		footer += m.language.Text("g 任务组 · ", "g group · ")
	}
	footer += m.language.Text("a 范围 · ", "a scope · ")
	if _, ok := m.Runtime.(taskDeleter); ok && item.ID != "" {
		footer += m.language.Text("d 删除 · ", "d delete · ")
	}
	if _, ok := m.Runtime.(DemandController); ok {
		footer += m.language.Text("i 请求队列 · ", "i requests · ")
	}
	footer += m.language.Text("/ 搜索 · Esc 关闭", "/ search · Esc close")

	return footer
}

// Only count workers when every request is on this page.
func (m *Model) requestSummary(s *overlayState, scope string) string {
	status := fmt.Sprintf(m.language.Text("%s  ·  %d 个任务", "%s  ·  Tasks: %d"), scope, s.listPage.Total)
	if s.listPage.Total != len(s.listPage.Items) || s.listPage.Total == 0 {
		return status
	}
	total := 0
	for _, item := range s.listPage.Items {
		if item.GroupSize == 0 {
			return status
		}
		total += item.GroupSize
	}
	return fmt.Sprintf(m.language.Text("%s · %d 项需求 · %d 个子任务", "%s · Requests: %d · Subtasks: %d"), scope, len(s.listPage.Items), total)
}

func (m *Model) groupProgress(s *overlayState, g *protocol.GroupReview, width int) string {
	done := max(0, g.Tasks-g.Incomplete-g.Active)
	progress := fmt.Sprintf(m.language.Text(" · 执行完成 %d/%d", " · Completed %d/%d"), done, g.Tasks)
	if g.Tasks == len(s.listPage.Items) && width >= 56 {
		var start, end time.Time
		for _, item := range s.listPage.Items {
			if start.IsZero() || item.CreatedAt.Before(start) {
				start = item.CreatedAt
			}
			if item.UpdatedAt.After(end) {
				end = item.UpdatedAt
			}
		}
		if g.Active > 0 {
			end = time.Now()
		}
		if !start.IsZero() && end.After(start) {
			progress += " · " + end.Sub(start).Round(time.Second).String()
		}
	}
	return ansi.Truncate(m.groupScope(s), max(8, width-ansi.StringWidth(progress)), "…") + progress
}
