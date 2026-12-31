// processing_render.go — Render 编排器 + 6 个 section 渲染方法。
package processing

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"nekocode/internal/i18n"
	"nekocode/internal/interaction"
	"nekocode/protocol"
	"nekocode/tui/components/block"
	"nekocode/tui/styles"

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
		} else {
			p.cachedConstrained, p.cachedConstrainedW, p.cachedConstrainedH = view, width, maxHeight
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

// Reserve space in priority order, independently of visual reading order.
type liveSummary struct {
	alert, verdict, todo, subtasks, tools, changes, preview liveSection
	thinking                                                string
	separatePreview                                         bool
}

func (p *ProcessingItem) liveSummaryRows(w, height int) []string {
	tr := p.language.Text
	card := liveSummary{
		alert:   liveSection{title: tr("上下文压缩", "Compaction")},
		verdict: liveSection{title: tr("权限提示", "Permission")},
		todo:    p.liveTodoSection(w),
		tools:   liveSection{title: tr("工具调用", "Tool calls"), short: tr("工具", "Tool")},
		changes: liveSection{title: tr("文件变更", "File changes")},
		preview: liveSection{title: tr("输出", "Output")},
	}
	add := func(section *liveSection, style lipgloss.Style, value string) {
		if line := strings.Join(strings.Fields(ansi.Strip(value)), " "); line != "" {
			section.rows = append(section.rows, style.Render(ansi.Truncate(line, w, "…")))
		}
	}
	if len(p.compactions) > 0 {
		ev := p.compactions[len(p.compactions)-1].Event
		if ev.Error != "" {
			add(&card.alert, p.sty.Red, ev.Error)
		} else {
			add(&card.alert, p.sty.Yellow, ev.Warning)
		}
	}
	add(&card.subtasks, p.sty.Subtle, p.subagentSummary)
	activity := p.liveActivityFor(w)
	if calls := activity.calls; len(calls) > 0 {
		add(&card.verdict, p.sty.Yellow, calls[len(calls)-1].JevNote)
	}
	for line := range strings.SplitSeq(wrapTail(strings.TrimSpace(p.OutputText()), w, 2), "\n") {
		add(&card.preview, p.sty.Base, DisplayText(line))
	}
	if len(card.preview.rows) == 0 && activity.running == nil {
		stream := strings.TrimSpace(p.ThinkingText())
		card.thinking = DisplayText(stream[strings.LastIndexByte(stream, '\n')+1:])
		if card.thinking != "" {
			card.preview.title = tr("思考", "Thinking")
			card.preview.rows = []string{card.thinking}
		}
	}

	spare := card.allocate(height, activity)
	card.tools.rows = activity.toolRows(p, card.tools.visible)
	for _, file := range activity.diffs {
		card.changes.rows = append(card.changes.rows, file.Rows(card.changes.visible-len(card.changes.rows))...)
	}
	return card.render(p, w, spare)
}

func (c *liveSummary) allocate(height int, activity *liveActivity) int {
	budget := math.MaxInt
	if height > 0 {
		budget = max(0, height-3)
	}
	diffRows := 0
	for _, file := range activity.diffs {
		diffRows += 1 + len(file.Lines)
	}
	priority := [...]struct {
		*liveSection
		available int
	}{
		{&c.alert, len(c.alert.rows)}, {&c.todo, len(c.todo.rows)}, {&c.verdict, len(c.verdict.rows)},
		{&c.tools, len(activity.calls)}, {&c.preview, len(c.preview.rows)},
		{&c.changes, diffRows}, {&c.subtasks, len(c.subtasks.rows)},
	}
	// Keep one row per section first, then a removed/added pair for the
	// latest diff, then fill out tool history and other content.
	for _, section := range priority {
		if budget > 0 && section.available > 0 {
			section.visible = 1
			budget--
		}
	}
	if c.changes.visible > 0 {
		extra := min(2, len(activity.diffs[0].Lines), budget)
		c.changes.visible += extra
		budget -= extra
	}
	for _, section := range priority {
		extra := min(budget, section.available-section.visible)
		section.visible += extra
		budget -= extra
	}
	// Keep a boundary after a list even for a one-line answer preview.
	c.separatePreview = c.preview.visible > 0 && (c.tools.visible > 1 || c.changes.visible > 1)
	if c.separatePreview && budget > 0 {
		c.preview.rule = true
		budget--
	}
	for _, section := range priority {
		if !section.rule && section.visible > 1 && budget > 0 {
			section.rule = true
			budget--
		}
	}
	return budget
}

func (c *liveSummary) render(p *ProcessingItem, w, budget int) []string {
	sections := [...]*liveSection{&c.alert, &c.verdict, &c.todo, &c.subtasks, &c.tools, &c.changes, &c.preview}
	sectionsLeft, labelWidth := 0, 0
	for _, section := range sections {
		if section.visible > 0 {
			sectionsLeft++
		}
		if section.visible == 1 && !section.rule {
			labelWidth = max(labelWidth, ansi.StringWidth(section.inlineLabel()))
		}
	}
	labelWidth = min(labelWidth, w/3)
	var rows []string
	for _, section := range sections {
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
		inlinePreview := section == &c.preview && c.separatePreview && !section.rule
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
			if section == &c.preview && c.thinking != "" {
				line = p.sty.Muted.Render(thinkingPreview(c.thinking, available))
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
	rows := make([]string, 0, len(calls))
	nameWidth := 0
	for _, call := range calls {
		nameWidth = max(nameWidth, ansi.StringWidth(call.ToolName))
	}
	nameWidth = min(nameWidth, max(4, w/3))
	for _, call := range calls {
		state, style := tr("执行中", "Running"), p.sty.Teal
		marker := styles.PulseDot(p.animFrame, p.sty.Teal, p.sty.Subtle)
		detail := call.ActivityBrief
		if detail == "" {
			detail = call.ToolArgs
		}
		if detail == "" {
			detail = interaction.ToolActivityBrief(call.ToolName, "", p.language)
		}
		if call.IsError {
			state, style, marker = tr("失败", "Failed"), p.sty.Red, p.sty.Red.Render("×")
			switch {
			case call.ShellFailure == block.ShellDenied:
				state = tr("拒绝", "Denied")
			case call.ShellFailure == block.ShellNonzero:
				state, style, marker = tr("非零", "Nonzero"), p.sty.Yellow, p.sty.Yellow.Render("!")
				detail = shellNonzeroDetail(call.Content, detail)
			case block.IsIncompleteSubtask(call.ToolName):
				state, style, marker = tr("部分", "Partial"), p.sty.Yellow, p.sty.Yellow.Render("!")
				if reason, _, _ := strings.Cut(strings.TrimSpace(call.Content), "\n"); reason != "" {
					if call.ToolArgs != "" {
						detail = call.ToolArgs + " · " + reason
					} else {
						detail = reason
					}
				}
			default:
				if reason, _, _ := strings.Cut(strings.TrimSpace(call.Content), "\n"); reason != "" {
					detail = reason
				}
			}
		} else if call.Done {
			state, style, marker = tr("已完成", "Done"), p.sty.Green, p.sty.Green.Render("✓")
		}
		name := ansi.Truncate(strings.Join(strings.Fields(ansi.Strip(call.ToolName)), " "), nameWidth, "…")
		stateCol := lipgloss.PlaceHorizontal(ansi.StringWidth(tr("执行中", "Running")), lipgloss.Left, state)
		nameCol := name + strings.Repeat(" ", max(0, nameWidth-ansi.StringWidth(name)))
		line := style.Render(stateCol) + "  " + p.sty.Base.Render(nameCol)
		if w >= 36 {
			line = marker + " " + line
		}
		if detail = strings.Join(strings.Fields(ansi.Strip(detail)), " "); detail != "" {
			line += "  " + p.sty.Muted.Render(detail)
		}
		rows = append(rows, ansi.Truncate(line, w, "…"))
	}
	return rows
}

func shellNonzeroDetail(content, command string) string {
	var code, snippet string
	for line := range strings.SplitSeq(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if raw, ok := strings.CutPrefix(trimmed, "exit_code: "); ok {
			code = strings.TrimSpace(raw)
			continue
		}
		if strings.HasPrefix(trimmed, "task: ") ||
			strings.HasPrefix(trimmed, "status: ") ||
			strings.HasPrefix(trimmed, "reason: ") ||
			strings.HasPrefix(trimmed, "new_output_bytes: ") ||
			strings.HasPrefix(trimmed, "unchanged_waits: ") ||
			strings.HasPrefix(trimmed, "recovery_hint: ") ||
			strings.HasPrefix(trimmed, "verification_hint: ") ||
			strings.HasPrefix(trimmed, "diagnostic_hint: ") ||
			strings.HasPrefix(trimmed, "wait_hint: ") ||
			strings.HasPrefix(trimmed, "timeout_hint: ") ||
			strings.HasPrefix(trimmed, "[Tool output truncated.") ||
			strings.HasPrefix(trimmed, "[Saved record: ") ||
			strings.HasPrefix(trimmed, "[Full diff: ") ||
			trimmed == "output:" ||
			trimmed == "---" {
			continue
		}
		snippet = trimmed
		break
	}
	command = strings.Join(strings.Fields(ansi.Strip(command)), " ")
	var parts []string
	if code != "" {
		parts = append(parts, "exit "+code)
	}
	if command != "" {
		parts = append(parts, command)
	}
	if snippet != "" && snippet != command {
		parts = append(parts, snippet)
	}
	return strings.Join(parts, " · ")
}

// Only tool changes, language changes or a resize invalidate this work. A
// streaming answer can update the preview without rescanning a long transcript.
type liveActivity struct {
	width   int
	calls   []*block.ContentBlock
	running *block.ContentBlock
	diffs   []block.FileDiff
	rows    []string
}

func (p *ProcessingItem) liveActivityFor(width int) *liveActivity {
	a := &p.activity
	if a.width == width {
		return a
	}
	*a = liveActivity{width: width}
	for i := len(p.blocks) - 1; i >= 0; i-- {
		b := &p.blocks[i]
		if b.Type != block.BlockTool {
			continue
		}
		if len(a.calls) < maxActivity {
			a.calls = append(a.calls, b)
		}
		if a.running == nil && !b.Done {
			a.running = b
		}
		if len(a.diffs) < 2 {
			file := block.LiveFileDiff(*b, width, p.sty, p.language)
			if file.Path != "" && (len(a.diffs) == 0 || file.Path != a.diffs[0].Path) {
				a.diffs = append(a.diffs, file)
			}
		}
		if len(a.calls) == maxActivity && a.running != nil && len(a.diffs) == 2 {
			break
		}
	}
	slices.Reverse(a.calls)
	return a
}

func (a *liveActivity) toolRows(p *ProcessingItem, visible int) []string {
	if visible == 0 {
		return nil
	}
	if len(a.rows) != visible {
		calls := a.calls[len(a.calls)-visible:]
		if visible > 1 && a.running != nil && !slices.Contains(calls, a.running) {
			// The complete list is also used for taller viewports.
			calls = slices.Clone(calls)
			calls[0] = a.running
		}
		a.rows = p.liveToolRows(a.width, calls)
	}
	return a.rows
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
	label := styles.ShimmerText(ansi.Truncate(phase, max(1, phaseWidth), "…"), p.animFrame, p.historyAvailable)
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

	// Cat face with subtle blink + colored sub-agent bullets
	var headerBuilder strings.Builder
	headerBuilder.WriteString(styles.CatFace(p.animFrame, p.sty))
	for _, s := range p.subSlots {
		c := lipgloss.Color(styles.SubColors[s.ColorIdx])
		headerBuilder.WriteByte(' ')
		headerBuilder.WriteString(lipgloss.NewStyle().Foreground(c).Render(styles.SubBullet))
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
