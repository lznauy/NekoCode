package commandpanel

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components"
	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"
)

// The command and clipboard keep the full report. Only the panel folds result
// lines that repeat the title and its checkmark.
func todoPanelRows(report string, width int) string {
	_, body, ok := strings.Cut(report, "\n")
	if !ok || width <= 0 {
		return report
	}
	lines := strings.Split(body, "\n")
	digits := 1
	for _, line := range lines {
		if strings.HasPrefix(line, "    ") {
			continue
		}
		_, row, _ := strings.Cut(line, " ")
		number, _, _ := strings.Cut(row, ". ")
		digits = max(digits, len(number))
	}
	sty := styles.DefaultStyles()
	var rows []string
	indent := strings.Repeat(" ", digits+4)
	appendRow := func(prefix, text string, style lipgloss.Style) {
		for part := range strings.SplitSeq(ansi.Wrap(text, max(2, width-len(indent)), ""), "\n") {
			rows = append(rows, prefix+style.Render(part))
			prefix = indent
		}
	}
	for i := 0; i < len(lines); {
		marker, row, _ := strings.Cut(lines[i], " ")
		number, title, _ := strings.Cut(row, ". ")
		style, markerStyle := sty.Base, sty.Muted
		switch marker {
		case "✓":
			style, markerStyle = sty.Muted, sty.Green
		case "▸":
			style, markerStyle = sty.Teal.Bold(true), sty.Teal.Bold(true)
		case "!":
			markerStyle = sty.Red
		case "–":
			style = sty.Muted
		}
		prefix := markerStyle.Render(marker) + " " + sty.Subtle.Render(strings.Repeat(" ", digits-len(number))+number+".") + " "
		appendRow(prefix, title, style)
		i++
		start := i
		for i < len(lines) && strings.HasPrefix(lines[i], "    ") {
			i++
		}
		if marker == "✓" && i == start+1 && repeatedTodoCompletion(title, strings.TrimSpace(lines[start])) {
			continue
		}
		for _, detail := range lines[start:i] {
			appendRow(indent, strings.TrimPrefix(detail, "    "), sty.Muted)
		}
	}
	return strings.Join(rows, "\n")
}

func repeatedTodoCompletion(title, result string) bool {
	title = strings.TrimSpace(title)
	result = strings.TrimRight(strings.TrimSpace(result), "。.")
	stem := strings.TrimSuffix(result, "已完成")
	if stem != result && strings.TrimSpace(stem) == title {
		return true
	}
	return result == title || strings.EqualFold(result, title+" completed")
}

func (p *Model) TodoView(background string, lang i18n.Language, termW, termH int) tea.View {
	available := termW
	if termW >= 40 {
		available -= 6
	}
	w := min(available, max(44, min(84, lipgloss.Width(p.Content)+4)))
	frame := lipgloss.NewStyle()
	if w >= 8 && termH >= 5 {
		frame = frame.Border(lipgloss.RoundedBorder()).BorderForeground(styles.DefaultStyles().Subtle.GetForeground())
		if w >= 32 {
			frame = frame.Padding(0, 1)
		}
	}
	inner := max(1, w-frame.GetHorizontalFrameSize())
	if p.Body.Width() != inner {
		offset := p.Body.YOffset()
		p.Body.SetWidth(inner)
		p.Body.SetContent(todoPanelRows(p.Content, inner))
		p.Body.SetYOffset(offset)
	}
	maxH := termH
	gap := "\n"
	if termH >= 12 {
		maxH -= 4
		gap = "\n\n"
	}
	chrome := frame.GetVerticalFrameSize() + 2*len(gap)
	rows := p.Body.TotalLineCount()
	height := max(1, min(maxH-chrome, rows))
	if p.Body.Height() != height {
		p.Body.SetHeight(height)
	}
	sty := styles.DefaultStyles()
	header := sty.Teal.Bold(true).Render(lang.Text("当前待办", "Checklist"))
	if summary, _, ok := strings.Cut(p.Content, "\n"); ok {
		header += "  " + sty.Base.Render(summary)
	}
	hint := lang.Text("Esc 返回 · c 复制", "Esc back · c copy")
	if rows > height {
		hint += lang.Text(" · ↑↓ 滚动", " · ↑↓ scroll")
	}
	content := ansi.Truncate(header, inner, "…") + gap + p.Body.View() + gap + sty.Muted.Render(ansi.Truncate(hint, inner, "…"))
	h := min(termH, height+chrome)
	popup := components.FillBackground(frame.Width(w).Render(content), w, h)
	canvas := lipgloss.NewCanvas(termW, termH)
	canvas.Compose(lipgloss.NewCompositor(lipgloss.NewLayer(background), lipgloss.NewLayer(popup).X((termW-w)/2).Y((termH-h)/2).Z(1)))
	v := tea.NewView(canvas.Render())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}
