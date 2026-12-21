package tui

import (
	"errors"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/components/message"
	"nekocode/client/tui/internal/commandpanel"
	"nekocode/client/tui/internal/history"
	"nekocode/internal/i18n"
	controlruntime "nekocode/runtime"
)

type sessionLoad struct {
	generation uint64
	active     bool
	started    time.Time
	label      string
	waitForRun bool
	phase      string
	done       *doneMsg
	notices    []message.ChatMessage
}

type sessionLoadedMsg struct {
	history.Window
	generation uint64
	status     runtimeViewStatus
}

// Projection and initial layout may read large tool histories. Neither may
// run inside Update: doing so freezes the spinner and keyboard handling.
func (m *Model) loadSessionMessages() tea.Cmd {
	sessionID := m.Runtime.CurrentSessionID()
	if p := m.panel; p != nil && p.Activity != nil && p.Activity.Session != sessionID {
		p.Activity.StopLoad()
		m.panel = nil
	}
	// A completed run waiting for the previous projection must never be applied
	// to another session. Loading alone also must not masquerade as a live run.
	if m.load.done != nil || (m.load.active && !m.load.waitForRun) {
		m.transitionTo(stateReady)
	}
	m.load.done = nil
	m.clearQueue()
	m.load.notices = nil
	m.load.active = false
	m.history = history.Model{}
	return m.loadSessionWindowFor(sessionID, 0, 0, 0)
}

func (m *Model) loadSessionWindow(before, pageIndex int) tea.Cmd {
	return m.loadSessionWindowFor(m.displayedSession, before, pageIndex, 0)
}

func (m *Model) loadSessionWindowFor(sessionID string, before, pageIndex, scrollLines int) tea.Cmd {
	m.load.generation++
	m.load.started = time.Now()
	m.load.label = phaseSessionLoading
	if pageIndex > m.history.Page {
		m.load.label = "正在加载更早消息…"
	} else if pageIndex < m.history.Page {
		m.load.label = "正在加载较新消息…"
	}
	if !m.load.active {
		m.load.notices = nil
		m.load.waitForRun = m.state == stateProcessing ||
			(m.state.prompting() && m.preConfirmState == stateProcessing)
		m.load.phase = m.processingPhase
	}
	m.load.active = true
	if m.state == stateReady {
		m.transitionTo(stateProcessing)
	}
	m.setPhase(phaseSessionLoading)
	m.Messages.SetProcessingStatus(phaseSessionLoading)
	// Capture only this request's input. Workers must not read the live Model.
	rt, language := m.Runtime, m.language
	request := sessionLoadedMsg{generation: m.load.generation,
		Window: m.history.Request(sessionID, before, pageIndex, scrollLines, m.Messages.Width(), m.Messages.Height())}
	return func() tea.Msg {
		return request.prepare(rt, language)
	}
}

func (load sessionLoadedMsg) prepare(rt RuntimeClient, language i18n.Language) (result sessionLoadedMsg) {
	defer func() {
		if failure := recover(); failure != nil {
			load.Err = fmt.Errorf("加载会话失败：%v", failure)
			result = load
		}
	}()

	load.Read(rt, language)
	if load.Err == nil && !load.StaleSession {
		load.status = readRuntimeViewStatus(rt)
	}
	return load
}

func (m *Model) applySessionLoaded(msg sessionLoadedMsg) tea.Cmd {
	if msg.generation != m.load.generation {
		return nil
	}
	if msg.SessionID != m.Runtime.CurrentSessionID() {
		// Page cursors, queued input and pending turn overlays belong to the old conversation.
		return m.loadSessionMessages()
	}
	resized := msg.Width != m.Messages.Width() || msg.Height != m.Messages.Height()
	if msg.Err == nil && (resized || m.history.Stale(msg.Window)) {
		// A changed selection, run footer or viewport invalidates the projection.
		return m.loadSessionWindowFor(msg.SessionID, msg.RequestBefore, msg.PageIndex, msg.ScrollLines)
	}
	m.load.active = false
	if msg.Err != nil {
		if len(m.queue.items) > 0 && !m.queue.managing {
			m.queue.selected = 0
			m.queue.managing = true
		}
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: msg.Err.Error()})
	} else {
		m.replaceSessionWindow(msg)
		m.applyRuntimeViewStatus(msg.status)
	}
	notices := m.load.notices
	m.load.notices = nil
	if m.load.waitForRun && m.processingPhase == phaseSessionLoading {
		phase := m.load.phase
		if phase == "" || phase == PhaseReady || phase == phaseSessionLoading {
			phase = PhaseWaiting
		}
		m.setPhase(phase)
		m.Messages.SetProcessingStatus(phase)
	}
	done := m.load.done
	m.load.done = nil
	var completion tea.Cmd
	if done != nil {
		completion = m.handleDone(*done)
		if m.load.active {
			// Completion can immediately refresh a stale window again. Carry
			// newly delivered notices through that replacement as well.
			m.load.notices = append(m.load.notices, notices...)
			return completion
		}
	} else if !m.load.waitForRun {
		m.foregroundReady()
	}
	if completion != nil {
		return completion
	}
	return loadWorkspaceChanges(m.Runtime)
}

func (m *Model) replaceSessionWindow(msg sessionLoadedMsg) {
	previous := m.Messages
	preserveViewport := m.history.Paging && !previous.Follow && msg.PageIndex == m.history.Page && msg.Raw.Before == m.history.Before
	if !m.history.Accept(msg.Window) {
		m.Messages.MarkHistoryStart()
		return
	}
	anchorIndex, anchorLine := previous.ViewportAnchor()
	if m.load.waitForRun {
		msg.Messages.MoveProcessingFrom(previous)
	}
	m.Messages = msg.Messages
	m.Messages.SetLanguage(m.language)
	m.displayedSession = msg.SessionID

	for _, notice := range m.load.notices {
		m.Messages.AddMessage(notice)
	}
	m.Messages.SetHistoryPageHandler(m.requestHistoryPage)
	if msg.ScrollLines != 0 {
		m.Messages.ContinueHistoryScroll(previous, msg.ScrollLines)
	}
	if preserveViewport {
		m.Messages.RestoreViewportAnchor(anchorIndex, anchorLine)
		m.Messages.SetFollow(false)
	}
}

func (m *Model) requestHistoryPage(lines int) tea.Cmd {
	if m.load.active || m.state == stateProcessing {
		return nil
	}
	before, target, ok := m.history.Target(lines)
	if !ok {
		return nil
	}
	// Appending the loading indicator must not move the reading position.
	m.Messages.SetFollow(false)
	load := m.loadSessionWindowFor(m.displayedSession, before, target, lines)
	return tea.Batch(spinnerTick(), load)
}

func (m *Model) requestSessionDelete() bool {
	if !m.inSessionMenu() {
		return false
	}
	deleter, ok := m.Runtime.(commandpanel.SessionDeleter)
	if !ok {
		return false
	}
	selected, ok := m.Suggestions.Selected()
	if !ok {
		return false
	}
	if selected.Key == "" {
		return false
	}
	sessionID := selected.Key
	menuInput := m.picker.Page
	m.Suggestions.Hide()
	m.confirmDeletion(
		m.language.Text("删除会话", "Delete session"),
		fmt.Sprintf(m.language.Text("确定删除会话 %s？会话记录和检查点将被永久删除。仅回收未改动且未应用过补丁的工作树，保留的副本可用 /worktree prune 查看。", "Permanently delete session %s, its history and checkpoints? Only unchanged worktrees with no prior application will be reclaimed. Review retained copies with /worktree prune."), sessionID),
		m.language.Text("删除", "Delete"),
		func(confirmed bool) {
			if !confirmed {
				m.openCommandMenu(menuInput)
				return
			}
			err := deleter.DeleteSession(sessionID)
			m.openCommandMenu(menuInput)
			if err != nil {
				text := fmt.Sprintf(m.language.Text("删除会话 %s 失败：%v", "Could not delete session %s: %v"), sessionID, err)
				if sessionDeleteCommitted(err) {
					text = fmt.Sprintf(m.language.Text("会话 %s 已删除，但关联数据清理未完成：%v", "Session %s was deleted, but cleanup is incomplete: %v"), sessionID, err)
				}
				m.showCommandResult("/sessions", text)
			}
		},
	)
	return true
}

func (m *Model) confirmDeletion(title, body, label string, apply func(bool)) {
	m.preConfirmState = m.state
	m.state = stateConfirming
	m.ConfirmBar.SetDestructive(title, body, label, apply)
	m.resizeMessages()
}

func sessionDeleteCommitted(err error) bool {
	type committedMutation interface{ MutationCommitted() bool }
	var committed committedMutation
	return errors.As(err, &committed) && committed.MutationCommitted()
}

func (m *Model) onSessionChanged(ev controlruntime.Event) tea.Cmd {
	p, ok := ev.Payload.(controlruntime.SessionPayload)
	if !ok || (p.Reason != "new" && p.Reason != "resume" && p.Reason != "delete" && p.Reason != "rename") || (p.Reason == "delete" || p.Reason == "rename") && p.ChangedID == "" {
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: "会话变更事件格式无效，请检查运行时版本。"})
		return nil
	}
	if p.Reason == "rename" {
		m.refreshOpenSessionMenu()
		return nil
	}
	if p.Reason == "delete" && !p.CurrentChanged {
		if m.sessionName != nil && m.sessionName.id == p.ChangedID {
			m.closeSessionNameEditor()
		} else {
			m.refreshOpenSessionMenu()
		}
		return nil
	}
	m.sessionName = nil

	if p := m.panel; p != nil && p.Activity != nil {
		p.Activity.StopLoad()
	}
	if p := m.panel; p != nil && p.Title == "/btw" && p.Cancel != nil {
		p.Cancel()
	}
	m.panel, m.picker.CheckedAgent, m.commandNotice, m.noticeCopy = nil, nil, "", ""
	if m.commandRun != ev.RunID {
		m.runPanel = nil
	}
	m.closeSessionPickers()
	m.taskStates = nil
	m.taskSummarySyncedAt = time.Time{}
	if m.tasks != nil {
		m.tasks.Reset()
		m.resumeConversation()
	}
	cancelled := m.state == stateConfirming && !m.runtimePromptActive && m.ConfirmBar.IsDestructive()
	if cancelled {
		m.ConfirmBar.Respond(false, false)
		m.ConfirmBar.Clear()
		m.finishPromptInput()
	}
	cmd := m.loadSessionMessages()
	if cancelled {
		text := "已切换会话，原会话的操作确认已取消。"
		m.load.notices = append(m.load.notices, message.ChatMessage{Role: "system", Content: text, RenderedContent: text})
	}
	return cmd
}
