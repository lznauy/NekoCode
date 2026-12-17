package taskpanel

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"

	controlruntime "nekocode/runtime"
)

// Invalidate pending replies even when the next detail is a read-only archive.
func (s *overlayState) stopStream() {
	if s.streamCancel != nil {
		s.streamCancel()
		s.streamCancel = nil
	}
	s.streamRequest++
	s.stream = nil
	s.subscribeRetryAt = time.Time{}
	if s.detail != nil {
		s.detail.framePending = false
	}
}

func (s *overlayState) matchesStream(generation, request uint64, id string) bool {
	return s.open && generation == s.generation && request == s.streamRequest && s.detail != nil && id == s.detail.id
}

func (m *Model) subscribeTask() tea.Cmd {
	s := m.overlay
	s.stopStream()
	// Cross-session archives are read-only and refresh from their persisted
	// parent-scoped pages. The live event filter has only a task ID, which is
	// not sufficient to distinguish imported IDs reused by another session.
	if m.taskParentSession() != m.Runtime.CurrentSessionID() {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.streamCancel = cancel
	generation, id, request := s.generation, s.detail.id, s.streamRequest
	s.subscribeRetryAt = time.Now().Add(ActiveResyncInterval)
	filter := controlruntime.EventFilter{SubAgentID: id, After: s.detail.eventSeq, Reliable: true, Types: []controlruntime.EventType{
		controlruntime.EventToolStarted, controlruntime.EventToolPreview, controlruntime.EventToolCompleted, controlruntime.EventToolBlocked,
		controlruntime.EventSubAgentUpdated, controlruntime.EventSubAgentEnded,
		controlruntime.EventSubAgentStarted, controlruntime.EventSubAgentOutput,
	}}
	rt := m.Runtime
	return func() tea.Msg {
		if replay, ok := rt.(interface {
			ReplayEvents(context.Context, controlruntime.EventFilter) (<-chan controlruntime.Event, error)
		}); ok {
			events, err := replay.ReplayEvents(ctx, filter)
			return taskSubscribedMsg{generation: generation, request: request, id: id, events: events, err: err}
		}
		events, err := rt.Events(ctx, filter)
		return taskSubscribedMsg{generation: generation, request: request, id: id, events: events, err: err}
	}
}

func listenTaskEvent(events <-chan controlruntime.Event, generation, request uint64, id string) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-events
		return taskEventMsg{generation: generation, request: request, id: id, event: ev, ok: ok}
	}
}

// Keep committed-record polling active and render any buffered updates
// when invalidating the old subscription's pending frame.
func (m *Model) retryTaskStream() tea.Cmd {
	m.overlay.stopStream()
	m.overlay.subscribeRetryAt = time.Now().Add(ActiveResyncInterval)
	return m.flushTaskFrame()
}

func (m *Model) handleTaskSubscribed(msg taskSubscribedMsg) tea.Cmd {
	s := m.overlay
	if !s.matchesStream(msg.generation, msg.request, msg.id) {
		return nil
	}
	if msg.err != nil || msg.events == nil {
		return m.retryTaskStream()
	}
	s.stream = msg.events
	s.subscribeRetryAt = time.Time{}
	return listenTaskEvent(msg.events, s.generation, msg.request, msg.id)
}

func (m *Model) handleTaskEvent(msg taskEventMsg) tea.Cmd {
	s := m.overlay
	d := s.detail
	if !s.matchesStream(msg.generation, msg.request, msg.id) {
		return nil
	}
	if !msg.ok {
		return m.retryTaskStream()
	}
	listen := listenTaskEvent(s.stream, s.generation, s.streamRequest, d.id)
	ev := msg.event
	if parent := m.taskParentSession(); parent != "" && ev.SessionID != "" && ev.SessionID != parent {
		return listen
	}
	if ev.Sequence > 0 && ev.Sequence <= d.eventSeq {
		return listen
	}
	// Consume each sequence once, including events for an unselected attempt.
	d.eventSeq = max(d.eventSeq, ev.Sequence)
	refreshAttempts := false
	switch p := ev.Payload.(type) {
	case controlruntime.SubAgentPayload:
		status, latest := d.info.Status, d.info.LatestAttempt
		refreshAttempts = d.applyTaskStatus(ev, p)
		if status != d.info.Status || latest != d.info.LatestAttempt {
			s.invalidateList()
			for i := range s.listPage.Items {
				if sameTask(s.listPage.Items[i], d.info) {
					s.listPage.Items[i] = d.info
					break
				}
			}
		}
	case controlruntime.SubAgentOutput:
		d.applyLiveOutput(p)
	case controlruntime.ToolPayload:
		d.applyTaskTool(ev, p)
	}
	if refreshAttempts {
		return tea.Batch(listen, m.scheduleTaskFrame(), m.loadTasks(), m.loadTaskAttempts())
	}
	return tea.Batch(listen, m.scheduleTaskFrame())
}

func (m *Model) refreshTaskDetailInfo(item controlruntime.SubagentSummary) tea.Cmd {
	d := m.overlay.detail
	followLatest := d.isLatestAttempt() && d.follow && d.showingOverview()
	if current := item.CurrentAttempt(); d.attempt == nil && !d.info.Recorded && current != nil {
		// Bind the first identified execution without losing live tool events.
		d.attempt = current
		d.resetHistoryRequest()
	}
	if d.acceptSummary(item) && (followLatest || d.attempt == nil && item.AwaitingAttempt()) {
		return m.selectTaskAttempt(item.CurrentAttempt())
	}
	if d.isLatestAttempt() && (d.follow || d.process != nil) {
		m.rebuildTaskDetail()
		return m.refreshTaskInspector()
	}
	return nil
}

func (m *Model) shouldRefreshTaskList(now time.Time) bool {
	s := m.overlay
	if s == nil || !s.open || s.listLoading {
		return false
	}
	elapsed := now.Sub(s.listQueriedAt)
	if !s.listLoaded || (s.listDirty && elapsed >= taskPollInterval) {
		return true
	}
	interval := IdleResyncInterval
	if m.Busy {
		interval = ActiveResyncInterval
	}
	return elapsed >= interval
}
