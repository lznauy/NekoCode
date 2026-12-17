package tui

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components"
	"nekocode/client/tui/internal/taskpanel"
	"nekocode/client/tui/styles"
	"nekocode/protocol"
	rt "nekocode/runtime"
)

// The home view only displays progress. Its refresh never replaces
// the task browser's filters or its in-progress action.
type superBoard struct {
	enabled, dirty, loading, failed, more bool
	wakePending                           bool
	generation                            uint64
	session                               string
	next                                  time.Time
	groups                                []boardGroup
	pending                               int
}

type boardGroup struct {
	id, title   string
	first       *rt.SubagentSummary
	done, total int
}

type boardLoaded struct {
	generation uint64
	session    string
	page       rt.SubagentPage
	err        error
}

type boardTick struct{ generation uint64 }

func (m *Model) syncBoard() tea.Cmd {
	b := &m.board
	session := m.displayedSession
	if !b.enabled || m.load.active {
		session = ""
	}
	if b.session != session {
		*b = superBoard{enabled: b.enabled, session: session, generation: b.generation + 1, dirty: true}
	}
	if session == "" || !b.dirty || b.loading || m.tasks.IsOpen() || !taskpanel.CanObserve(m.Runtime) {
		return nil
	}
	if delay := time.Until(b.next); delay > 0 {
		if b.wakePending {
			return nil
		}
		b.wakePending = true
		generation := b.generation
		return tea.Tick(delay, func(time.Time) tea.Msg { return boardTick{generation} })
	}
	b.wakePending = false
	b.loading, b.dirty = true, false
	b.generation++
	generation := b.generation
	reader := m.Runtime.(rt.SubagentReader)
	return func() tea.Msg {
		page, err := rt.TaskPageForDisplay(reader.Subagents(rt.SubagentFilter{SessionID: session, PrioritizeActive: true, Limit: taskpanel.ListPageSize}))
		return boardLoaded{generation, session, page, err}
	}
}

func (m *Model) applyBoard(msg boardLoaded) tea.Cmd {
	b := &m.board
	if !b.loading || b.generation != msg.generation || b.session != msg.session {
		return nil
	}
	b.loading = false
	b.failed = msg.err != nil || msg.page.SessionID != b.session
	b.groups = nil
	b.pending = 0
	b.more = msg.page.HasMore
	if !b.failed {
		b.groupTasks(msg.page.Items)
	}
	interval := taskpanel.IdleResyncInterval
	switch {
	case b.failed:
		interval = taskpanel.ActiveResyncInterval
	case b.dirty:
		interval = time.Second
	case len(b.groups) > 0:
		interval = 2 * time.Second
	}
	b.next = time.Now().Add(time.Second)
	generation := msg.generation
	return tea.Tick(interval, func(time.Time) tea.Msg { return boardTick{generation} })
}

func progressPriority(row *rt.SubagentSummary) int {
	switch {
	case row.AwaitingInteraction():
		return 0
	case row.Status == "running":
		return 1
	case protocol.TaskQueued(row.Status):
		return 2
	case protocol.TaskReviewOpen(row.Delivery):
		return 3
	default:
		return -1 // settled tasks contribute only to the totals
	}
}

// Keep only the fields needed for progress. Execution exceptions remain
// available in the task browser, separate from requests for user input.
func (b *superBoard) groupTasks(items []rt.SubagentSummary) {
	index := map[string]int{}
	for i := range items {
		item := &items[i]
		if item.SessionID != b.session || !item.Background || item.GroupID == "" {
			continue
		}
		slot, ok := index[item.GroupID]
		if !ok {
			slot = len(b.groups)
			index[item.GroupID] = slot
			b.groups = append(b.groups, boardGroup{id: item.GroupID})
		}
		g := &b.groups[slot]
		if g.title == "" {
			g.title = components.SingleLine(item.GroupTitle)
		}
		g.total++
		if item.Status == "completed" {
			g.done++
		}
		priority := progressPriority(item)
		if priority < 0 {
			continue
		}
		if item.AwaitingInteraction() {
			b.pending++
		}
		// The board shows one task per group. Keep the page order on ties
		// and never retain the page's reports, prompts or attempt history.
		if g.first == nil {
			g.first = &rt.SubagentSummary{}
		} else if priority >= progressPriority(g.first) {
			continue
		}
		*g.first = rt.SubagentSummary{Title: components.SingleLine(item.Title), Profile: item.Profile, Status: item.Status, Delivery: item.Delivery, UpdatedAt: item.UpdatedAt}
	}
	b.groups = slices.DeleteFunc(b.groups, func(g boardGroup) bool { return g.first == nil })
	slices.SortStableFunc(b.groups, func(a, b boardGroup) int {
		if order := cmp.Compare(progressPriority(a.first), progressPriority(b.first)); order != 0 {
			return order
		}
		return b.first.UpdatedAt.Compare(a.first.UpdatedAt)
	})
}

func (m *Model) boardHeight() int {
	b := &m.board
	if !b.enabled || m.load.active || m.Width < 28 || m.state.prompting() || m.Suggestions.Visible() || m.queue.managing {
		return 0
	}
	room := m.Height - m.Input.Height() - m.Header.Height() - contentMarginV - m.queueHeight() - 5
	if room < 1 {
		return 0
	}
	if b.failed {
		return 1
	}
	if len(b.groups) == 0 {
		return 0
	}
	return 1
}

func (m *Model) boardView() string {
	b := &m.board
	tr := m.language.Text
	w := m.Width - 2
	hint := tr("  Ctrl+G 查看", "  Ctrl+G view")
	if w < 40 {
		hint = "  Ctrl+G"
	}
	render := func(line string) string {
		return "  " + ansi.Truncate(line, w-ansi.StringWidth(hint), "…") + styles.MutedStyle.Render(hint)
	}
	if b.failed {
		return render(tr("任务进度暂不可用", "Progress unavailable"))
	}
	if b.pending > 0 {
		return render(lipgloss.NewStyle().Foreground(lipgloss.Color(styles.Yellow)).Render(fmt.Sprintf(tr("◆ %d 个任务等待确认", "◆ %d need input"), b.pending)))
	}
	g := b.groups[0]
	first := *g.first
	title := g.title
	if title == "" {
		title = components.SingleLine(taskpanel.Name(m.language, first))
	}
	status := taskpanel.BoardStatus(m.language, first)
	if !protocol.TaskActive(first.Status) && protocol.TaskReviewOpen(first.Delivery) {
		status = tr("◷ 整理结果", "◷ Finalizing")
	}
	tail := ""
	if b.more {
		tail = " …"
	} else {
		if g.total > 1 {
			tail = fmt.Sprintf("  %d/%d", g.done, g.total)
		}
		if len(b.groups) > 1 {
			tail += fmt.Sprintf(tr(" · 另有 %d 项", " · %d more"), len(b.groups)-1)
		}
	}
	prefix := taskpanel.BoardStatusStyle(first).Render(status) + "  "
	title = ansi.Truncate(title, max(1, w-ansi.StringWidth(prefix+tail+hint)), "…")
	return render(prefix + title + styles.MutedStyle.Render(tail))
}
