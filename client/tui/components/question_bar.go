package components

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"
	controlruntime "nekocode/runtime"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type QuestionBar struct {
	Language   i18n.Language
	req        *controlruntime.QuestionRequest
	sty        *styles.Styles
	activeQ    int
	activeOpt  int
	pageOffset int
	selected   map[int]map[int]bool
	custom     []string
	customPos  []int
	answers    [][]string
	respond    func(controlruntime.QuestionReply) bool
}

func NewQuestionBar(sty *styles.Styles) *QuestionBar {
	return &QuestionBar{sty: sty, selected: make(map[int]map[int]bool)}
}

func (q *QuestionBar) SetRequest(req *controlruntime.QuestionRequest, respond func(controlruntime.QuestionReply)) {
	q.SetRequestWithResult(req, func(reply controlruntime.QuestionReply) bool {
		if respond != nil {
			respond(reply)
		}
		return true
	})
}

// SetRequestWithResult keeps the draft available if delivery fails.
func (q *QuestionBar) SetRequestWithResult(req *controlruntime.QuestionRequest, respond func(controlruntime.QuestionReply) bool) {
	q.req = req
	q.activeQ = 0
	q.activeOpt = 0
	q.pageOffset = 0
	q.selected = make(map[int]map[int]bool)
	q.answers = make([][]string, len(req.Questions))
	q.custom = make([]string, len(req.Questions))
	q.customPos = make([]int, len(req.Questions))
	q.respond = respond
}

func (q *QuestionBar) Clear() {
	q.req = nil
	q.respond = nil
}

func (q *QuestionBar) activeOptions() (controlruntime.QuestionItem, int) {
	if q.req == nil || q.activeQ >= len(q.req.Questions) {
		return controlruntime.QuestionItem{}, 0
	}
	item := q.req.Questions[q.activeQ]
	n := len(item.Options)
	if item.Custom {
		n++
	}
	return item, n
}

func (q *QuestionBar) Move(delta int) {
	q.pageOffset = 0
	_, n := q.activeOptions()
	if n == 0 {
		return
	}
	q.activeOpt = ((q.activeOpt+delta)%n + n) % n
}

func (q *QuestionBar) Toggle() {
	q.pageOffset = 0
	item, n := q.activeOptions()
	if n == 0 {
		return
	}
	if !item.Multiple {
		q.selected[q.activeQ] = map[int]bool{q.activeOpt: true}
		return
	}
	if q.selected[q.activeQ] == nil {
		q.selected[q.activeQ] = make(map[int]bool)
	}
	q.selected[q.activeQ][q.activeOpt] = !q.selected[q.activeQ][q.activeOpt]
}

func (q *QuestionBar) Type(text string) {
	q.pageOffset = 0
	if !q.CustomActive() {
		return
	}
	i := q.activeQ
	rs := []rune(q.custom[i])
	pos := min(q.customPos[i], len(rs))
	q.custom[i] = string(rs[:pos]) + text + string(rs[pos:])
	q.customPos[i] = pos + utf8.RuneCountInString(text)
}

func (q *QuestionBar) Backspace()     { q.deleteCustom(true) }
func (q *QuestionBar) DeleteForward() { q.deleteCustom(false) }

func (q *QuestionBar) deleteCustom(backward bool) {
	q.pageOffset = 0
	if !q.CustomActive() {
		return
	}
	i := q.activeQ
	probe := q.customPos[i]
	if backward {
		probe--
	}
	start, end := graphemeRange(q.custom[i], probe)
	if start == end {
		return
	}
	rs := []rune(q.custom[i])
	q.custom[i] = string(rs[:start]) + string(rs[end:])
	q.customPos[i] = start
}

func (q *QuestionBar) MoveCustomCursor(delta int) {
	q.pageOffset = 0
	if !q.CustomActive() {
		return
	}
	i := q.activeQ
	target := q.customPos[i] + delta
	if delta < 0 {
		q.customPos[i], _ = graphemeRange(q.custom[i], target)
	} else if delta > 0 {
		_, q.customPos[i] = graphemeRange(q.custom[i], target-1)
	}
}

func (q *QuestionBar) CustomCursorHome() {
	q.pageOffset = 0
	if !q.CustomActive() {
		return
	}
	q.customPos[q.activeQ] = 0
}

func (q *QuestionBar) CustomCursorEnd() {
	q.pageOffset = 0
	if !q.CustomActive() {
		return
	}
	q.customPos[q.activeQ] = utf8.RuneCountInString(q.custom[q.activeQ])
}

func (q *QuestionBar) CustomActive() bool {
	if q.req == nil || len(q.req.Questions) == 0 {
		return false
	}
	item := q.req.Questions[q.activeQ]
	return item.Custom && q.activeOpt == len(item.Options)
}

// Submit confirms only the displayed question. It returns true once all
// questions have explicit answers and the reply has been delivered.
func (q *QuestionBar) Submit() bool {
	if q.req == nil || len(q.req.Questions) == 0 {
		return false
	}
	item := q.req.Questions[q.activeQ]
	var answer []string
	if !item.Multiple && q.CustomActive() {
		if text := strings.TrimSpace(q.custom[q.activeQ]); text != "" {
			answer = append(answer, text)
		}
	} else {
		selected := q.selected[q.activeQ]
		if len(selected) == 0 && q.activeOpt < len(item.Options) {
			selected = map[int]bool{q.activeOpt: true}
		}
		// Preserve option order rather than map iteration order.
		for i, option := range item.Options {
			if selected[i] {
				answer = append(answer, option.Label)
			}
		}
		if item.Multiple && item.Custom {
			if text := strings.TrimSpace(q.custom[q.activeQ]); text != "" && !slices.Contains(answer, text) {
				answer = append(answer, text)
			}
		}
	}
	if len(answer) == 0 {
		return false
	}
	q.answers[q.activeQ] = answer
	if q.activeQ+1 < len(q.req.Questions) {
		q.activeQ++
		q.activeOpt = 0
		q.pageOffset = 0
		return false
	}
	return q.deliver(controlruntime.QuestionReply{Answers: q.answers})
}

func (q *QuestionBar) Reject() bool {
	return q.deliver(controlruntime.QuestionReply{Rejected: true})
}

func (q *QuestionBar) deliver(reply controlruntime.QuestionReply) bool {
	req := q.req
	if req == nil || (q.respond != nil && !q.respond(reply)) {
		return false
	}
	if q.req == req {
		q.Clear()
	}
	return true
}

// Give up the outer margin on small screens before narrowing the question text.
func questionBarWidths(width int) (bar, content int) {
	bar = max(2, min(width, max(40, width-4)))
	return bar, min(bar, max(40, width-6))
}

// Keep one row for a page hint and three for the title, divider and border.
func (q *QuestionBar) pageSize(width, height int) (int, []string) {
	help := q.helpLines(width)
	if len(help) > height-6 {
		help = wrapText("↑↓  Enter  Esc", max(1, width-2))
	}
	return max(2, min(confirmMaxLines(height), height-4-len(help))), help
}

func (q *QuestionBar) Height(width, termHeight int) int {
	if q.req == nil || len(q.req.Questions) == 0 {
		return 0
	}
	barW, contentW := questionBarWidths(width)
	rows, help := q.pageSize(barW, termHeight)
	lines, _, _ := q.contentLines(contentW, rows)
	return len(lines) + 3 + len(help)
}

func (q *QuestionBar) View(width, termHeight int) string {
	text, _ := q.ViewWithCursor(width, termHeight)
	return text
}

// ViewWithCursor positions the caret in the exact content window being drawn.
func (q *QuestionBar) ViewWithCursor(width, termHeight int) (string, *tea.Cursor) {
	if q.req == nil || len(q.req.Questions) == 0 {
		return "", nil
	}
	barW, contentW := questionBarWidths(width)
	maxLines, helpLines := q.pageSize(barW, termHeight)

	topLeft, topRight, teeLeft, teeRight, bottomLeft, bottomRight := "╭", "╮", "├", "┤", "╰", "╯"
	if styles.Horizontal == "-" {
		topLeft, topRight, teeLeft, teeRight, bottomLeft, bottomRight = "+", "+", "+", "+", "+", "+"
	}
	title := q.sty.Primary.Bold(true).Render(q.Language.Text(" 提问", " Question"))
	prefix := q.Language.Text("╭─ 提问 ", "╭─ Question ")
	rightLen := max(0, barW-lipgloss.Width(prefix)-1)
	titleBar := q.sty.Border.Render(topLeft+styles.Horizontal) + title + " " + q.sty.Border.Render(strings.Repeat(styles.Horizontal, rightLen)+topRight)
	sep := q.sty.Border.Render(teeLeft + strings.Repeat(styles.Horizontal, barW-2) + teeRight)
	bottom := q.sty.Border.Render(bottomLeft + strings.Repeat(styles.Horizontal, barW-2) + bottomRight)

	lines, caret, _ := q.contentLines(contentW, maxLines)

	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", ansi.Truncate(titleBar, barW, ""))
	for _, line := range lines {
		fmt.Fprintf(&b, "%s%s\n", ansi.Truncate(line, barW, ""), strings.Repeat(" ", max(0, barW-lipgloss.Width(line))))
	}
	fmt.Fprintf(&b, "%s\n", sep)
	for _, line := range helpLines {
		help := ansi.Truncate("  "+line, barW, "")
		fmt.Fprintln(&b, q.sty.Muted.Render(help)+strings.Repeat(" ", barW-lipgloss.Width(help)))
	}
	b.WriteString(bottom)
	return b.String(), caret
}

func (q *QuestionBar) helpLines(width int) []string {
	enter := q.Language.Text("回答", "answer")
	if q.activeQ+1 < len(q.req.Questions) {
		enter = q.Language.Text("下一题", "next question")
	}
	item := q.req.Questions[q.activeQ]
	var actions []string
	if len(item.Options) > 1 || (len(item.Options) > 0 && item.Custom) {
		actions = append(actions, q.Language.Text("[↑/↓] 移动", "[↑/↓] option"))
	}
	if q.CustomActive() {
		actions = append(actions, q.Language.Text("[←/→] 光标", "[←/→] cursor"))
	} else if len(item.Options) > 0 {
		actions = append(actions, q.Language.Text("[空格] 选择", "[space] select"))
	}
	actions = append(actions, q.Language.Text("[Enter] ", "[enter] ")+enter,
		q.Language.Text("[Esc] 关闭", "[esc] dismiss"))
	lines := []string{}
	line := ""
	for _, action := range actions {
		if line != "" && lipgloss.Width(line+"  "+action) > width-2 {
			lines = append(lines, wrapText(line, max(1, width-2))...)
			line = ""
		}
		if line != "" {
			line += "  "
		}
		line += action
	}
	return append(lines, wrapText(line, max(1, width-2))...)
}

func (q *QuestionBar) contentLines(contentW, maxLines int) ([]string, *tea.Cursor, int) {
	item := q.req.Questions[q.activeQ]
	header := strings.TrimSpace(item.Header)
	if header == "" {
		header = fmt.Sprintf(q.Language.Text("问题 %d/%d", "Question %d/%d"), q.activeQ+1, len(q.req.Questions))
	} else if len(q.req.Questions) > 1 {
		header = fmt.Sprintf("%s (%d/%d)", header, q.activeQ+1, len(q.req.Questions))
	}
	var lines []string
	for _, line := range wrapText(header, max(1, contentW-2)) {
		lines = append(lines, q.sty.Primary.Bold(true).Render("  "+line))
	}
	for _, line := range wrapText(item.Question, max(1, contentW-2)) {
		lines = append(lines, q.sty.Base.Render("  "+line))
	}
	focusRow := 0
	for i, opt := range item.Options {
		mark := "( )"
		if item.Multiple {
			mark = "[ ]"
		}
		if q.selected[q.activeQ][i] {
			mark = "(*)"
			if item.Multiple {
				mark = "[x]"
			}
			mark = q.sty.Green.Render(mark)
		}
		pointer := " "
		labelStyle := q.sty.Base
		if i == q.activeOpt {
			focusRow = len(lines)
			pointer = q.sty.Primary.Render("›")
			labelStyle = q.sty.Primary.Bold(true)
		}
		prefix := "  " + pointer + " " + mark + " "
		indent := strings.Repeat(" ", lipgloss.Width(prefix))
		textWidth := max(1, contentW-len(indent))
		for _, line := range wrapText(opt.Label, textWidth) {
			lines = append(lines, prefix+labelStyle.Render(line))
			prefix = indent
		}
		for _, line := range wrapText(opt.Description, textWidth) {
			lines = append(lines, prefix+q.sty.Muted.Render(line))
			prefix = indent
		}
	}
	var caret *tea.Cursor
	if item.Custom {
		active := q.CustomActive()
		prefix := q.customRowPrefix(active)
		if lipgloss.Width(prefix) >= contentW {
			prefix = "  "
			if active {
				prefix = "› "
			}
		}
		prefixW := lipgloss.Width(prefix)
		if active {
			prefix = q.sty.Primary.Bold(true).Render(prefix)
		}
		text := q.custom[q.activeQ]
		if text == "" {
			if active {
				caret = tea.NewCursor(prefixW, len(lines))
			}
			lines = append(lines, prefix+q.sty.Muted.Render(q.Language.Text("输入自定义回答", "type custom answer")))
		} else {
			layout := layoutInput(text, max(1, contentW-prefixW), q.customPos[q.activeQ])
			if active {
				caret = tea.NewCursor(prefixW+layout.column, len(lines)+layout.row)
			}
			indent := strings.Repeat(" ", prefixW)
			for n, row := range layout.rows {
				if row.text == "" && (!active || n != layout.row) {
					continue
				}
				lines = append(lines, prefix+q.sty.Base.Render(row.text))
				prefix = indent
			}
		}
	}
	if caret != nil {
		focusRow = caret.Y
	}
	offset := 0
	if len(lines) > maxLines+1 {
		// Reserve a row on each clipped edge and keep context around the focus.
		start := 0
		if focusRow >= maxLines {
			start = min(focusRow-min(maxLines/2, maxLines-2), len(lines)-maxLines)
		}
		autoStart := start
		start = min(max(0, autoStart+q.pageOffset), len(lines)-maxLines)
		offset = start - autoStart
		visible := maxLines
		if start > 0 && start+visible < len(lines) {
			visible--
		}
		window := lines[start : start+visible]

		if caret != nil && (caret.Y < start || caret.Y >= start+visible) {
			caret = nil
		}
		if start > 0 {
			window = append([]string{q.sty.Muted.Render(q.Language.Text("  PgUp 上翻", "  PgUp more above"))}, window...)
			if caret != nil {
				caret.Y += 1 - start
			}
		}
		if start+visible < len(lines) {
			window = append(window, q.sty.Muted.Render(q.Language.Text("  PgDn 下翻", "  PgDn more below")))
		}
		lines = window
	}
	if caret != nil {
		caret.Y++ // Title row.
	}
	return lines, caret, offset
}

// Scroll lets the reader inspect overflow without changing the active answer.
func (q *QuestionBar) Scroll(direction, width, termHeight int) {
	if q.req == nil || len(q.req.Questions) == 0 {
		return
	}
	barW, contentW := questionBarWidths(width)
	rows, _ := q.pageSize(barW, termHeight)
	q.pageOffset += direction * max(1, rows-2)
	_, _, q.pageOffset = q.contentLines(contentW, rows)
}

func (q *QuestionBar) customRowPrefix(active bool) string {
	cursor := " "
	if active {
		cursor = "›"
	}
	return fmt.Sprintf(q.Language.Text("  %s (自定义) ", "  %s (custom) "), cursor)
}

// Cursor returns the terminal cursor position within the bar's View when the
// custom input row is active, or nil otherwise. The cursor sits at the custom
// input's editing position so typed text is inserted where the user sees it.
func (q *QuestionBar) Cursor(width, termHeight int) *tea.Cursor {
	if !q.CustomActive() {
		return nil
	}
	barW, contentW := questionBarWidths(width)
	rows, _ := q.pageSize(barW, termHeight)
	_, caret, _ := q.contentLines(contentW, rows)
	return caret
}
