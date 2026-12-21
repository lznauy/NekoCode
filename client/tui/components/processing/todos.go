package processing

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/styles"
	"nekocode/protocol"
)

// SetTodos accepts a plan snapshot or the literal receipt of a partial update.
// A receipt does not describe the state of all steps.
func (p *ProcessingItem) SetTodos(items []protocol.TodoItem, receipt string) {
	if slices.Equal(p.todos, items) && p.todoReceipt == receipt {
		return
	}
	p.todos, p.todoReceipt = slices.Clone(items), receipt
	p.cachedTodosW = -1
	p.invalidate()
}

func (p *ProcessingItem) liveTodoSection(w int) liveSection {
	tr := p.language.Text
	section := liveSection{title: tr("当前待办", "Current task"), short: tr("待办", "Task")}
	if len(p.todos) == 0 {
		line, _, _ := strings.Cut(p.todoReceipt, "\n")
		if text := strings.TrimSpace(ansi.Strip(line)); text != "" {
			section.rows = []string{p.sty.Muted.Render(ansi.Truncate(text, w, "…"))}
		}
		return section
	}
	done := protocol.CountCompleted(p.todos)
	count, complete := p.todoProgress()
	bar := ""
	if w >= 32 {
		bar = " " + styles.ProgressBar(done, len(p.todos), 6, p.animFrame, p.sty)
	}
	row := p.sty.Base.Bold(true).Render(count) + bar
	if complete {
		row = p.sty.Green.Render("✓ "+count) + bar
	} else if item, ok := currentTodo(p.todos); ok {
		if w < 24 {
			section.short, section.title = "", ""
		}
		title, _, _ := strings.Cut(todoRowText(item), "\n")
		title = strings.Join(strings.Fields(ansi.Strip(title)), " ")
		style := p.todoStyle(item)
		if item.Status == "in_progress" {
			style = style.Bold(true)
		}
		row += " " + style.Render(item.StatusIcon()+" "+title)
	}
	section.rows = []string{ansi.Truncate(row, w, "…")}
	return section
}

func currentTodo(items []protocol.TodoItem) (protocol.TodoItem, bool) {
	for _, status := range [...]string{"blocked", "in_progress", "pending"} {
		for _, item := range items {
			if item.Status == status {
				return item, true
			}
		}
	}
	return protocol.TodoItem{}, false
}

func (p *ProcessingItem) todoProgress() (string, bool) {
	done := protocol.CountCompleted(p.todos)
	return fmt.Sprintf("%d/%d", done, len(p.todos)), done == len(p.todos)
}

func (p *ProcessingItem) todoStyle(item protocol.TodoItem) lipgloss.Style {
	switch item.Status {
	case "blocked":
		return p.sty.Red
	case "completed":
		return p.sty.Green
	case "in_progress":
		return p.sty.Teal
	default:
		return p.sty.Muted
	}
}

func (p *ProcessingItem) renderTodos(w int, compact bool) string {
	if len(p.todos) == 0 && p.todoReceipt == "" {
		return ""
	}
	if p.cachedTodosW != w {
		p.cachedTodosW = w
		p.cachedTodos, p.cachedCompactTodos = "", ""
	}
	cache := &p.cachedTodos
	if compact {
		cache = &p.cachedCompactTodos
	}
	if *cache != "" {
		return *cache
	}
	var sb strings.Builder
	label := p.language.Text("待办", "Tasks")
	sb.WriteString(p.sectionRule(label, w, p.sty.Yellow))
	write := func(prefix, text string, style lipgloss.Style) {
		indent := strings.Repeat(" ", ansi.StringWidth(prefix))
		if compact {
			text = strings.ReplaceAll(text, "\n", " ")
		} else {
			text = ansi.Wrap(text, max(1, w-len(indent)), "")
		}
		for part := range strings.SplitSeq(text, "\n") {
			sb.WriteByte('\n')
			sb.WriteString(prefix)
			sb.WriteString(style.Render(part))
			prefix = indent
		}
	}
	if len(p.todos) == 0 {
		write("  ", p.todoReceipt, p.sty.Muted)
	} else if count, complete := p.todoProgress(); complete {
		write("  ", "✓ "+count, p.sty.Green)
	} else {
		write("  ", label+" "+count, p.sty.Muted)
		for _, item := range p.todos {
			style := p.todoStyle(item)
			marker := style
			if item.Status == "blocked" {
				marker = marker.Bold(true)
			}
			write("  "+marker.Render(item.StatusIcon())+" ", todoRowText(item), style)
		}
	}
	sb.WriteByte('\n')
	*cache = sb.String()
	return *cache
}

// Old plans sometimes put the sudo prompt and recovery command in the title,
// then repeat the same prompt in the structured blocker. Keep the command.
var sudoPasswordRequirement = regexp.MustCompile(`(?i)(?:需(?:要)?\s*sudo\s*密码|sudo\s*(?:需(?:要)?|要求(?:输入)?)\s*密码|\bsudo\s+(?:requires?\s+(?:a\s+)?password|password\s+(?:is\s+)?required)\b|\b(?:needs?|requires?)\s+(?:a\s+)?sudo\s+password\b)`)

func todoRowText(item protocol.TodoItem) string {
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
