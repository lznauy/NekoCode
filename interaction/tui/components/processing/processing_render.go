// processing_render.go — Render 编排器 + 6 个 section 渲染方法。
package processing

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"nekocode/interaction"
	"nekocode/interaction/tui/components/block"
	"nekocode/interaction/tui/styles"
	"nekocode/protocol"
	"nekocode/util/i18n"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func (p *ProcessingItem) Render(width int) string { return p.render(width, 0) }

// RenderWithin uses the same sections, frame and caches as Render, compressing
// section bodies only when the available viewport cannot fit the full card.
func (p *ProcessingItem) RenderWithin(width, height int) string {
	if height <= 0 {
		return ""
	}
	return p.render(width, height)
}

func (p *ProcessingItem) render(width, maxHeight int) string {
	if maxHeight > 0 && p.cachedConstrained != "" && p.cachedConstrainedW == width && p.cachedConstrainedH == maxHeight {
		return p.cachedConstrained
	}
	contentW := max(1, styles.MessageWidth(width)-4)
	if p.historyAvailable {
		if p.cachedRenderW == width && maxHeight == 0 {
			return p.cachedRender
		}
		view := p.renderLiveCard(width, maxHeight)
		if maxHeight == 0 {
			p.cachedRenderW, p.cachedRender = width, view
			p.cachedHeight = strings.Count(view, "\n") + 1
		}
		return view
	}
	if p.cachedRenderW != width || p.cachedRender == "" {
		sections := p.renderSections(contentW, false)
		p.cachedRender = renderCard(width, strings.Join(sections, "\n\n"))
		p.cachedRenderW = width
		p.cachedHeight = strings.Count(p.cachedRender, "\n") + 1
	}
	if maxHeight <= 0 || p.cachedHeight <= maxHeight {
		return p.cachedRender
	}
	if maxHeight < 4 {
		return ansi.Truncate(p.renderHeader(max(1, width)), max(1, width), "…")
	}
	sections := p.renderSections(contentW, true)
	middle := sections[1 : len(sections)-1]
	budget := maxHeight - 4 // frame, summary and status
	if len(middle) > budget {
		middle = middle[len(middle)-budget:]
	}
	lines := []string{sections[0]}
	for i, section := range middle {
		rows := budget / (len(middle) - i)
		budget -= rows
		var body []string
		for _, line := range strings.Split(section, "\n") {
			if strings.TrimSpace(ansi.Strip(line)) != "" {
				body = append(body, line)
			}
		}
		if len(body) == 0 {
			continue
		}
		if rows == 1 && len(body) > 1 {
			label := strings.Trim(ansi.Strip(body[0]), "─ ")
			lines = append(lines, ansi.Truncate(label+" · "+strings.TrimSpace(body[len(body)-1]), contentW, "…"))
			continue
		}
		lines = append(lines, body[0])
		start := max(1, len(body)-rows+1)
		lines = append(lines, body[start:]...)
	}
	lines = append(lines, sections[len(sections)-1])
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, contentW, "…")
	}
	card := renderCard(width, strings.Join(lines, "\n"))
	p.cachedConstrained, p.cachedConstrainedW, p.cachedConstrainedH = card, width, maxHeight
	return card
}

func (p *ProcessingItem) renderLiveCard(width, height int) string {
	if height > 0 && height < 3 {
		return p.renderHeader(max(1, width))
	}
	w := max(1, width-4)
	if p.liveRowsWidth != w || p.liveRowsHeight != height {
		p.liveRows = p.liveSummaryRows(w, height)
		p.liveRowsWidth, p.liveRowsHeight = w, height
	}
	lines := append([]string{p.renderHeader(w)}, p.liveRows...)
	return renderCard(width, strings.Join(lines, "\n"))
}

type liveSection struct {
	title   string
	short   string
	rows    []string
	visible int
	rule    bool
}

func (p *ProcessingItem) liveSummaryRows(w, height int) []string {
	tr := p.language.Text
	alert := liveSection{title: tr("上下文压缩", "Compaction")}
	verdict := liveSection{title: tr("权限提示", "Permission")}
	todo := liveSection{title: tr("当前待办", "Current task"), short: tr("待办", "Task")}
	tools := liveSection{title: tr("工具调用", "Tool calls"), short: tr("工具", "Tool")}
	changes := liveSection{title: tr("文件变更", "File changes")}
	preview := liveSection{title: tr("输出", "Output")}
	// The lifecycle summary already includes its localized label and shortcut.
	subtasks := liveSection{}
	add := func(section *liveSection, style lipgloss.Style, value string) {
		if line := strings.Join(strings.Fields(ansi.Strip(value)), " "); line != "" {
			section.rows = append(section.rows, style.Render(ansi.Truncate(line, w, "…")))
		}
	}
	header, _, multiline := strings.Cut(p.todos, "\n")
	progress, hasProgress := strings.CutPrefix(header, "Tasks ")
	var current, pending string
	taskStyle := p.sty.Teal.Bold(true)
	for line := range strings.SplitSeq(p.todos, "\n") {
		if strings.HasPrefix(line, "! ") {
			current, taskStyle = line, p.sty.Red
			break
		}
		if current == "" && strings.HasPrefix(line, "▸ ") {
			current = line
		}
		if pending == "" && strings.HasPrefix(line, "· ") {
			pending = line
		}
	}
	if current == "" {
		current, taskStyle = pending, p.sty.Muted
	}
	if hasProgress {
		if current != "" && w < 24 {
			// Leave narrow rows enough room for both the count and the task.
			todo.short, todo.title = "", ""
		}
		row := p.sty.Base.Bold(true).Render(progress)
		if current != "" {
			title := strings.Join(strings.Fields(ansi.Strip(current)), " ")
			row += " " + taskStyle.Render(title)
		}
		todo.rows = append(todo.rows, ansi.Truncate(row, w, "…"))
	} else if !multiline && strings.HasPrefix(header, "✓ ") {
		add(&todo, p.sty.Green, header)
	} else {
		add(&todo, taskStyle, current)
	}
	if len(p.compactions) > 0 {
		ev := p.compactions[len(p.compactions)-1].Event
		if ev.Error != "" {
			add(&alert, p.sty.Red, ev.Error)
		} else {
			add(&alert, p.sty.Yellow, ev.Warning)
		}
	}
	add(&subtasks, p.sty.Subtle, p.subagentSummary)
	calls, running := p.recentToolCalls()
	if len(calls) > 0 {
		add(&verdict, p.sty.Yellow, calls[len(calls)-1].JevNote)
	}
	if p.liveDiffWidth != w {
		p.liveDiffs = nil
		for i := len(p.blocks) - 1; i >= 0 && len(p.liveDiffs) < 2; i-- {
			file := block.LiveFileDiff(p.blocks[i], w, p.sty, p.language)
			if file.Path != "" && (len(p.liveDiffs) == 0 || file.Path != p.liveDiffs[0].Path) {
				p.liveDiffs = append(p.liveDiffs, file)
			}
		}
		p.liveDiffWidth = w
	}
	diffRows := 0
	for _, file := range p.liveDiffs {
		diffRows += 1 + len(file.Lines)
	}
	for line := range strings.SplitSeq(wrapTail(strings.TrimSpace(p.OutputText()), w, 2), "\n") {
		add(&preview, p.sty.Base, DisplayText(line))
	}
	thinking := ""
	if len(preview.rows) == 0 && running == nil {
		stream := strings.TrimSpace(p.ThinkingText())
		thinking = DisplayText(stream[strings.LastIndexByte(stream, '\n')+1:])
		if thinking != "" {
			preview.title = tr("思考", "Thinking")
			preview.rows = []string{thinking}
		}
	}

	// Reserve a content row for each nonempty section before spending space on
	// extra calls and dividers. Blockers, the current task and calls win on short screens.
	priority := [...]struct {
		*liveSection
		available int
	}{
		{&alert, len(alert.rows)}, {&todo, len(todo.rows)}, {&verdict, len(verdict.rows)},
		{&tools, len(calls)}, {&preview, len(preview.rows)}, {&changes, diffRows}, {&subtasks, len(subtasks.rows)},
	}
	budget := math.MaxInt
	if height > 0 {
		budget = height - 3
	}
	for _, section := range priority {
		if budget > 0 && section.available > 0 {
			section.visible = 1
			budget--
		}
	}
	// Give the latest diff room for a removed/added pair before expanding
	// tool history. An especially short card still keeps the file heading.
	if changes.visible > 0 && len(p.liveDiffs[0].Lines) > 0 {
		extra := min(2, len(p.liveDiffs[0].Lines), budget)
		changes.visible += extra
		budget -= extra
	}
	for _, section := range priority {
		extra := min(budget, section.available-section.visible)
		section.visible += extra
		budget -= extra
	}
	// A preview after a list needs a boundary even when it contains one line.
	separatePreview := preview.visible > 0 && (tools.visible > 1 || changes.visible > 1)
	if separatePreview && budget > 0 {
		preview.rule = true
		budget--
	}
	labelWidth := 0
	sectionsLeft := 0
	for _, section := range priority {
		if section.visible == 0 {
			continue
		}
		sectionsLeft++
		if section.rule {
			continue
		}
		if section.visible > 1 && budget > 0 {
			section.rule = true
			budget--
		} else if section.visible == 1 {
			labelWidth = max(labelWidth, ansi.StringWidth(section.inlineLabel()))
		}
	}
	labelWidth = min(labelWidth, w/3)
	if tools.visible > 0 {
		calls = calls[len(calls)-tools.visible:]
		if running != nil && len(calls) > 1 && !slices.Contains(calls, running) {
			calls[0] = running
		}
		tools.rows = p.liveToolRows(w, calls)
	}
	for _, file := range p.liveDiffs {
		changes.rows = append(changes.rows, file.Rows(changes.visible-len(changes.rows))...)
	}
	var rows []string
	for _, section := range []*liveSection{&alert, &verdict, &todo, &subtasks, &tools, &changes, &preview} {
		if section.visible == 0 {
			continue
		}
		// Spend spare rows on section boundaries, keeping the last one
		// (usually between tools and output) before adding space at the top.
		if budget >= sectionsLeft {
			rows = append(rows, "")
			budget--
		}
		sectionsLeft--
		body := section.rows[len(section.rows)-section.visible:]
		if section.rule {
			rows = append(rows, p.sectionRule(section.title, w, p.sty.Subtle))
		}
		inlinePreview := section == &preview && separatePreview && !section.rule
		if section.visible == 1 || inlinePreview {
			prefix := ""
			if inlinePreview && w >= ansi.StringWidth(section.title)+8 {
				prefix = p.sty.Subtle.Render("── " + section.title + "  ")
			} else if inlinePreview && w >= 4 {
				prefix = p.sty.Subtle.Render("─ ")
			} else if !section.rule && section.inlineLabel() != "" && labelWidth > 0 && w >= 12 {
				label := ansi.Truncate(section.inlineLabel(), labelWidth, "…")
				prefix = p.sty.Subtle.Render(label) + strings.Repeat(" ", labelWidth-ansi.StringWidth(label)+2)
			}
			available := w - ansi.StringWidth(prefix)
			line := body[0]
			if section == &preview && thinking != "" {
				line = p.sty.Muted.Render(thinkingPreview(thinking, available))
			}
			rows = append(rows, prefix+ansi.Truncate(line, available, "…"))
			body = body[1:]
		}
		rows = append(rows, body...)
	}
	return rows
}

func (s liveSection) inlineLabel() string {
	if s.short != "" {
		return s.short
	}
	return s.title
}

func (p *ProcessingItem) liveToolRows(w int, calls []*block.ContentBlock) []string {
	tr := p.language.Text
	var rows []string
	nameWidth := 0
	for _, call := range calls {
		nameWidth = max(nameWidth, ansi.StringWidth(call.ToolName))
	}
	nameWidth = min(nameWidth, max(4, w/3))
	for _, call := range calls {
		state, style := tr("执行中", "Running"), p.sty.Teal
		detail := call.ActivityBrief
		if detail == "" {
			detail = call.ToolArgs
		}
		if detail == "" {
			detail = interaction.ToolActivityBrief(call.ToolName, "", p.language)
		}
		if call.IsError {
			state, style = tr("失败", "Failed"), p.sty.Red
			if reason, _, _ := strings.Cut(strings.TrimSpace(call.Content), "\n"); reason != "" {
				detail = reason
			}
		} else if call.Done {
			state, style = tr("已完成", "Done"), p.sty.Green
		}
		name := ansi.Truncate(strings.Join(strings.Fields(ansi.Strip(call.ToolName)), " "), nameWidth, "…")
		stateCol := lipgloss.PlaceHorizontal(ansi.StringWidth(tr("执行中", "Running")), lipgloss.Left, state)
		nameCol := name + strings.Repeat(" ", max(0, nameWidth-ansi.StringWidth(name)))
		line := style.Render(stateCol) + "  " + p.sty.Base.Render(nameCol)
		if detail = strings.Join(strings.Fields(ansi.Strip(detail)), " "); detail != "" {
			line += "  " + p.sty.Muted.Render(detail)
		}
		rows = append(rows, ansi.Truncate(line, w, "…"))
	}
	return rows
}

// Return recent calls in start order and the newest still-running call.
func (p *ProcessingItem) recentToolCalls() ([]*block.ContentBlock, *block.ContentBlock) {
	var calls []*block.ContentBlock
	var running *block.ContentBlock
	for i := len(p.blocks) - 1; i >= 0; i-- {
		b := &p.blocks[i]
		if b.Type != block.BlockTool {
			continue
		}
		if len(calls) < maxActivity {
			calls = append(calls, b)
		}
		if running == nil && !b.Done {
			running = b
		}
		if len(calls) == maxActivity && running != nil {
			break
		}
	}
	slices.Reverse(calls)
	return calls, running
}

func renderCard(width int, body string) string {
	cw := styles.MessageWidth(width)
	return lipgloss.NewStyle().Border(lipgloss.NormalBorder()).BorderForeground(styles.BorderStyle.GetForeground()).
		Padding(0, 1).Width(cw).MaxWidth(cw).Render(body)
}

func (p *ProcessingItem) renderSections(contentW int, compact bool) []string {
	heading := strings.TrimRight(p.renderSummary(), "\n")
	if p.subagentSummary != "" && contentW < 40 {
		heading = p.sty.Subtle.Render(p.subagentSummary)
	}
	sections := []string{ansi.Truncate(heading, contentW, "…")}
	for _, render := range [...]func(int) string{
		func(w int) string { return p.renderActivitySection(w, compact) }, p.renderChangesSection, func(w int) string { return p.renderTodos(w, compact) },
		p.renderOutputSection, p.renderThinkingSection, p.renderCompactions,
	} {
		if section := strings.TrimRight(render(contentW), "\n"); section != "" {
			sections = append(sections, section)
		}
	}
	return append(sections, p.renderHeader(contentW))
}

// PhaseLabel translates protocol phases, preserving custom status text and tool names.
func PhaseLabel(phase string, language i18n.Language) string {
	switch phase {
	case protocol.PhaseWaiting:
		return language.Text("等待中", phase)
	case protocol.PhaseThinking:
		return language.Text("思考中", phase)
	case protocol.PhaseReasoning:
		return language.Text("推理中", phase)
	case protocol.PhaseRunning:
		return language.Text("执行中", phase)
	case "Compacting context...":
		return language.Text("正在压缩上下文", phase)
	}
	if tool, ok := strings.CutPrefix(phase, protocol.PhaseRunning+" "); ok {
		return language.Text("执行中 ", "Running ") + tool
	}
	return phase
}

func (p *ProcessingItem) renderHeader(width int) string {
	s := p.spinnerView
	if s == "" {
		s = "..."
	}
	phase, elapsed := p.statusText, ""
	if i := strings.LastIndex(phase, " ("); i >= 0 && strings.HasSuffix(phase, "s)") {
		phase, elapsed = phase[:i], phase[i+2:len(phase)-1]
	}
	if phase == "" {
		phase = protocol.PhaseThinking
	}
	if len(p.compactions) > 0 && p.compactions[len(p.compactions)-1].Running() {
		phase = "Compacting context..."
	}
	if p.historyAvailable && phase == protocol.PhaseThinking && p.thinkingText.Len() == 0 && p.outputText.Len() == 0 {
		phase = p.language.Text("等待模型响应", "Waiting for model response")
	} else {
		phase = PhaseLabel(phase, p.language)
	}

	spinner := p.sty.Teal.Render(s) + " "
	phaseWidth := width - lipgloss.Width(spinner)
	var tail string
	// Keep the timer and counters intact even when the phase is long.
	appendMeta := func(gap, value string) bool {
		cost := lipgloss.Width(gap) + lipgloss.Width(value)
		if phaseWidth-cost >= min(6, lipgloss.Width(phase)) {
			tail += gap + value
			phaseWidth -= cost
			return true
		}
		return false
	}
	if elapsed != "" {
		appendMeta("  ", p.sty.Subtle.Render(elapsed))
	}
	if p.tokenUsage != "" {
		gap := "  "
		if tail != "" {
			gap = p.sty.Subtle.Render(" · ")
		}
		count := p.sty.Muted.Render(p.tokenUsage)
		label := p.sty.Subtle.Render(p.language.Text("输出约 ", "~"))
		unit := p.sty.Subtle.Render(p.language.Text(" tok", " tok out"))
		if !appendMeta(gap, label+count+unit) {
			appendMeta("  ", p.sty.Muted.Render("≈"+p.tokenUsage))
		}
	}
	if !p.historyAvailable && p.skill != "" {
		appendMeta("  ", p.sty.Yellow.Render("skill:"+p.skill))
	}
	if !p.historyAvailable && p.compactCount > 0 {
		appendMeta("  ", p.sty.Muted.Render(fmt.Sprintf("🧹%d", p.compactCount)))
	}
	label := p.sty.Base.Bold(p.historyAvailable).Render(ansi.Truncate(phase, max(1, phaseWidth), "…"))
	return ansi.Truncate(spinner+label+tail, max(1, width), "…")
}

func truncatePlain(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= width {
		return s
	}
	if width <= 1 {
		return "…"
	}
	var out strings.Builder
	for _, r := range s {
		next := out.String() + string(r)
		if lipgloss.Width(next)+1 > width {
			break
		}
		out.WriteRune(r)
	}
	return out.String() + "…"
}

func (p *ProcessingItem) sectionRule(label string, width int, accent lipgloss.Style) string {
	heading := truncatePlain("── "+label+" ", width)
	return accent.Render(heading) + p.sty.Border.Render(strings.Repeat(styles.Horizontal, max(0, width-lipgloss.Width(heading))))
}

// -- summary ---------------------------------------------------------------

func (p *ProcessingItem) renderSummary() string {
	actN, chgN := 0, 0
	for _, b := range p.blocks {
		if b.Type != block.BlockTool {
			continue
		}
		if !block.IsPersistent(b.ToolName) {
			actN++
		} else {
			chgN++
		}
	}
	var parts []string
	if p.subagentSummary != "" {
		parts = append(parts, p.subagentSummary)
	}
	if p.skill != "" {
		parts = append(parts, "skill: "+p.skill)
	}
	if actN > 0 {
		parts = append(parts, fmt.Sprintf(p.language.Text("%d 次工具调用", "%d tools"), actN))
	}
	if chgN > 0 {
		parts = append(parts, fmt.Sprintf(p.language.Text("%d 项变更", "%d changes"), chgN))
	}

	// Cat face with eye color + colored sub-agent bullets
	var headerBuilder strings.Builder
	headerBuilder.WriteString(p.sty.CatBody.Render(styles.CatLeft))
	headerBuilder.WriteString(p.sty.CatEye.Render(styles.CatLEye))
	headerBuilder.WriteString(p.sty.Muted.Render(styles.CatNose))
	headerBuilder.WriteString(p.sty.CatEye.Render(styles.CatREye))
	headerBuilder.WriteString(p.sty.CatBody.Render(styles.CatRight))
	for _, s := range p.subSlots {
		if s.ColorIdx >= 0 {
			c := lipgloss.Color(styles.SubColors[s.ColorIdx%len(styles.SubColors)])
			headerBuilder.WriteByte(' ')
			headerBuilder.WriteString(lipgloss.NewStyle().Foreground(c).Render(styles.SubBullet))
		}
	}
	header := headerBuilder.String()
	if len(parts) == 0 {
		return header + "\n"
	}
	return header + p.sty.Subtle.Render(" · "+strings.Join(parts, " · ")) + "\n"
}

// -- activity section -------------------------------------------------------

func (p *ProcessingItem) renderActivitySection(sepW int, compact bool) string {
	var items []block.ContentBlock
	for _, b := range p.blocks {
		if b.Type == block.BlockTool && !block.IsPersistent(b.ToolName) {
			items = append(items, b)
		}
	}
	if len(items) == 0 {
		return ""
	}
	total := len(items)
	if p.cachedActivityCompact == compact && p.cachedActivityW == sepW && p.cachedActivityN == total && p.cachedActivity != "" {
		return p.cachedActivity
	}

	start := 0
	if total > maxActivity {
		start = total - maxActivity
	}
	items = items[start:]

	var sb strings.Builder
	sep := p.sectionRule(p.language.Text("工具调用", "Tool calls"), sepW, p.sty.Primary)
	sb.WriteString(sep)
	sb.WriteString("\n")
	for _, b := range items {
		// Choose bullet based on sub-agent color
		bullet, bulletStyle := styles.BulletForBlock(b.SubID, b.SubColor, p.sty.Teal)
		row := p.sty.Base.Bold(true).Render(b.ToolName)
		if b.ToolArgs != "" {
			row += " " + p.sty.Muted.Render(b.ToolArgs)
		}
		prefix := "  " + bulletStyle.Render(bullet) + " "
		indent := ansi.StringWidth(prefix)
		if !compact {
			row = ansi.Hardwrap(row, max(1, sepW-indent), true)
			row = strings.ReplaceAll(row, "\n", "\n"+strings.Repeat(" ", indent))
		}
		sb.WriteString(prefix + row + "\n")
		if b.JevNote != "" {
			fmt.Fprintf(&sb, "    %s\n", p.sty.Subtle.MaxWidth(max(10, sepW-4)).Render(b.JevNote))
		}
	}

	p.cachedActivity = sb.String()
	p.cachedActivityCompact = compact
	p.cachedActivityW = sepW
	p.cachedActivityN = total
	return p.cachedActivity
}

// -- changes section --------------------------------------------------------

func (p *ProcessingItem) renderChangesSection(w int) string {
	var items []block.ContentBlock
	for _, b := range p.blocks {
		if b.Type == block.BlockTool && block.IsPersistent(b.ToolName) {
			items = append(items, b)
		}
	}
	if len(items) == 0 {
		return ""
	}
	total := len(items)
	if p.cachedChangesW == w && p.cachedChangesN == total && p.cachedChanges != "" {
		return p.cachedChanges
	}

	var sb strings.Builder
	sep := p.sectionRule(p.language.Text("文件变更", "File changes"), w, p.sty.Primary)
	sb.WriteString(sep)
	sb.WriteString("\n")
	sb.WriteString(block.RenderLocalizedTools(items, w, p.sty, p.language))
	sb.WriteString("\n")

	p.cachedChanges = sb.String()
	p.cachedChangesW = w
	p.cachedChangesN = total
	return p.cachedChanges
}

// -- tasks section ----------------------------------------------------------

func (p *ProcessingItem) renderTodos(w int, compact bool) string {
	if p.todos == "" {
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
	sb.WriteString(p.sectionRule(p.language.Text("待办", "Tasks"), w, p.sty.Yellow))
	var textStyle lipgloss.Style
	inTask := false
	indent := "  "
	for line := range strings.SplitSeq(p.todos, "\n") {
		marker, text, _ := strings.Cut(line, " ")
		prefix := "  "
		continued := false
		switch marker {
		case "!", "✓", "·", "▸", "–":
			inTask = true
			switch marker {
			case "!":
				textStyle = p.sty.Red
			case "✓":
				textStyle = p.sty.Green
			case "▸":
				textStyle = p.sty.Teal
			default:
				textStyle = p.sty.Muted
			}
			markerStyle := textStyle
			if marker == "!" {
				markerStyle = markerStyle.Bold(true)
			}
			prefix += markerStyle.Render(marker) + " "
			indent = strings.Repeat(" ", ansi.StringWidth(prefix))
		case "Tasks":
			inTask = false
			textStyle, text, indent = p.sty.Muted, strings.TrimSpace(p.language.Text("待办", "Tasks")+" "+text), prefix
		default:
			text, prefix = line, indent
			continued = compact && inTask
		}
		// The height-limited card chooses whole task rows before truncating
		// them. Keeping each logical row intact there preserves its marker.
		if !compact && ansi.StringWidth(text) > w-len(indent) {
			text = ansi.Wrap(text, max(1, w-len(indent)), "")
		}
		for part := range strings.SplitSeq(text, "\n") {
			if continued {
				sb.WriteByte(' ')
			} else {
				sb.WriteByte('\n')
				sb.WriteString(prefix)
			}
			sb.WriteString(textStyle.Render(part))
			prefix = indent
		}
	}
	sb.WriteByte('\n')
	*cache = sb.String()
	return *cache
}

// -- output section ---------------------------------------------------------

func (p *ProcessingItem) renderOutputSection(w int) string {
	if p.cachedOutputW == w {
		return p.cachedOutput
	}
	p.cachedOutputW = w
	p.cachedOutput = ""
	text := strings.TrimSpace(p.OutputText())
	if text == "" {
		return ""
	}
	content := RenderFixed(wrapTail(text, max(1, w-2), outputLines), outputLines, true, p.sty.Base)
	if content == "" {
		return ""
	}
	var sb strings.Builder

	sep := p.sectionRule(p.language.Text("输出", "Output"), w, p.sty.Primary)
	sb.WriteString(sep)
	sb.WriteString("\n")
	sb.WriteString(content)

	p.cachedOutput = sb.String()
	return p.cachedOutput
}

// -- thinking section ------------------------------------------------------

func (p *ProcessingItem) renderThinkingSection(w int) string {
	if p.cachedThinkingW == w {
		return p.cachedThinking
	}
	p.cachedThinkingW = w
	p.cachedThinking = ""
	if p.ThinkingText() == "" {
		return ""
	}
	var sb strings.Builder

	sep := p.sectionRule(p.language.Text("思考", "Thinking"), w, p.sty.Muted)
	sb.WriteString(sep)
	sb.WriteString("\n")
	sb.WriteString(RenderFixed(wrapTail(p.ThinkingText(), max(1, w-2), thinkLines), thinkLines, false, p.sty.Muted))

	p.cachedThinking = sb.String()
	return p.cachedThinking
}
