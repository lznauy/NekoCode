package tui

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"nekocode/interaction"
	"nekocode/interaction/tui/components"
	"nekocode/interaction/tui/styles"
	"nekocode/util/i18n"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const taskProcessCacheLimit = 2048

type taskProcessPage struct {
	list           *components.List
	calls          []taskProcessCall
	selected       string
	follow         bool
	unread         int
	initialized    bool
	seekOldest     bool
	browsingOlder  bool
	latestSequence int
}

type taskProcessCall struct {
	entry    taskEntry
	sequence int
	done     bool
	duration string
}

type taskProcessRow struct {
	number                           int
	id, name, args, status, duration string
	selected, failed                 bool
}

// Keep the state on the first line even when a narrow terminal wraps the summary below it.
func processRowHeight(width int) int {
	if width < 54 {
		return 2
	}
	return 1
}

// Reserve the column headings only when there is room for at least one complete call.
func processListHeight(width, height int) int {
	if processRowHeight(width) == 1 && height >= 3 {
		return height - 1
	}
	return height
}

func processListBody(body string, width, height int, language i18n.Language) string {
	if processListHeight(width, height) == height {
		return body
	}
	header := taskProcessRow{name: language.Text("工具", "Tool"), args: language.Text("摘要", "Summary"), status: language.Text("状态", "Status")}
	return header.Render(width) + "\n" + body
}

func (r taskProcessRow) Height(width int) int { return processRowHeight(width) }

func (r taskProcessRow) Render(width int) string {
	width = max(1, width)
	marker := "  "
	base := styles.BaseStyle
	muted := styles.MutedStyle
	accent := styles.MutedStyle
	if r.selected {
		marker = "› "
		bg := lipgloss.Color("#303a3a")
		base = base.Foreground(lipgloss.Color("#e0e0e0")).Background(bg)
		muted = muted.Background(bg)
		accent = styles.PrimaryStyle.Bold(true).Background(bg)
	}
	stateStyle := muted
	if r.failed {
		stateStyle = stateStyle.Foreground(lipgloss.Color(styles.Red))
	}
	ordinal := strconv.Itoa(r.number)
	if r.number == 0 {
		ordinal, base = "#", muted
	}
	number := lipgloss.PlaceHorizontal(4, lipgloss.Center, ordinal)
	prefix := accent.Render(marker + number + " ")
	room := max(0, width-ansi.StringWidth(prefix))
	stateWidth := min(9, room/2)
	nameRoom := max(0, room-stateWidth-1)
	name := strings.Join(strings.Fields(cleanPanelText(r.name)), " ")
	summary := strings.Join(strings.Fields(r.args), " ")
	if r.duration != "" {
		summary = strings.TrimSpace(r.duration + "  " + summary)
	}
	cell := func(value string, size int) string {
		if size <= 0 {
			return ""
		}
		value = ansi.Truncate(value, size, "…")
		return value + strings.Repeat(" ", size-ansi.StringWidth(value))
	}
	status := ansi.Truncate(r.status, stateWidth, "…")
	tail := muted.Render(strings.Repeat(" ", max(0, stateWidth-ansi.StringWidth(status)))) + stateStyle.Render(status)
	if processRowHeight(width) == 2 {
		line := prefix + base.Render(cell(name, nameRoom)+" ") + tail
		indent := min(width, ansi.StringWidth(prefix))
		return ansi.Truncate(line, width, "") + "\n" + muted.Render(strings.Repeat(" ", indent)+cell(summary, width-indent))
	}
	nameWidth := min(24, width/4)
	return prefix + base.Render(cell(name, nameWidth)) + muted.Render("  "+cell(summary, nameRoom-nameWidth-2)+" ") + tail
}

func (m *Model) enterTaskProcess() {
	d := m.tasks.detail
	if d.process == nil {
		d.process = &taskProcessPage{list: components.NewList(), follow: true}
	}
	d.showProcess = true
	m.rebuildTaskProcess()
}
func (m *Model) leaveTaskProcess() {
	d := m.tasks.detail
	anchor, line := d.list.ViewportAnchor()
	d.process = nil
	d.showProcess = false
	m.rebuildTaskDetail()
	d.list.RestoreViewportAnchor(anchor, line)
}

func (m *Model) rebuildTaskProcess() {
	d := m.tasks.detail
	if d == nil || d.process == nil {
		return
	}
	p := d.process
	positions := make(map[string]int, len(p.calls))
	latestSequence := p.latestSequence
	for i, c := range p.calls {
		positions[c.entry.call.ID] = i
	}
	records := d.visibleRecords()
	saved := d.indexToolRecords(records)
	for _, call := range d.processingToolCalls(records) {
		record := saved[call.ID]
		call, result := d.toolSnapshot(call, record)
		index, known := positions[call.ID]
		if !known {
			index = len(p.calls)
			positions[call.ID] = index
			p.calls = append(p.calls, taskProcessCall{})
			if p.initialized && !p.follow && !p.seekOldest && (record.sequence == 0 || latestSequence == 0 || record.sequence > latestSequence) {
				p.unread++
			}
		}
		cached := &p.calls[index]
		copyCall := call
		cached.entry.key = "process:" + call.ID
		cached.entry.call = &copyCall
		if sequence := record.sequence; sequence > 0 {
			if cached.sequence == 0 || sequence < cached.sequence {
				cached.sequence = sequence
			}
			p.latestSequence = max(p.latestSequence, cached.sequence)
		}
		live, hasLive := d.tools[call.ID]
		done := result.ToolCallID != "" || result.Sequence > 0 || live.done
		if result.Sequence > 0 || cached.entry.result.Sequence == 0 && (done || result.Content != "" || result.OutputPath != "") {
			cached.entry.result = result
		}
		cached.done = cached.done || done
		if hasLive {
			var first, last int64
			for _, execution := range live.payload.Evidence.Executions {
				if execution.StartedAt > 0 && (first == 0 || execution.StartedAt < first) {
					first = execution.StartedAt
				}
				last = max(last, execution.EndedAt)
			}
			if first > 0 && last >= first {
				cached.duration = time.Duration(last - first).Round(time.Millisecond).String()
			}
		}
	}
	sort.SliceStable(p.calls, func(i, j int) bool {
		a, b := p.calls[i].sequence, p.calls[j].sequence
		if a == 0 || b == 0 {
			return a > 0 && b == 0
		}
		return a < b
	})
	// Keep the selected call pinned if a long-lived task exceeds the cache.
	for len(p.calls) > taskProcessCacheLimit {
		index := 0
		if p.seekOldest || p.browsingOlder && !p.follow {
			index = len(p.calls) - 1
		}
		if p.calls[index].entry.call.ID == p.selected {
			if index == 0 {
				index = 1
			} else {
				index--
			}
		}
		p.calls = slices.Delete(p.calls, index, index+1)
	}
	p.initialized = true
	if len(p.calls) > 0 {
		if p.follow {
			p.selected = p.calls[len(p.calls)-1].entry.call.ID
			p.unread = 0
		}
		if p.selected == "" {
			p.selected = p.calls[0].entry.call.ID
		}
	}
	m.renderTaskProcessRows()
}

func (m *Model) renderTaskProcessRows() {
	d := m.tasks.detail
	p := d.process
	if p == nil {
		return
	}
	anchor, line := p.list.ViewportAnchor()
	anchorID := ""
	if anchor < len(p.list.Items()) {
		if old, ok := p.list.Items()[anchor].(taskProcessRow); ok {
			anchorID = old.id
		}
	}
	items := make([]components.Item, 0, len(p.calls))
	for i, c := range p.calls {
		status := m.language.Text("执行中", "Running")
		if c.done {
			status = m.language.Text("完成", "Done")
			if c.entry.result.IsError {
				status = m.language.Text("失败", "Failed")
			}
		} else if !d.active() {
			status = m.language.Text("未返回", "No result")
		}
		items = append(items, taskProcessRow{id: c.entry.call.ID, number: i + 1, name: c.entry.call.Name, args: interaction.ToolActivityBrief(c.entry.call.Name, c.entry.call.Arguments, m.language), failed: c.entry.result.IsError, status: status, duration: c.duration, selected: c.entry.call.ID == p.selected})
	}
	p.list.SetItems(items...)
	w, h := m.commandPanelSize()
	width, height := taskContentSize(w, h)
	p.list.SetSize(width, processListHeight(width, height))
	if p.follow {
		p.list.ScrollToBottom()
	} else {
		for i, c := range p.calls {
			if c.entry.call.ID == anchorID {
				anchor = i
				break
			}
		}
		p.list.RestoreViewportAnchor(anchor, line)
	}
}

func (m *Model) handleTaskProcessKey(key string) tea.Cmd {
	d := m.tasks.detail
	p := d.process
	switch key {
	case "/":
		return m.openTaskAction(d.info, "find")
	case "e":
		return m.openTaskAction(d.info, "export")
	}
	if key == "esc" || key == "p" {
		m.leaveTaskProcess()
		return nil
	}
	if key == "r" {
		return m.refreshTaskHistoryAndAttempts()
	}
	if key == "[" {
		return m.stepTaskAttempt(-1)
	}
	if key == "]" {
		return m.stepTaskAttempt(1)
	}
	if key == "end" {
		p.follow = true
		p.browsingOlder = false
		p.seekOldest = false
		p.unread = 0
		m.rebuildTaskProcess()
		return tea.Batch(m.loadTaskHistory(taskAttemptCursor(d.attempt)), m.scheduleTaskFrame())
	}
	index := 0
	for i, c := range p.calls {
		if c.entry.call.ID == p.selected {
			index = i
			break
		}
	}
	switch key {
	case "enter":
		if len(p.calls) > 0 {
			p.seekOldest = false
			return m.inspectTaskTool(p.calls[index].entry)
		}
	case "up", "down", "pgup", "pgdown", "home":
		backward := key == "up" || key == "pgup"
		loadOlder := (key == "home" || backward && index == 0) && d.historyHasMore()
		p.seekOldest = key == "home" && loadOlder
		if len(p.calls) == 0 {
			if loadOlder {
				p.follow = false
				if !d.loading {
					return m.loadTaskHistory(d.page.Before)
				}
			}
			return nil
		}
		p.follow = false
		delta := 1
		if key == "pgup" || key == "pgdown" {
			delta = max(1, p.list.Height()/processRowHeight(p.list.Width()))
		}
		if backward {
			delta = -delta
		}
		target := max(0, min(len(p.calls)-1, index+delta))
		if key == "home" {
			target = 0
		}
		p.selected = p.calls[target].entry.call.ID
		m.renderTaskProcessRows()
		top := p.list.ScrollY()
		rowHeight := processRowHeight(p.list.Width())
		start := target * rowHeight
		end := start + rowHeight
		if start < top {
			p.list.RestoreViewportAnchor(target, 0)
		} else if end > top+p.list.Height() {
			p.list.ScrollBy(end - top - p.list.Height())
		}
		if loadOlder && !d.loading {
			return m.loadTaskHistory(d.page.Before)
		}
		selectedSeq := p.calls[index].sequence
		missingNewer := index == len(p.calls)-1 && selectedSeq > 0 && selectedSeq < p.latestSequence
		if (key == "down" || key == "pgdown") && missingNewer && !d.loading && len(d.cursors) > 1 {
			// Skip visited pages already represented in the call cache.
			before := taskAttemptCursor(d.attempt)
			for i := len(d.cursors) - 2; i > 0; i-- {
				if d.cursors[i]-1 > selectedSeq {
					before = d.cursors[i]
					break
				}
			}
			return m.loadTaskHistory(before)
		}
	}
	return nil
}
