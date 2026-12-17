package tui

import (
	"fmt"
	"maps"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/components/block"
	"nekocode/client/tui/components/processing"
	"nekocode/client/tui/internal/taskpanel"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/api"
)

func (m *Model) toggleTasks() tea.Cmd {
	if m.tasks.IsOpen() {
		m.closeTasks()
		return nil
	}
	if m.tasks == nil {
		m.tasks = &taskpanel.Model{
			ShowInfo:  m.showInfo,
			Spin:      func() { m.handleSpinnerTick(spinner.TickMsg{}) },
			Action:    m.openTaskAction,
			OpenInbox: func(session string) tea.Cmd { return m.openInbox(session, "") },
			OpenActivity: func(row protocol.ShellProcess) tea.Cmd {
				cmd := m.openActivity()
				if cmd != nil {
					m.panel.Activity.Origin = &row
					m.closeTasks()
				}
				return cmd
			},
			GroupTitle: m.boardGroupTitle,
			Confirm:    m.confirmDeletion,
		}
		m.tasks.SetLanguage(m.language)
	}
	m.tasks.Runtime = m.Runtime
	m.tasks.DisplayedSession = m.displayedSession
	m.tasks.Resize(m.commandPanelSize())
	cmd := m.tasks.Open()
	if m.tasks.IsOpen() {
		m.Messages.SetRenderingSuspended(true)
	}
	return cmd
}

func (m *Model) boardGroupTitle(session, id string) string {
	if m.board.session == session {
		for i, g := range m.board.groups {
			if g.id == id {
				if g.title != "" {
					return g.title
				}
				return fmt.Sprintf(m.language.Text("第 %d 组", "Group %d"), i+1)
			}
		}
	}
	return ""
}

func (m *Model) closeTasks() {
	if m.tasks == nil {
		return
	}
	m.tasks.Close()
	m.resumeConversation()
}

func (m *Model) resumeConversation() {
	m.board.dirty = true
	m.Messages.SetRenderingSuspended(false)
}

func (m *Model) handleTaskKey(key tea.KeyPressMsg) tea.Cmd {
	cmd := m.tasks.Key(key)
	if !m.tasks.IsOpen() {
		m.resumeConversation()
	}
	return cmd
}

func (m *Model) handleTaskMessage(msg tea.Msg) (bool, tea.Cmd) {
	if m.tasks == nil {
		return false, nil
	}
	if ev, ok := msg.(runtimeEventMsg); ok {
		msg = ev.event
	}
	m.tasks.Busy = m.state != stateReady
	m.tasks.DisplayedSession = m.displayedSession
	return m.tasks.Update(msg)
}

// observeTaskLifecycle refreshes task views and reports whether the event
// belongs in the foreground UI. Only worker interactions cross that boundary.
func (m *Model) observeTaskLifecycle(ev controlruntime.Event) bool {
	background := ev.RunID.IsBackground()
	trackSummary := !background && taskpanel.CanObserve(m.Runtime)
	forward := !background
	switch ev.Type {
	case controlruntime.EventRunDone, controlruntime.EventRunFailed, controlruntime.EventRunCancelled:
		if trackSummary {
			m.markTaskViewsDirty()
			m.syncTaskSummary(ev.RunID)
		} else {
			m.board.dirty = true
		}
		return forward
	case controlruntime.EventApprovalRequested, controlruntime.EventApprovalResolved, controlruntime.EventQuestionRequested, controlruntime.EventQuestionResolved:
		forward = true
		m.markTaskViewsDirty()
	case controlruntime.EventSubAgentStarted, controlruntime.EventSubAgentUpdated, controlruntime.EventSubAgentEnded:
		// A resumed task's start event may have been dropped. Refresh even
		// when a late update cannot change the foreground counts.
		m.markTaskViewsDirty()
		if p, ok := ev.Payload.(controlruntime.SubAgentPayload); ok && !background && p.ID != "" {
			switch {
			case trackSummary:
				m.updateTaskState(ev.Type, p)
			case ev.Type == controlruntime.EventSubAgentEnded:
				m.Messages.RemoveSubAgent(p.ID)
			case ev.Type == controlruntime.EventSubAgentStarted && !protocol.TaskQueued(p.Status):
				m.Messages.AddSubAgent(p.ID, p.Profile, p.Color)
			}
		}
	}
	// The main event stream is lossy. Reconcile periodically and at termination.
	if trackSummary && ev.Type != controlruntime.EventRunStarted && ev.RunID != "" && time.Since(m.taskSummarySyncedAt) >= taskpanel.ActiveResyncInterval {
		m.syncTaskSummary(ev.RunID)
	}
	return forward
}

func (m *Model) markTaskViewsDirty() {
	m.board.dirty = true
	m.tasks.MarkDirty()
}

func (m *Model) updateTaskState(kind controlruntime.EventType, p controlruntime.SubAgentPayload) {
	previous := m.taskStates[p.ID]
	status, ok := taskpanel.EventStatus(previous.Status, kind, p)
	if !ok {
		return
	}
	child := protocol.TaskObservation{ID: p.ID, Status: status, AttemptID: p.AttemptID, AttemptSeq: p.AttemptSeq}
	if m.setTaskState(child) {
		m.updateTaskSummary()
	}
}

func (m *Model) setTaskState(child protocol.TaskObservation) bool {
	if m.taskStates == nil {
		m.taskStates = make(map[string]protocol.TaskObservation)
	}
	prev := m.taskStates[child.ID]
	child = api.LatestTask(prev, child)
	if child == prev {
		return false
	}
	m.taskStates[child.ID] = child
	return true
}

func (m *Model) taskSummary() string {
	counts := m.taskCountText()
	if counts == "" {
		return ""
	}
	return m.language.Text("子任务", "Subtasks") + " · " + block.LocalizeTaskCounts(counts, m.language)
}

// Use the same count labels as the runtime's saved subtask summaries.
func (m *Model) taskCountText() string {
	return api.TaskCounts(maps.Values(m.taskStates))
}

func (m *Model) syncTaskSummary(id controlruntime.RunID) {
	reader, ok := m.Runtime.(interface {
		LookupRun(controlruntime.RunID) (controlruntime.RunSnapshot, bool)
	})
	if !ok || id == "" {
		return
	}
	snapshot, ok := reader.LookupRun(id)
	if !ok {
		return
	}
	m.taskSummarySyncedAt = time.Now()
	m.taskStates = make(map[string]protocol.TaskObservation, len(snapshot.SubAgents))
	for _, task := range snapshot.SubAgents {
		m.setTaskState(protocol.TaskObservation{ID: task.ID, Status: task.Status, AttemptID: task.AttemptID, AttemptSeq: task.AttemptSeq})
	}
	m.updateTaskSummary()
}

func (m *Model) updateTaskSummary() {
	m.Messages.UpdateProcessing(func(item *processing.ProcessingItem) {
		summary := m.taskSummary()
		if summary != "" {
			summary += " · Ctrl+G"
		}
		item.SetSubagentSummary(summary)
	})
}
