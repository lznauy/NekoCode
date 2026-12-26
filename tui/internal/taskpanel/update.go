package taskpanel

import (
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	controlruntime "nekocode/runtime"
)

type taskTickMsg struct{ generation uint64 }
type taskAnimationMsg struct{ generation uint64 }
type taskListMsg struct {
	generation, request uint64
	page                controlruntime.SubagentPage
	err                 error
}

type taskPromptMsg struct {
	generation, request uint64
	id, prompt          string
	err                 error
}

type taskHistoryViewport struct {
	index, line int
}

type taskHistoryMsg struct {
	viewport            *taskHistoryViewport
	following           bool
	prompt              *string
	promptErr           *taskPromptFailure
	generation, request uint64
	id                  string
	before              int
	page                controlruntime.SubagentHistoryPage
	err                 error
}

type taskAttemptsMsg struct {
	generation, request uint64
	id                  string
	before              int
	page                controlruntime.SubagentAttemptPage
	err                 error
}

type taskSubscribedMsg struct {
	generation, request uint64
	id                  string
	events              <-chan controlruntime.Event
	err                 error
}

type taskEventMsg struct {
	generation, request uint64
	id                  string
	event               controlruntime.Event
	ok                  bool
}

// Stream data is buffered until its task frame. Spinner ticks invalidate
// the cached view themselves, and only when a visible card actually changes.
func keepsTaskView(msg tea.Msg) bool {
	switch event := msg.(type) {
	case taskAnimationMsg, spinner.TickMsg:
		return true
	case taskEventMsg:
		switch event.event.Payload.(type) {
		case controlruntime.SubAgentOutput, controlruntime.ToolPayload:
			return true
		}
	case controlruntime.Event:
		switch event.Type {
		case controlruntime.EventAssistantDelta, controlruntime.EventAssistantReset,
			controlruntime.EventReasoningDelta, controlruntime.EventMetricsUpdated, controlruntime.EventPhaseChanged:
			return true
		}
	}
	return false
}

func (d *taskDetail) showingOverview() bool {
	return !d.showAttempts && d.inspector == nil && d.process == nil
}

func (s *overlayState) animates() bool {
	if s == nil || !s.open || s.shell != nil || s.detail == nil {
		return false
	}
	d := s.detail
	return d.showingOverview() && d.processing != nil && d.active()
}

func (m *Model) Update(msg tea.Msg) (bool, tea.Cmd) {
	s := m.overlay
	if s == nil {
		return false, nil
	}
	if !keepsTaskView(msg) {
		// Invalidate the old frame before any subsequent message can reuse it.
		s.renderedView = ""
	}
	switch msg := msg.(type) {
	case taskOutputMsg:
		return true, m.handleTaskOutput(msg)
	case shellOriginLoaded:
		return true, m.showShellOrigin(msg)
	case shellPageLoaded:
		m.applyShellPage(msg)
		return true, nil
	case shellStoppedMsg:
		return true, m.applyShellStop(msg)
	case taskAnimationMsg:
		if !s.open || msg.generation != s.generation {
			return true, nil
		}
		// Use the overlay clock only when the foreground clock is idle.
		if s.animates() && !m.Busy {
			m.Spin()
		}
		return true, taskAnimationTick(s.generation)
	case taskFrameMsg:
		if !s.matchesStream(msg.generation, msg.request, msg.id) {
			return true, nil
		}
		s.detail.framePending = false
		return true, m.flushTaskFrame()
	case taskTickMsg:
		return true, m.handleTaskTick(msg)
	case taskListMsg:
		return true, m.handleTaskList(msg)
	case taskAttemptsMsg:
		return true, m.handleTaskAttempts(msg)
	case taskPromptMsg:
		return true, m.handleTaskPrompt(msg)
	case taskHistoryMsg:
		return true, m.handleTaskHistory(msg)
	case taskSubscribedMsg:
		return true, m.handleTaskSubscribed(msg)
	case taskEventMsg:
		return true, m.handleTaskEvent(msg)
	}
	return false, nil
}

func (m *Model) handleTaskTick(msg taskTickMsg) tea.Cmd {
	s := m.overlay
	if !s.open || msg.generation != s.generation {
		return nil
	}
	if s.shell != nil {
		if s.shell.pending != nil {
			return taskTick(s.generation)
		}
		return tea.Batch(m.refreshShellPage(), taskTick(s.generation))
	}
	now := time.Now()
	var cmds []tea.Cmd
	if m.shouldRefreshTaskList(now) {
		cmds = append(cmds, m.loadTasks())
	}
	if d := s.detail; d != nil {
		if s.stream == nil && !s.subscribeRetryAt.IsZero() && !now.Before(s.subscribeRetryAt) {
			cmds = append(cmds, m.subscribeTask())
		}
		cmds = append(cmds, m.flushTaskFrame())
		transcriptChanged := d.info.TranscriptSeq > d.page.Total
		if d.attempt != nil && d.atLatestTail() {
			// Total can include records committed after this page's cursor was chosen.
			transcriptChanged = d.attempt.TranscriptStart <= d.attempt.TranscriptEnd && d.attempt.TranscriptEnd > d.page.End
		}
		if !d.loading && d.err == "" && d.info.Recorded && (!d.historyLoaded || (d.follow || d.process != nil) && !d.info.AwaitingAttempt() && d.isLatestAttempt() && transcriptChanged) {
			cmds = append(cmds, m.loadTaskHistory(d.currentCursor()))
		}
	}
	cmds = append(cmds, taskTick(s.generation))
	return tea.Batch(cmds...)
}

func (m *Model) handleTaskList(msg taskListMsg) tea.Cmd {
	s := m.overlay
	if !s.open || msg.generation != s.generation || msg.request != s.listRequest {
		return nil
	}
	s.listLoading = false
	s.listLoaded = true

	if msg.err != nil {
		s.listError = msg.err.Error()
		return nil
	}
	s.listError = ""
	if !s.allSessions {
		s.sessionID = msg.page.SessionID
	}
	if s.listOffset > 0 && s.listOffset >= msg.page.Total && len(msg.page.Items) == 0 {
		s.listOffset = max(0, msg.page.Total-1) / ListPageSize * ListPageSize
		return m.loadTasks()
	}
	sameList := s.taskListFilter == s.appliedFilter
	selectLast := sameList && s.listOffset < s.appliedOffset
	items := mergeTaskRows(s.listPage.Items, msg.page.Items, !sameList || s.appliedOffset != s.listOffset)
	s.appliedFilter, s.appliedOffset = s.taskListFilter, s.listOffset
	s.listPage = msg.page
	s.listPage.Items = items
	s.listPage.ResolvedDetail = nil // Only used to reconcile this response.
	// Recheck membership after loading. A second worker may have joined.
	if s.singleRequest != 0 && s.singleRequest == msg.request && s.groupID != "" && !s.searching && s.detail == nil && msg.page.Total == 1 && len(items) == 1 {
		item := items[0]
		if item.GroupID == s.groupID && item.SessionID == s.sessionID && item.ID != "" && item.GroupSize == 0 {
			s.selected = s.selectionKey(item)
			s.directDetail = true
			return m.openSelectedTask()
		}
	}
	if s.restoreRow != "" {
		s.selected = s.restoreRow
		s.restoreRow = ""
	}
	fallback := 0
	if selectLast {
		fallback = len(items) - 1
	}
	s.restoreSelection(fallback)

	var detailCmd tea.Cmd
	if s.detail != nil {
		// A resolved task can leave an attention-only page while still open.
		detail := msg.page.ResolvedDetail
		for i := range items {
			if sameTask(items[i], s.detail.info) {
				detail = &items[i]
				break
			}
		}
		if detail != nil && sameTask(*detail, s.detail.info) {
			detailCmd = m.refreshTaskDetailInfo(*detail)
		}
	}
	if s.listDirty {
		return tea.Batch(detailCmd, m.loadTasks())
	}
	return detailCmd
}
