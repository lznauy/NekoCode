package taskpanel

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components"
	"nekocode/client/tui/components/processing"
	"nekocode/client/tui/styles"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

// The renderer and page keys share the same row budget. The header
// varies with terminal height, the task filter and shell tab support.
type taskListLayout struct {
	header               string
	inner, height, rows  int
	headings, canPreview bool
}

func (m *Model) taskListLayout(w, h int) taskListLayout {
	s := m.overlay
	var v taskListLayout
	v.inner, v.height = components.ContentSize(w, h)
	title, status := m.taskListStatus(v.inner)
	if _, ok := m.Runtime.(shellProcessReader); ok {
		v.header, v.height = m.taskTabHeader(false, status, w, h)
	} else {
		v.header = components.PanelHeading(v.inner, title, status)
	}
	v.rows = max(1, v.height)
	v.headings = s.compact() && v.inner >= 44 && v.rows >= 6
	if v.headings {
		v.rows--
	}
	v.canPreview = s.compact() && s.groupID != "" && v.rows >= 8
	return v
}

func (m *Model) taskListStatus(inner int) (title, status string) {
	s := m.overlay
	title = m.language.Text("任务", "Tasks")
	scope := m.language.Text("当前会话", "Current session")
	if s.allSessions {
		scope = m.language.Text("全部会话", "All sessions")
		title = m.language.Text("子任务 / 全部会话", "Subtasks / All sessions")
	}
	if s.groupID != "" {
		scope = ansi.Truncate(m.groupScope(s), max(8, inner/2), "…")
	}
	if s.attentionOnly {
		scope = m.language.Text("异常和待处理 · ", "Issues and requests · ") + scope
	}
	if s.listPage.Total > 0 || s.groupID != "" || s.attentionOnly {
		status = m.requestSummary(s, scope)
	} else if s.listLoading && !s.listLoaded {
		status = scope
	}
	if g := s.groupReview(); g != nil && !s.attentionOnly && s.query == "" && !s.searching {
		status = m.groupProgress(s, g, inner)
	}
	if s.query != "" || s.searching {
		if status != "" {
			status += " · "
		}
		status += m.language.Text("搜索：", "Search: ") + s.query
		if s.searching {
			status += "▏"
		}
	}
	if s.listError != "" {
		status = m.language.Text("读取失败：", "Could not load: ") + s.listError + m.language.Text(" · r 重试", " · r retry")
	}
	return title, status
}

func (m *Model) taskListView(w, h int) string {
	s := m.overlay
	v := m.taskListLayout(w, h)
	selected := s.selectedIndex()
	var footer string
	if s.searching {
		footer = m.language.Text("Enter 完成 · Backspace 删除字符 · Esc 结束搜索", "Enter done · Backspace erase · Esc end search")
	} else {
		footer = m.taskListHints(true, selected)
	}
	var body string
	if len(s.listPage.Items) == 0 {
		body = styles.MutedStyle.Render(m.emptyTaskList())
	} else {
		focus := max(0, selected)
		var preview string
		if v.canPreview {
			preview = m.taskListPreview(s.listPage.Items[focus])
			if preview != "" {
				v.rows -= 2
			}
		}
		start := max(0, focus-v.rows+1)
		end := min(len(s.listPage.Items), start+v.rows)
		if start > 0 && s.listPage.Items[0].AwaitingInteraction() && !s.listPage.Items[start].AwaitingInteraction() && !s.searching {
			footer = m.language.Text("Home 查看待处理任务 · ", "Home view pending decisions · ") + footer
		}
		if s.compact() {
			body = m.groupTaskRows(s.listPage.Items[start:end], focus-start, v.inner, v.headings)
			if preview != "" {
				body += "\n\n" + styles.MutedStyle.Render(ansi.Truncate(preview, v.inner, "…"))
			}
		} else {
			body = m.taskTableRows(s.listPage.Items[start:end], selected-start, v.inner)
		}
	}
	return components.RenderBody(w, h, v.height, v.header, body, components.FitHints(footer, v.inner))
}

func (m *Model) emptyTaskList() string {
	s := m.overlay
	tr := m.language.Text
	switch {
	case s.query != "" && s.listLoaded:
		return tr("没有匹配的子任务。", "No matching subtasks.")
	case s.attentionOnly && s.listLoaded:
		return tr("当前范围没有异常或待处理的任务。", "No tasks need attention in this scope.")
	case s.listLoading && !s.listLoaded:
		return tr("正在加载子任务…", "Loading subtasks…")
	case s.allSessions:
		return tr("还没有已保存的子任务。", "No saved subtasks yet.")
	default:
		return tr("当前会话还没有子任务。", "No subtasks in this session yet.")
	}
}

func (m *Model) taskListPreview(item controlruntime.SubagentSummary) string {
	switch {
	case item.Error != "":
		return m.language.Text("错误", "Error") + "  " + components.SingleLine(item.Error)
	case protocol.TaskActive(item.Status) && item.Phase != "":
		return m.language.Text("当前进展", "Activity") + "  " + components.SingleLine(processing.PhaseLabel(item.Phase, m.language))
	case !protocol.TaskActive(item.Status) && item.Result != "":
		return m.language.Text("结果", "Result") + "  " + components.SingleLine(item.Result)
	default:
		return ""
	}
}

func (m *Model) taskTableRows(items []controlruntime.SubagentSummary, selected, inner int) string {
	s := m.overlay
	statusWidth := 2
	if inner >= 45 {
		statusWidth = 12
		for _, item := range items {
			statusWidth = max(statusWidth, ansi.StringWidth(m.taskRowStatus(item)))
		}
		statusWidth = min(statusWidth, inner/3)
	}
	rows := make([]string, 0, len(items))
	for i, item := range items {
		prefix := "  "
		if i == selected {
			prefix = "› "
		}
		status := m.taskRowStatus(item)
		var label string
		if inner < 45 {
			status, _, _ = strings.Cut(status, " ")
			label = Name(m.language, item)
		} else {
			label = m.taskLabel(item)
		}
		if s.allSessions {
			label = "[" + item.SessionID + "] " + label
		}
		label = m.taskExecutionLabel(item.Background) + " · " + label
		line := prefix + lipgloss.NewStyle().Width(statusWidth).Render(ansi.Truncate(status, statusWidth, "…")) + "  " + label
		if reason := QueueReason(m.language, item.QueueReason); reason != "" && inner >= 45 {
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
		rows = append(rows, RenderRow(line, ansi.Truncate(status, statusWidth, "…"), item.Status, inner, i == selected))
	}
	return strings.Join(rows, "\n")
}

// Color just the status column. Render the text around it in the same row
// background so selecting a failed task retains both visual cues.
func RenderRow(line, label, status string, width int, selected bool) string {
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
	return renderedBefore + base.Foreground(statusColor(status)).Render(label) + base.Render(after)
}

func statusColor(status string) color.Color {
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
