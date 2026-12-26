package taskpanel

import (
	"context"
	"sort"
	"time"

	tea "charm.land/bubbletea/v2"

	"nekocode/internal/i18n"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

const taskPollInterval = 500 * time.Millisecond
const ListPageSize = 1000

const ActiveResyncInterval = 5 * time.Second
const IdleResyncInterval = 30 * time.Second

// Runtime is the minimum event source. Optional task, output and shell
// capabilities are checked when opening the corresponding view.
type Runtime interface {
	CurrentSessionID() string
	Events(context.Context, controlruntime.EventFilter) (<-chan controlruntime.Event, error)
}

// Model owns the task browser. The host supplies only operations that change
// the surrounding conversation, confirmation bar or command panel.
type Model struct {
	Runtime       Runtime
	language      i18n.Language
	width, height int

	overlay          *overlayState
	DisplayedSession string
	Busy             bool
	Spin             func()
	Confirm          func(string, string, string, func(bool))
	ShowInfo         func(string, string)
	Action           func(controlruntime.SubagentSummary, string) tea.Cmd
	OpenInbox        func(string) tea.Cmd
	OpenActivity     func(protocol.ShellProcess) tea.Cmd
	GroupTitle       func(string, string) string
}

func (m *Model) IsOpen() bool { return m != nil && m.overlay != nil && m.overlay.open }

func (m *Model) MarkDirty() {
	if m.IsOpen() {
		m.overlay.listDirty = true
	}
}

func (m *Model) Refresh() tea.Cmd {
	if m.IsOpen() && m.overlay.listDirty && !m.overlay.listLoading {
		return m.loadTasks()
	}
	return nil
}

func (m *Model) Reset() {
	if m.overlay == nil {
		return
	}
	m.Close()
	m.overlay = &overlayState{generation: m.overlay.generation}
}

func (m *Model) SetLanguage(lang i18n.Language) {
	m.language = lang
	if s := m.overlay; s != nil {
		s.renderedView = ""
		if s.detail != nil {
			s.detail.list.Invalidate()
			m.rebuildTaskDetail()
		}
	}
}

func (m *Model) SetSpinner(value string) {
	if m == nil || !m.overlay.animates() {
		return
	}
	m.overlay.renderedView = ""
	d := m.overlay.detail
	d.processing.SetSpinnerView(value)
	if d.list != nil {
		d.list.InvalidateItem(d.list.Len() - 1)
	}
}

func (m *Model) CachedView(center func(string) string) string {
	if m.overlay.renderedView == "" {
		m.overlay.renderedView = center(m.View(m.width, m.height))
	}
	return m.overlay.renderedView
}

// These fields identify the ordered list. An offset change is a page
// transition only within the same list.
type taskListFilter struct {
	allSessions, attentionOnly bool
	query, groupID             string
}

func (f taskListFilter) compact() bool {
	return !f.allSessions && !f.attentionOnly && f.query == ""
}

type overlayState struct {
	taskListFilter
	appliedFilter          taskListFilter
	shell                  *shellProcessPage
	open                   bool
	renderedView           string
	generation             uint64
	sessionID              string
	selected               string
	parentRow, parentTitle string
	parentOffset           int
	singleRequest          uint64
	directDetail           bool
	restoreRow             string
	searching              bool
	listOffset             int
	listPage               controlruntime.SubagentPage
	listRequest            uint64
	listLoading            bool
	listLoaded             bool // background refreshes retain the settled empty state
	listDirty              bool
	listQueriedAt          time.Time
	listError              string
	appliedOffset          int
	detail                 *taskDetail
	savedDetail            *taskDetail
	streamCancel           context.CancelFunc
	stream                 <-chan controlruntime.Event
	streamRequest          uint64
	subscribeRetryAt       time.Time
}

func (m *Model) Open() tea.Cmd {
	if m.IsOpen() || !CanObserve(m.Runtime) {
		return nil
	}
	parent := m.Runtime.CurrentSessionID()
	if m.overlay == nil {
		m.overlay = &overlayState{sessionID: parent}
	} else if m.overlay.sessionID != parent {
		m.overlay = &overlayState{generation: m.overlay.generation, sessionID: parent}
	}
	s := m.overlay
	s.open = true
	s.renderedView = ""
	s.generation++
	s.listLoading = false
	m.resizeTasks()
	cmds := []tea.Cmd{m.loadTasks(), taskTick(s.generation), taskAnimationTick(s.generation)}
	if s.detail != nil {
		cmds = append(cmds, m.subscribeTask(), m.loadTaskHistory(s.detail.currentCursor()), m.loadTaskAttempts())
		if out := s.detail.output; out != nil && out.resume {
			cmds = append(cmds, m.loadTaskOutput(out.requestedOffset))
		}
	}
	return tea.Batch(cmds...)
}

func (m *Model) Close() {
	if !m.IsOpen() {
		return
	}
	s := m.overlay
	s.open = false
	s.shell = nil
	s.renderedView = ""
	s.generation++
	s.listLoading = false
	s.stopStream()
	if s.detail != nil {
		s.detail.loading = false
		if out := s.detail.output; out != nil {
			out.resume = out.loading
			out.loading = false
		}
	}
}

func taskAnimationTick(generation uint64) tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return taskAnimationMsg{generation} })
}

func taskTick(generation uint64) tea.Cmd {
	return tea.Tick(taskPollInterval, func(time.Time) tea.Msg { return taskTickMsg{generation} })
}

// A list captured before a local transition cannot restore the previous
// state. Keep the visible rows and let the next refresh reconcile the page.
func (s *overlayState) invalidateList() {
	s.listRequest++
	s.listLoading = false
	s.listDirty = true
}

func (m *Model) loadTasks() tea.Cmd {
	s := m.overlay
	if s.taskListFilter != s.appliedFilter || s.appliedOffset != s.listOffset {
		s.listError = ""
		s.selected = ""
		s.listLoaded = false
		s.listPage = controlruntime.SubagentPage{}
	}
	s.listDirty = false
	s.listQueriedAt = time.Now()
	s.listRequest++
	s.listLoading = true
	generation, request := s.generation, s.listRequest
	filter := controlruntime.SubagentFilter{
		GroupRequests: s.groupID == "" && s.compact(),
		AttentionOnly: s.attentionOnly, AllSessions: s.allSessions, PrioritizeActive: !s.allSessions,
		SessionID: s.sessionID, GroupID: s.groupID, Query: s.query,
		Offset: s.listOffset, Limit: ListPageSize,
	}
	reader := m.Runtime.(controlruntime.SubagentReader)
	if filter.AttentionOnly && s.detail != nil {
		filter.DetailSessionID, filter.DetailTaskID = s.detail.info.SessionID, s.detail.info.ID
	}
	return func() tea.Msg {
		page, err := controlruntime.TaskPageForDisplay(reader.Subagents(filter))
		return taskListMsg{generation: generation, request: request, page: page, err: err}
	}
}

func mergeTaskRows(previous, incoming []controlruntime.SubagentSummary, reset bool) []controlruntime.SubagentSummary {
	rank := func(item controlruntime.SubagentSummary) int {
		if item.AwaitingInteraction() {
			return -1
		}
		if item.GroupSize > 0 && !protocol.TaskActive(item.Status) {
			return 3
		}
		if item.Attention != "" {
			return 0
		}
		switch item.Status {
		case "failed", "unavailable", "blocked":
			return 0
		case "running":
			return 1
		}
		if protocol.TaskQueued(item.Status) {
			return 2
		}
		return 3
	}
	if len(previous) == 0 || reset {
		rows := append([]controlruntime.SubagentSummary(nil), incoming...)
		sort.SliceStable(rows, func(i, j int) bool { return rank(rows[i]) < rank(rows[j]) })
		return rows
	}
	byID := make(map[string]int, len(incoming))
	for i := range incoming {
		byID[taskIdentity(incoming[i])] = i
	}
	rows := make([]controlruntime.SubagentSummary, 0, len(incoming))
	for _, item := range previous {
		key := taskIdentity(item)
		if i, ok := byID[key]; ok {
			rows = append(rows, incoming[i])
			delete(byID, key)
		}
	}
	if len(byID) > 0 {
		for _, item := range incoming {
			if _, ok := byID[taskIdentity(item)]; ok {
				rows = append(rows, item)
			}
		}
	}
	// Keep the user's reading order within each group while surfacing new decisions.
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].AwaitingInteraction() && !rows[j].AwaitingInteraction()
	})
	return rows
}

func (m *Model) taskParentSession() string {
	if m.overlay.detail != nil && m.overlay.detail.info.SessionID != "" {
		return m.overlay.detail.info.SessionID
	}
	return m.overlay.sessionID
}
