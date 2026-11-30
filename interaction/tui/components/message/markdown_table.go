package message

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Style the actual table borders so literal box-drawing characters in cell
// text or code examples are never interpreted as column boundaries.
const (
	tableColumn = "\x1b[38;2;80;80;80m│\x1b[0m"
	tableCross  = "\x1b[38;2;80;80;80m┼\x1b[0m"
)

type descriptionTable struct {
	start, rule, end int
	header           string
	first, last      int
}

// Glamour expands every column to fill the terminal. In a two-column list
// keep only the padding its rendered cells need. Tables with matching headers
// share the label width when it fits, without disturbing narrow-screen wraps.
func compactDescriptionTables(rendered string) string {
	if !strings.Contains(rendered, tableCross) {
		return rendered
	}
	lines := strings.Split(rendered, "\n")
	var tables []descriptionTable
	widths := make(map[string]int)
	for i, line := range lines {
		if strings.Count(line, tableCross) != 1 || i == 0 {
			continue
		}
		t := descriptionTable{start: i, rule: i, end: i + 1}
		for t.start > 0 && strings.Count(lines[t.start-1], tableColumn) == 1 {
			t.start--
		}
		for t.end < len(lines) && strings.Count(lines[t.end], tableColumn) == 1 {
			t.end++
		}
		if t.start == i {
			continue
		}
		for j := t.start; j < t.end; j++ {
			if j == i {
				continue
			}
			left, right, _ := strings.Cut(lines[j], tableColumn)
			t.first = max(t.first, ansi.StringWidth(strings.TrimRight(ansi.Strip(left), " "))+1)
			t.last = max(t.last, ansi.StringWidth(strings.TrimRight(ansi.Strip(right), " "))+1)
			if j < i {
				t.header += strings.TrimSpace(ansi.Strip(left)) + "\t" + strings.TrimSpace(ansi.Strip(right)) + "\n"
			}
		}
		widths[t.header] = max(widths[t.header], t.first)
		tables = append(tables, t)
	}
	for _, t := range tables {
		ruleLeft, ruleRight, _ := strings.Cut(lines[t.rule], tableCross)
		first := min(widths[t.header], ansi.StringWidth(ruleLeft))
		last := min(t.last, ansi.StringWidth(strings.TrimRight(ruleRight, " ")))
		for j := t.start; j < t.end; j++ {
			if j == t.rule {
				lines[j] = ansi.Truncate(ruleLeft, first, "") + tableCross + ansi.Truncate(ruleRight, last, "")
				continue
			}
			left, right, _ := strings.Cut(lines[j], tableColumn)
			lines[j] = ansi.Truncate(left, first, "") + tableColumn + right
		}
	}
	return strings.Join(lines, "\n")
}
