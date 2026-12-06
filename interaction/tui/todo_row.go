package tui

import (
	"regexp"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/interaction/tui/styles"
	controlruntime "nekocode/runtime"
)

// Old plans sometimes put the sudo prompt and recovery command in the title,
// then repeat the same prompt in the structured blocker. Keep the command.
var sudoPasswordRequirement = regexp.MustCompile(`(?i)(?:需(?:要)?\s*sudo\s*密码|sudo\s*(?:需(?:要)?|要求(?:输入)?)\s*密码|\bsudo\s+(?:requires?\s+(?:a\s+)?password|password\s+(?:is\s+)?required)\b|\b(?:needs?|requires?)\s+(?:a\s+)?sudo\s+password\b)`)

func todoRowText(item controlruntime.TodoItem) string {
	title, reason := strings.TrimSpace(item.Content), strings.TrimSpace(item.Reason)
	if reason == "" || title == reason {
		return title
	}
	// Only a trailing annotation can stand in for the separate reason. A
	// qualifier such as "(staging)" remains part of the task title.
	open := strings.LastIndexAny(title, "(（")
	if open > 0 && (strings.HasSuffix(title, ")") || strings.HasSuffix(title, "）")) {
		note := strings.Trim(title[open:], "()（） ")
		if note == reason {
			return title
		}
		if item.Status == "blocked" && sudoPasswordRequirement.MatchString(note) {
			clauses := strings.FieldsFunc(reason, func(r rune) bool { return strings.ContainsRune("，；;。\n", r) })
			if len(clauses) > 0 && passwordPromptClause(clauses[0]) {
				// Preserve additional failures. Only omit terminal handoff details
				// when the title itself already tells the user to run interactively.
				handoff := strings.Contains(note, "交互") || strings.Contains(strings.ToLower(note), "terminal")
				var extra []string
				for _, clause := range clauses[1:] {
					clause = strings.TrimSpace(clause)
					if strings.Contains(note, clause) || handoff && terminalHandoff(clause) {
						continue
					}
					extra = append(extra, clause)
				}
				if len(extra) == 0 {
					return title
				}
				return title + " — " + strings.Join(extra, "; ")
			}
		}
	}
	return title + "（" + reason + "）"
}

// Only collapse a standalone password prompt. If the sentence continues with
// another error, keep the full reason rather than guessing where it ends.
func passwordPromptClause(clause string) bool {
	match := sudoPasswordRequirement.FindStringIndex(clause)
	if match == nil {
		return false
	}
	switch strings.ToLower(strings.Trim(clause[match[1]:], " .。")) {
	case "", "in this terminal", "in a terminal":
		return true
	}
	return false
}

func terminalHandoff(clause string) bool {
	switch strings.ToLower(strings.Trim(clause, " .。")) {
	case "非交互会话无 tty 无法输入", "无 tty", "no tty", "需用户在自己的终端执行", "run it in your terminal":
		return true
	}
	return false
}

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

func (m *Model) todoPopupView(background string) tea.View {
	p := m.panel
	termW, termH := m.taskTerminalSize()
	available := termW
	if termW >= 40 {
		available -= 6
	}
	w := min(available, max(44, min(84, lipgloss.Width(p.content)+4)))
	frame := lipgloss.NewStyle()
	if w >= 8 && termH >= 5 {
		frame = frame.Border(lipgloss.RoundedBorder()).BorderForeground(styles.DefaultStyles().Subtle.GetForeground())
		if w >= 32 {
			frame = frame.Padding(0, 1)
		}
	}
	inner := max(1, w-frame.GetHorizontalFrameSize())
	if p.body.Width() != inner {
		offset := p.body.YOffset()
		p.body.SetWidth(inner)
		p.body.SetContent(todoPanelRows(p.content, inner))
		p.body.SetYOffset(offset)
	}
	maxH := termH
	gap := "\n"
	if termH >= 12 {
		maxH -= 4
		gap = "\n\n"
	}
	chrome := frame.GetVerticalFrameSize() + 2*len(gap)
	rows := p.body.TotalLineCount()
	height := max(1, min(maxH-chrome, rows))
	if p.body.Height() != height {
		p.body.SetHeight(height)
	}
	sty := styles.DefaultStyles()
	header := sty.Teal.Bold(true).Render(m.language.Text("当前待办", "Checklist"))
	if summary, _, ok := strings.Cut(p.content, "\n"); ok {
		header += "  " + sty.Base.Render(summary)
	}
	hint := m.language.Text("Esc 返回 · c 复制", "Esc back · c copy")
	if rows > height {
		hint += m.language.Text(" · ↑↓ 滚动", " · ↑↓ scroll")
	}
	content := ansi.Truncate(header, inner, "…") + gap + p.body.View() + gap + sty.Muted.Render(ansi.Truncate(hint, inner, "…"))
	h := min(termH, height+chrome)
	popup := fillTaskBackground(frame.Width(w).Render(content), w, h)
	canvas := lipgloss.NewCanvas(termW, termH)
	canvas.Compose(lipgloss.NewCompositor(lipgloss.NewLayer(background), lipgloss.NewLayer(popup).X((termW-w)/2).Y((termH-h)/2).Z(1)))
	v := tea.NewView(canvas.Render())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}
