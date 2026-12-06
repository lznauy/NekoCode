// agent.go — 启动 agent 对话流程：startChat、startAgent。
package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"nekocode/interaction/tui/styles"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"nekocode/interaction"
	"nekocode/interaction/tui/components"
	"nekocode/interaction/tui/components/block"
	"nekocode/interaction/tui/components/message"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/util/i18n"

	tea "charm.land/bubbletea/v2"
)

type sessionSelectionReader interface {
	CurrentSessionID() string
}

type sessionRunRuntime interface {
	sessionSelectionReader
	StartRunIfCurrent(context.Context, string, controlruntime.Input) (controlruntime.RunID, error)
}

func (m *Model) startChat(value string, images []controlruntime.ImageAttachment) tea.Cmd {
	return m.startChatForSession(value, images, nil)
}

func (m *Model) startChatForSession(value string, images []controlruntime.ImageAttachment, sessionID *string) tea.Cmd {
	if sessionID == nil {
		sessionID = m.displayedSessionID()
	}
	submit := func() tea.Cmd { return m.submitForSession(value, images, sessionID) }
	if m.confirmCommand(value, sessionID, submit) {
		return nil
	}
	return submit()
}

func (m *Model) submitForSession(value string, images []controlruntime.ImageAttachment, sessionID *string) tea.Cmd {
	if handled, cmd := m.tryLocalCommandForSession(value, sessionID); handled {
		return cmd
	}
	if m.sessionHistoryPaging && m.sessionHistoryPage > 0 {
		if !m.enqueueDraft(m.menuSubmissionDraft(value, images), sessionID) {
			return nil
		}
		return m.loadSessionWindow(0, 0)
	}
	return m.beginChat(value, images, false, sessionID)
}

// A menu can submit its own text while the composer still owns other content.
// A nil override lets the caller transfer the full composer draft.
func (m *Model) menuSubmissionDraft(value string, images []controlruntime.ImageAttachment) *components.InputDraft {
	if len(images) == 0 && (value != m.Input.Value() || len(m.Input.ImageAttachments()) > 0) {
		return components.NewTextDraft(value)
	}
	return nil
}

func (m *Model) beginChat(value string, images []controlruntime.ImageAttachment, queued bool, sessionID *string) tea.Cmd {
	m.transitionTo(stateProcessing)
	m.Messages.SetSpinnerView(m.Spinner.View())
	status := PhaseWaiting
	if isCompactCommand(value) {
		status = phaseCompacting
	} else if fields := strings.Fields(value); len(fields) > 1 && fields[0] == "/sessions" {
		status = phaseSessionLoading
	}
	m.setPhase(status)
	m.Messages.SetProcessingStatus(status)
	source := controlruntime.SourceRef{Kind: "tui"}
	if queued {
		source.ID = queuedSourceID
	}
	input := controlruntime.Input{
		ScheduleGoalContinuations: true,
		EnsureSessionIdentity:     true,
		Source:                    source,
		Text:                      value,
		Images:                    images,
	}
	commandInput := m.Runtime.IsSlashCommand(value) || strings.HasPrefix(strings.TrimSpace(value), "$")
	ctx := protocol.WithCommandStatusDisplay(i18n.WithLanguage(context.Background(), m.language))
	var err error
	var id controlruntime.RunID
	if sessionID != nil {
		if scoped, ok := m.Runtime.(sessionRunRuntime); ok {
			id, err = scoped.StartRunIfCurrent(ctx, *sessionID, input)
		} else {
			err = fmt.Errorf("当前运行时不支持按会话发送排队消息，草稿已保留")
		}
	} else {
		id, err = m.Runtime.StartRun(ctx, input)
	}
	if err != nil {
		m.transitionTo(stateReady)
		if commandInput && m.showCommandResult(value, err.Error()) {
			return nil
		}
		m.Messages.AddMessage(message.ChatMessage{
			Role:    "error",
			Content: err.Error(),
		})
		return nil
	}
	if commandInput {
		m.trackCommand(id, value)
	}
	// Admission can assign the first draft its session ID before RunStarted
	// reaches the event loop. Bind subsequent drafts to that exact run.
	if id != "" && m.displayedSession == "" && !m.sessionLoading {
		if reader, ok := m.Runtime.(interface {
			LookupRun(controlruntime.RunID) (controlruntime.RunSnapshot, bool)
		}); ok {
			if run, found := reader.LookupRun(id); found {
				m.displayedSession = run.SessionID
			}
		}
	}
	m.queue.session = m.displayedSession
	m.queue.awaitingRun = id
	if queued {
		m.queue.awaiting = m.queue.items[0]
		return spinnerTick()
	}
	// Keep the submitted draft until input preparation acknowledges it.
	m.clipboardGeneration++
	m.queue.awaiting = m.menuSubmissionDraft(value, images)
	if m.queue.awaiting == nil {
		m.queue.awaiting = m.Input.CaptureDraft()
	}
	if len(images) > 0 || len(m.Input.ImageAttachments()) == 0 {
		m.Input.Reset()
		m.Input.SetSending(true)
	}
	return spinnerTick()
}

func (m *Model) finishLocalCommandInput(value string) {
	if len(m.Input.ImageAttachments()) == 0 {
		m.Input.Reset()
		return
	}
	if !settingCommand(value) {
		m.commandNotice = "图片未发送，草稿已保留。"
	}
}

func isCompactCommand(value string) bool {
	// The command ignores arguments, so any argumented form ("/compact now")
	// still routes to ForceCompact and still deserves the compacting phase.
	fields := strings.Fields(value)
	return len(fields) > 0 && fields[0] == "/compact"
}

// tryLocalCommand executes during-task-safe commands immediately, without a
// run lifecycle — the fork that keeps status queries and local toggles off
// the prompt FIFO. It reports whether the input was fully handled: either
// executed, or rejected because the command needs an idle runtime while a
// task is in progress. The returned command runs after the message lands
// (e.g. copying an emitted authorization link to the clipboard).
func (m *Model) tryLocalCommand(value string) (bool, tea.Cmd) {
	return m.tryLocalCommandForSession(value, m.displayedSessionID())
}

func (m *Model) tryLocalCommandForSession(value string, sessionID *string) (bool, tea.Cmd) {
	if source, ok := m.Runtime.(sessionSelectionReader); sessionID != nil && ok && source.CurrentSessionID() != *sessionID {
		m.commandNotice = "会话已切换，消息已保留在输入框中。"
		return true, nil
	}
	var cmd tea.Cmd
	handled := m.changeLanguage(value) || m.changeModelSetting(value)
	if !handled {
		handled, cmd = m.backgroundCommand(value, sessionID)
	}
	if !handled {
		handled, cmd = m.taskCommand(value)
	}
	if !handled {
		out, status, err := m.executeInteractiveCommand(value, sessionID)
		if err != nil {
			if !m.showCommandResult(value, err.Error()) {
				m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: err.Error()})
			}
			return true, nil
		}
		handled, cmd = m.showLocalCommandResult(value, out, status)
		if handled && status == controlruntime.LocalCommandRequiresIdle {
			// A menu action can differ from the text in the composer.
			// Keep the rejected command ready for retry or explicit queuing.
			if m.Input.Value() != value && len(m.Input.ImageAttachments()) == 0 {
				m.Input.SetValue(value)
				m.Input.SetCursorEnd()
			}
			return true, cmd
		}
	}
	if handled && !m.Suggestions.IsMenu() {
		m.finishLocalCommandInput(value)
	}
	return handled, cmd
}

func (m *Model) executeInteractiveCommand(value string, sessionID *string) (string, controlruntime.LocalCommandResult, error) {
	ctx := protocol.WithCommandStatusDisplay(i18n.WithLanguage(context.Background(), m.language))
	if scoped, ok := m.Runtime.(interface {
		ExecuteInteractiveCommandIfCurrent(context.Context, string, string) (string, controlruntime.LocalCommandResult, error)
	}); ok && sessionID != nil {
		return scoped.ExecuteInteractiveCommandIfCurrent(ctx, *sessionID, value)
	}
	out, status := m.Runtime.ExecuteLocalCommand(ctx, value)
	return out, status, nil
}

func (m *Model) showLocalCommandResult(value, out string, status controlruntime.LocalCommandResult) (bool, tea.Cmd) {
	switch status {
	case controlruntime.LocalCommandExecuted:
		if strings.TrimSpace(out) != "" {
			m.showCommandResult(value, out)
		} else if p := newCommandPanel(value); p != nil && (p.parent == "/mcp" || p.parent == "/a2a") && m.canOpenResultMenu(value) {
			if m.openCommandMenu(p.parent) {
				m.Input.SetValue(p.parent)
				m.Suggestions.SelectValue(p.selection)
			}
		}
		// Local commands emit no runtime events, so status fields they can
		// change (e.g. the permission mode) must be refreshed here.
		m.Input.SetPermissionMode(m.Runtime.PermissionMode())
		return true, nil
	case controlruntime.LocalCommandRequiresIdle:
		if m.state == stateProcessing {
			m.showCommandResult(value, m.language.Text("请在当前任务结束后执行此命令", "Wait for the current task to finish before running this command."))
			return true, nil
		}
	}
	return false, nil
}

func interactiveTool(toolName string) bool {
	return protocol.IsTodoTool(toolName) || toolName == "todo_write" || toolName == "question"
}

type completedTurn struct {
	retainedBytes int
	omitted       bool
	input         string
	after         int // last known raw sequence before the run
	before        int // first confirmed sequence of a later turn, exclusive
	assistant     message.ChatMessage
}

// Temporary output is a bounded fallback for providers that do not commit a turn.
// The normal transcript remains the source of durable, paginated history.
const maxTransientTurns = 32
const maxTransientBytes = 2 << 20

func (m *Model) retainCompletedTurn(assistant message.ChatMessage) {
	m.refreshTurn = nil
	if !m.sessionHistoryPaging {
		return
	}
	// A lightweight marker prevents this turn donating usage to an older
	// answer when its oversized output cannot be retained.
	m.refreshTurn = &completedTurn{omitted: true}
	encoded, err := json.Marshal(assistant)
	if err != nil {
		return
	}
	size := len(encoded) + len(m.turnInput) + 512
	if size > maxTransientBytes {
		return
	}
	turn := &completedTurn{input: m.turnInput, after: m.turnHistoryAfter, assistant: assistant, retainedBytes: size}
	turns := append(m.transientTurns, turn)
	total, start := 0, len(turns)
	for start > 0 && len(turns)-start < maxTransientTurns {
		size := turns[start-1].retainedBytes
		if total+size > maxTransientBytes {
			break
		}
		total += size
		start--
	}
	// Copy to release references to evicted answers and tool output.
	m.transientTurns = append([]*completedTurn(nil), turns[start:]...)
	m.refreshTurn = turn
}

type sessionLoadedMsg struct {
	sessionID     string
	staleSession  bool
	pendingTurns  []*completedTurn
	turn          *completedTurn
	telemetry     *controlruntime.MetricsSnapshot
	window        *controlruntime.SessionHistoryWindow
	pageIndex     int
	requestBefore int
	generation    uint64
	messages      *components.Messages
	status        runtimeViewStatus
	width, height int
	err           error
}

// Projection and initial layout may read large tool histories. Neither may
// run inside Update: doing so freezes the spinner and keyboard handling.
func (m *Model) loadSessionMessages() tea.Cmd {
	if p := m.panel; p != nil && p.activity != nil && p.activity.session != m.Runtime.(activitySource).CurrentSessionID() {
		p.activity.stopLoad()
		m.panel = nil
	}
	// A completed run waiting for the previous projection must never be applied
	// to another session. Loading alone also must not masquerade as a live run.
	if m.sessionLoadDone != nil || (m.sessionLoading && !m.sessionLoadWaitForRun) {
		m.transitionTo(stateReady)
	}
	m.sessionLoadDone = nil
	m.clearQueue()
	m.sessionLoadNotices = nil
	m.sessionLoading = false
	m.sessionHistoryDirty = false
	m.turnInput = ""
	m.turnHistoryAfter = 0
	m.refreshTelemetry = nil
	m.refreshTurn = nil
	m.transientTurns = nil
	m.sessionHistoryTotal = 0
	m.sessionHistoryCursors = []int{0}
	m.sessionHistoryPage = 0
	m.sessionHistoryPaging = false
	var id string
	if source, ok := m.Runtime.(sessionSelectionReader); ok {
		id = source.CurrentSessionID()
	}
	return m.loadSessionWindowFor(id, 0, 0)
}

func (m *Model) loadSessionWindow(before, pageIndex int) tea.Cmd {
	return m.loadSessionWindowFor(m.displayedSession, before, pageIndex)
}

func (m *Model) loadSessionWindowFor(sessionID string, before, pageIndex int) tea.Cmd {
	m.sessionLoadGeneration++
	m.sessionLoadStarted = time.Now()
	m.sessionLoadLabel = phaseSessionLoading
	if pageIndex > m.sessionHistoryPage {
		m.sessionLoadLabel = "正在加载更早消息…"
	} else if pageIndex < m.sessionHistoryPage {
		m.sessionLoadLabel = "正在加载较新消息…"
	}
	generation := m.sessionLoadGeneration
	if !m.sessionLoading {
		m.sessionLoadNotices = nil
		m.sessionLoadWaitForRun = m.state == stateProcessing ||
			((m.state == stateConfirming || m.state == stateQuestioning) && m.preConfirmState == stateProcessing)
		m.sessionLoadPhase = m.processingPhase
	}
	m.sessionLoading = true
	if m.state == stateReady {
		m.transitionTo(stateProcessing)
	}
	m.setPhase(phaseSessionLoading)
	m.Messages.SetProcessingStatus(phaseSessionLoading)
	rt, width, height, telemetry := m.Runtime, m.Messages.Width(), m.Messages.Height(), m.refreshTelemetry
	language := m.language
	turn := m.refreshTurn
	turns := append([]*completedTurn(nil), m.transientTurns...)
	// The snapshot belongs to the newest turn, never to an older history page.
	if before != 0 || pageIndex != 0 {
		telemetry = nil
		turn = nil
	}
	return func() (result tea.Msg) {
		loaded := sessionLoadedMsg{generation: generation, sessionID: sessionID, requestBefore: before, pageIndex: pageIndex, width: width, height: height}
		defer func() {
			if failure := recover(); failure != nil {
				loaded.err = fmt.Errorf("加载会话失败：%v", failure)
				result = loaded
			}
		}()
		source, scoped := rt.(sessionSelectionReader)
		if scoped && source.CurrentSessionID() != sessionID {
			loaded.staleSession = true
			return loaded
		}
		sty := styles.DefaultStyles()
		var prepared *components.Messages
		var pendingTurns []*completedTurn
		var window *controlruntime.SessionHistoryWindow
		limit := 100
		for {
			cursor := before
			var page controlruntime.SessionHistoryWindow
			for {
				var err error
				page, err = rt.SessionHistoryWindow(cursor, limit)
				if err != nil {
					loaded.err = err
					return loaded
				}
				if scoped && page.SessionID != nil && *page.SessionID != sessionID {
					loaded.staleSession = true
					return loaded
				}
				if len(page.Messages) > 0 || !page.HasMore {
					break
				}
				if page.Before < 1 || (cursor > 0 && page.Before >= cursor) {
					loaded.err = fmt.Errorf("history cursor did not advance")
					return loaded
				}
				cursor = page.Before
			}
			// Split the oldest two windows evenly when taking a full window
			// would leave a short first page (e.g. one record out of 201).
			// Read again at the new boundary so tool groups are projected there.
			half := page.End / 2
			if remaining := page.Before - 1; remaining > 0 && remaining < half && half < limit {
				limit = half
				continue
			}
			for _, msg := range page.Messages {
				if msg.Sequence <= 0 {
					loaded.err = fmt.Errorf("session history message is missing its sequence")
					return loaded
				}
			}
			history, pending := withCompletedTurns(page, turns, turn, telemetry)
			pendingTurns = pending
			prepared = components.NewMessages(width, height, &sty)
			prepared.SetLanguage(language)
			prepared.ReplaceHistoryWindow(history, page.Before, page.End, page.Total, page.HasMore, pageIndex > 0)
			if prepared.HistoryWindowBytes(history) <= 8<<20 || limit == 1 {
				window = &page
				break
			}
			limit = max(1, limit/2)
		}
		loaded.pendingTurns, loaded.turn, loaded.telemetry = pendingTurns, turn, telemetry
		loaded.messages, loaded.window, loaded.status = prepared, window, readRuntimeViewStatus(rt)
		return loaded
	}
}

func (m *Model) applySessionLoaded(msg sessionLoadedMsg) tea.Cmd {
	if msg.generation != m.sessionLoadGeneration {
		return nil
	}
	staleTelemetry := (msg.telemetry != nil && msg.telemetry != m.refreshTelemetry) ||
		(msg.turn != nil && msg.turn != m.refreshTurn)
	source, scoped := m.Runtime.(sessionSelectionReader)
	if scoped && msg.sessionID != source.CurrentSessionID() {
		// Page cursors, queued input and pending turn overlays belong to the old conversation.
		return m.loadSessionMessages()
	}
	resized := msg.width != m.Messages.Width() || msg.height != m.Messages.Height()
	if msg.err == nil && (staleTelemetry || resized || msg.staleSession) {
		// A changed selection, run footer or viewport invalidates the projection.
		return m.loadSessionWindowFor(msg.sessionID, msg.requestBefore, msg.pageIndex)
	}
	m.sessionLoading = false
	if msg.err != nil {
		if len(m.queue.items) > 0 && !m.queue.managing {
			m.queue.selected = 0
			m.queue.managing = true
		}
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: msg.err.Error()})
	} else {
		movingNewer := msg.pageIndex < m.sessionHistoryPage
		// Item indices are stable when refreshing the same raw window start.
		// Preserve an explicit reading position rather than re-enabling follow.
		preserveViewport := m.sessionHistoryPaging && msg.window != nil &&
			msg.pageIndex == m.sessionHistoryPage && msg.window.Before == m.sessionHistoryBefore && !m.Messages.Follow
		anchorIndex, anchorLine := m.Messages.ViewportAnchor()
		if m.sessionLoadWaitForRun {
			msg.messages.MoveProcessingFrom(m.Messages)
		}
		m.Messages = msg.messages
		m.Messages.SetLanguage(m.language)
		m.displayedSession = msg.sessionID
		m.transientTurns = msg.pendingTurns
		for _, notice := range m.sessionLoadNotices {
			m.Messages.AddMessage(notice)
		}
		if msg.window != nil {
			m.sessionHistoryPaging = true
			m.sessionHistoryPage = msg.pageIndex
			m.sessionHistoryBefore = msg.window.Before
			m.sessionHistoryTotal = msg.window.Total
			if msg.pageIndex == 0 {
				m.sessionHistoryCursors = []int{0}
			}
			m.Messages.SetHistoryPageHandler(m.requestHistoryPage)
			if movingNewer {
				m.Messages.ScrollToTop()
				m.Messages.SetFollow(false)
			}
		}
		if preserveViewport {
			m.Messages.RestoreViewportAnchor(anchorIndex, anchorLine)
			m.Messages.SetFollow(false)
		}
		m.applyRuntimeViewStatus(msg.status)
	}
	notices := m.sessionLoadNotices
	m.sessionLoadNotices = nil
	if m.sessionLoadWaitForRun && m.processingPhase == phaseSessionLoading {
		phase := m.sessionLoadPhase
		if phase == "" || phase == PhaseReady || phase == phaseSessionLoading {
			phase = PhaseWaiting
		}
		m.setPhase(phase)
		m.Messages.SetProcessingStatus(phase)
	}
	done := m.sessionLoadDone
	m.sessionLoadDone = nil
	var completion tea.Cmd
	if done != nil {
		completion = m.handleDone(*done)
		if m.sessionLoading {
			// Completion can immediately refresh a stale window again. Carry
			// newly delivered notices through that replacement as well.
			m.sessionLoadNotices = append(m.sessionLoadNotices, notices...)
			return completion
		}
	} else if !m.sessionLoadWaitForRun && m.state == stateProcessing {
		m.transitionTo(stateReady)
	}
	if completion != nil {
		return completion
	}
	return loadWorkspaceChanges(m.Runtime)
}

func (m *Model) requestHistoryPage(older bool) tea.Cmd {
	if m.sessionLoading || m.state == stateProcessing {
		return nil
	}
	target := m.sessionHistoryPage - 1
	if older {
		target = m.sessionHistoryPage + 1
		if target >= len(m.sessionHistoryCursors) {
			m.sessionHistoryCursors = append(m.sessionHistoryCursors, m.sessionHistoryBefore)
		}
	}
	if target < 0 || target >= len(m.sessionHistoryCursors) {
		return nil
	}
	load := m.loadSessionWindow(m.sessionHistoryCursors[target], target)
	return tea.Batch(spinnerTick(), load)
}

// Providers can return a visible failure without committing the turn. Merge
// those UI-only turns at their raw boundary, and retire only confirmed records.
func withCompletedTurns(page controlruntime.SessionHistoryWindow, turns []*completedTurn, current *completedTurn, telemetry *controlruntime.MetricsSnapshot) ([]message.ChatMessage, []*completedTurn) {
	history := restoredChatMessages(page.Messages)
	sequence := func(i int) int {
		if i >= len(page.Messages) {
			return page.End
		}
		return page.Messages[i].Sequence
	}
	currentQueued := false
	for _, turn := range turns {
		if turn == current {
			currentQueued = true
		}
	}
	if !currentQueued && (current == nil || !current.omitted) {
		history = withTurnTelemetry(history, telemetry)
	}
	usedInputs, usedAnswers := map[int]bool{}, map[int]bool{}
	pending := make([]bool, len(turns))
	positions := make([]int, len(turns))
	inputs := make([]int, len(turns))
	bounds := make([]int, len(turns))
	nextInput := 0
	for n := len(turns) - 1; n >= 0; n-- {
		turn := turns[n]
		limit := turn.before
		if nextInput > turn.after && (limit == 0 || nextInput < limit) {
			limit = nextInput
		}
		bounds[n] = limit
		inRange := func(i int) bool {
			seq := sequence(i)
			return seq > turn.after && (limit == 0 || seq < limit)
		}
		input, answer := -1, -1
		content := strings.TrimSpace(turn.assistant.RenderedContent)
		if content == "" {
			content = strings.TrimSpace(turn.assistant.Content)
		}
		if page.End > turn.after {
			if turn.input != "" {
				for i := len(history) - 1; i >= 0; i-- {
					if history[i].Role == "user" && !usedInputs[i] && inRange(i) && history[i].Content == turn.input {
						input = i
						break
					}
				}
			}
			start := input + 1
			if turn.input == "" || input >= 0 {
				for i := start; i < len(history); i++ {
					if history[i].Role == "user" && turn.input != "" {
						break
					}
					if history[i].Role == "assistant" && !usedAnswers[i] && inRange(i) && (content == "" || strings.Contains(history[i].Content, content)) {
						answer = i
					}
				}
			}
		}
		inputs[n] = input
		if input >= 0 {
			usedInputs[input] = true
			nextInput = sequence(input)
		}
		if answer >= 0 {
			usedAnswers[answer] = true
			if turn == current {
				history[answer].Telemetry = telemetry
			}
			continue
		}
		pending[n] = true
		positions[n] = -1
		anchor := turn.after
		if input >= 0 {
			anchor = sequence(input)
		}
		if anchor > page.End || (page.Before > 1 && anchor < page.Before) {
			continue
		}
		pos := len(history)
		if input >= 0 {
			for i := input + 1; i < len(history); i++ {
				if history[i].Role == "user" {
					pos = i
					break
				}
			}
		} else {
			for i := range history {
				if sequence(i) > turn.after {
					pos = i
					break
				}
			}
		}
		positions[n] = pos
	}
	insertions := make(map[int][]message.ChatMessage)
	var remaining []*completedTurn
	for n, turn := range turns {
		if !pending[n] {
			continue
		}
		if bounds[n] != turn.before {
			// Worker snapshots share these pointers with the UI. Preserve a
			// newly learned boundary by copying, never mutating the snapshot.
			bounded := *turn
			bounded.before = bounds[n]
			turn = &bounded
		}
		remaining = append(remaining, turn)
		if positions[n] < 0 {
			continue
		}
		pos := positions[n]
		if turn.input != "" && inputs[n] < 0 {
			insertions[pos] = append(insertions[pos], message.ChatMessage{Role: "user", Content: turn.input})
		}
		insertions[pos] = append(insertions[pos], turn.assistant)
	}
	out := make([]message.ChatMessage, 0, len(history)+len(remaining)*2)
	for i := 0; i <= len(history); i++ {
		out = append(out, insertions[i]...)
		if i < len(history) {
			out = append(out, history[i])
		}
	}
	return out, remaining
}

func withTurnTelemetry(history []message.ChatMessage, telemetry *controlruntime.MetricsSnapshot) []message.ChatMessage {
	if telemetry == nil {
		return history
	}
	for i := len(history) - 1; i >= 0; i-- {
		// An empty latest turn must not donate its usage to an older answer.
		if history[i].Role == "user" {
			break
		}
		if history[i].Role == "assistant" {
			history[i].Telemetry = telemetry
			return history
		}
	}
	return append(history, message.ChatMessage{Role: "telemetry", Telemetry: telemetry})
}

func historyRoleLabel(dm controlruntime.DisplayMessage) string {
	if dm.Role != "assistant" {
		return ""
	}
	if name := strings.TrimSpace(dm.RoleDisplayName); name != "" {
		return name
	}
	if dm.RoleID == "" {
		return "历史角色未知"
	}
	name := dm.RoleID[strings.LastIndexByte(dm.RoleID, '/')+1:]
	if name == "" {
		return dm.RoleID
	}
	if name == strings.ToLower(name) {
		r, size := utf8.DecodeRuneInString(name)
		return string(unicode.ToUpper(r)) + name[size:]
	}
	return name
}

func restoredChatMessages(history []controlruntime.DisplayMessage) []message.ChatMessage {
	messages := make([]message.ChatMessage, 0, len(history))
	for _, dm := range history {
		var blocks []block.ContentBlock
		for _, b := range dm.Blocks {
			if b.ToolName == "子任务" && (b.Summary || b.CallID == "" && b.Args == "") {
				blocks = append(blocks, block.ContentBlock{Type: block.BlockSubtaskSummary, Content: b.Content, Done: true})
				continue
			}
			blocks = append(blocks, block.ContentBlock{
				Type:       block.BlockTool,
				ToolName:   b.ToolName,
				ToolArgs:   interaction.ToolBrief(b.ToolName, b.Args),
				ToolAction: interaction.ToolAction(b.ToolName, b.Args),
				Content:    b.Content,
				Done:       true,
				IsError:    b.IsError,
			})
		}
		messages = append(messages, message.ChatMessage{
			Role:            dm.Role,
			Title:           historyRoleLabel(dm),
			Content:         dm.Content,
			Reasoning:       dm.Reasoning,
			RenderedContent: dm.Content,
			Blocks:          blocks,
		})
	}
	return messages
}
