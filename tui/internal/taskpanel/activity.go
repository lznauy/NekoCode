package taskpanel

import (
	"slices"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"

	"nekocode/internal/interaction"
	"nekocode/protocol"
	"nekocode/tui/components"
	"nekocode/tui/internal/transcript"
)

const taskProcessCacheLimit = 2048

type taskProcessPage struct {
	overview       *taskHistory
	first          int
	calls          []taskProcessCall
	handoffs       transcript.Handoffs
	selected       string
	follow         bool
	unread         int
	seekOldest     bool
	browsingOlder  bool
	latestSequence int
}

// Keep the same small live fields as the status card, plus the file
// location and record positions needed for browsing saved output.
type taskProcessCall struct {
	liveTaskTool
	sequence, number, outputSequence int
	reasoning                        string
	outputPath                       string
	outputIncomplete                 bool
}

func (m *Model) enterTaskProcess() {
	d := m.overlay.detail
	if d.process == nil {
		d.process = &taskProcessPage{follow: true}
	}
	m.rebuildTaskProcess()
}

func (m *Model) leaveTaskProcess() {
	d := m.overlay.detail
	anchor, line := d.list.ViewportAnchor()
	if overview := d.process.overview; overview != nil {
		// Discard outstanding activity reads as well as pages already received.
		d.request++
		d.loading = false
		d.taskHistory = *overview
	}
	d.process = nil
	m.rebuildTaskDetail()
	d.list.RestoreViewportAnchor(anchor, line)
}

func (m *Model) rebuildTaskProcess() {
	d := m.overlay.detail
	if d == nil || d.process == nil {
		return
	}
	p := d.process
	previous := p.selectedIndex()
	records := d.visibleRecords()
	saved := d.indexToolRecords(records)
	p.handoffs = transcript.ReadHandoffs(records, d.committedResults, d.detailStatus())
	calls := d.processingToolCalls(saved)
	// Only incoming calls need an index. A single live preview should
	// not allocate a map the size of the entire activity history.
	positions := make(map[string]int, len(calls))
	for _, call := range calls {
		positions[call.ID] = -1
	}
	for i := range p.calls {
		id := p.calls[i].call.ID
		if _, incoming := positions[id]; incoming {
			positions[id] = i
		}
	}
	for _, call := range calls {
		record := saved.ByID[call.ID]
		index := positions[call.ID]
		if index < 0 {
			index = len(p.calls)
			positions[call.ID] = index
			p.calls = append(p.calls, taskProcessCall{})
		}
		cached := &p.calls[index]
		cached.merge(call, record, d.tools[call.ID])
		p.latestSequence = max(p.latestSequence, cached.sequence)
	}
	sort.SliceStable(p.calls, func(i, j int) bool {
		a, b := p.calls[i].sequence, p.calls[j].sequence
		if a == 0 || b == 0 {
			return a > 0 && b == 0
		}
		return a < b
	})
	p.trimCalls()
	if len(p.calls) == 0 {
		return
	}
	switch {
	case p.follow:
		p.selected = p.calls[len(p.calls)-1].call.ID
		p.unread = 0
	case p.seekOldest || p.selected == "":
		p.selected, p.first = p.calls[0].call.ID, 0
	default:
		// Keep the pinned call on the same line when older calls arrive.
		p.first += p.selectedIndex() - previous
	}
}

// Count arrivals once at their source. Rebuilding a paused window may
// repeatedly discard the same live call to keep older records visible.
func (p *taskProcessPage) noteCall(id, name string) {
	if p != nil && !p.follow && id != "" && name != protocol.SubmitResultTool && p.callIndex(id) < 0 {
		p.unread++
	}
}

func (p *taskProcessPage) callIndex(id string) int {
	for i := range p.calls {
		if p.calls[i].call.ID == id {
			return i
		}
	}
	return -1
}

func (p *taskProcessPage) selectedIndex() int {
	return max(0, p.callIndex(p.selected))
}

// Drop the overflow in a single move. If it contains the selected call,
// keep that call at the corresponding edge of the retained window.
func (p *taskProcessPage) trimCalls() {
	excess := len(p.calls) - taskProcessCacheLimit
	if excess <= 0 {
		return
	}
	start, edge := 0, excess
	if p.seekOldest || p.browsingOlder && !p.follow {
		start, edge = taskProcessCacheLimit, taskProcessCacheLimit-1
	}
	for i := start; i < start+excess; i++ {
		if p.calls[i].call.ID == p.selected {
			p.calls[edge] = p.calls[i]
			break
		}
	}
	p.calls = slices.Delete(p.calls, start, start+excess)
}

func (m *Model) taskProcessHints(d *taskDetail) string {
	p, tr := d.process, m.language.Text
	var hints string
	if len(p.handoffs) > 0 {
		hints = "? " + m.taskHandoffLabel(p.handoffs[0]) + " · "
	}
	if len(p.calls) > 0 {
		hints += tr("Enter 工具详情 · ", "Enter details · ")
	}
	if _, ok := m.Runtime.(outputSearcher); ok {
		hints += tr("/ 搜索输出 · ", "/ find output · ")
	}
	if _, ok := m.Runtime.(outputExporter); ok {
		hints += tr("e 导出输出 · ", "e export output · ")
	}
	if len(p.calls) > 0 {
		hints += tr("↑↓ 选择 · PgUp/PgDn 翻页 · ", "↑↓ select · PgUp/PgDn page · ")
	} else if d.historyHasMore() {
		hints += tr("PgUp 更早记录 · ", "PgUp earlier records · ")
	}
	if !p.follow || d.active() && len(p.calls) > 0 {
		hints += tr("End 跟随 · ", "End follow · ")
	}
	return hints + tr("Esc 概览", "Esc overview")
}

// Fixed-height rows share the main agent's page size. Only format arguments
// for visible calls, including after a resize or a history refresh.
func (m *Model) taskProcessBody(d *taskDetail, width, height int) string {
	p := d.process
	if len(p.calls) == 0 {
		switch {
		case len(p.handoffs) > 0:
			return m.language.Text("按 ? 查看交接记录。", "Press ? to view handoffs.")
		case d.historyHasMore():
			return m.language.Text("当前页没有工具调用。按 PgUp 查看更早记录。", "No tool calls on this page. Press PgUp for earlier records.")
		case d.loading:
			return m.language.Text("正在加载执行记录…", "Loading activity…")
		case d.active():
			return m.language.Text("尚无工具调用，执行记录会实时更新。", "No tool calls yet. Activity updates live.")
		default:
			return m.language.Text("本轮没有工具调用。", "No tool calls in this attempt.")
		}
	}
	visible := components.VisibleRows(width, height)
	index := p.selectedIndex()
	p.first = max(p.first, index-visible+1)
	p.first = max(0, min(p.first, index, len(p.calls)-visible))
	end := min(p.first+visible, len(p.calls))
	rows := make([]string, 0, end-p.first)
	for i := p.first; i < end; i++ {
		c := &p.calls[i]
		status := m.language.Text("执行中", "Running")
		if c.done {
			status = m.language.Text("完成", "Done")
			if c.isError {
				status = m.language.Text("失败", "Failed")
			}
		} else if !d.active() {
			status = m.language.Text("未返回", "No result")
		}
		parallel := c.sequence > 0 && (i > 0 && p.calls[i-1].sequence == c.sequence || i+1 < len(p.calls) && p.calls[i+1].sequence == c.sequence)
		row := components.ProcessRow{
			Number: c.number, Name: components.CleanText(c.call.Name), Status: status,
			Args:   interaction.ToolActivityBrief(c.call.Name, c.call.Arguments, m.language),
			Failed: c.isError, Duration: c.duration, Selected: i == index, Parallel: parallel,
		}
		rows = append(rows, row.Render(width))
	}
	return components.ListBody(strings.Join(rows, "\n"), width, height, m.language)
}

func (m *Model) handleTaskProcessKey(key string) tea.Cmd {
	d := m.overlay.detail
	p := d.process
	switch key {
	case "?":
		if len(p.handoffs) > 0 {
			m.ShowInfo(m.language.Text("交接记录", "Handoffs"), m.taskHandoffText(p.handoffs))
		}
		return nil
	case "/":
		return m.Action(d.info, "find")
	case "e":
		return m.Action(d.info, "export")
	case "esc", "p":
		m.leaveTaskProcess()
		return nil
	case "r":
		return m.refreshTaskHistoryAndAttempts()
	case "[":
		return m.stepTaskAttempt(-1)
	case "]":
		return m.stepTaskAttempt(1)
	case "end":
		p.follow = true
		p.browsingOlder = false
		p.seekOldest = false
		p.unread = 0
		m.rebuildTaskProcess()
		return tea.Batch(m.loadTaskHistory(taskAttemptCursor(d.attempt)), m.scheduleTaskFrame())
	case "enter":
		if len(p.calls) > 0 {
			p.seekOldest = false
			return m.inspectTaskTool(p.calls[p.selectedIndex()])
		}
	case "up", "down", "pgup", "pgdown", "home":
		return m.moveTaskProcess(key)
	}
	return nil
}

func (m *Model) moveTaskProcess(key string) tea.Cmd {
	d := m.overlay.detail
	p := d.process
	index := p.selectedIndex()
	loadOlder := (key == "home" || index == 0 && (key == "up" || key == "pgup")) && d.historyHasMore()
	p.seekOldest = key == "home" && loadOlder
	if len(p.calls) > 0 {
		p.follow = false
		rows := components.VisibleRows(components.ContentSize(m.width, m.height))
		target := components.MoveSelection(key, index, len(p.calls), rows)
		p.selected = p.calls[target].call.ID
	}
	if loadOlder {
		p.follow = false
		if !d.loading {
			return m.loadTaskHistory(d.page.Before)
		}
		return nil
	}
	if d.loading || len(d.cursors) <= 1 || index != len(p.calls)-1 || key != "down" && key != "pgdown" {
		return nil
	}
	// At the end of the cache, skip newer pages whose calls are still present.
	seq := p.calls[index].sequence
	if seq <= 0 || seq >= p.latestSequence {
		return nil
	}
	for i := len(d.cursors) - 2; i > 0; i-- {
		if d.cursors[i]-1 > seq {
			return m.loadTaskHistory(d.cursors[i])
		}
	}
	return m.loadTaskHistory(taskAttemptCursor(d.attempt))
}

func (m *Model) taskHandoffLabel(h transcript.Handoff) string {
	switch {
	case h.Rejection != nil:
		return m.language.Text("交接未通过", "Rejected handoff")
	case h.Unconfirmed:
		return m.language.Text("交接草稿（未确认）", "Unconfirmed draft")
	default:
		return m.language.Text("交接结果", "Handoff result")
	}
}

func (m *Model) taskHandoffText(items transcript.Handoffs) string {
	var out strings.Builder
	for i, item := range items {
		if i > 0 {
			out.WriteString("\n\n")
		}
		out.WriteString(m.taskHandoffLabel(item) + "\n")
		if item.Rejection != nil {
			// Preserve rejected arguments, including unsupported keys.
			out.WriteString(*item.Rejection + "\n" + item.Arguments)
		} else {
			out.WriteString(m.taskResultText(item.Arguments, item.Text))
		}
	}
	return out.String()
}
