package tui

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"nekocode/agent/mode"
	"nekocode/client/tui/components"
	"nekocode/client/tui/components/block"
	"nekocode/client/tui/components/message"
	"nekocode/client/tui/components/processing"
	"nekocode/client/tui/internal/commandpanel"
	"nekocode/client/tui/internal/taskpanel"
	"nekocode/client/tui/internal/transcript"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/api"
)

const (
	contentMarginV            = 2
	incompleteEvidenceMessage = "本次运行的记录不完整，部分操作无法核验。"
)

func (msg doneMsg) terminalNotice() message.ChatMessage {
	if msg.cancelled != "" {
		return message.ChatMessage{Role: "system", Content: msg.cancelled}
	}
	return message.ChatMessage{Role: "error", Content: fmt.Sprintf("Error: %v", msg.err)}
}

func (msg doneMsg) interrupted() bool { return msg.err != nil || msg.cancelled != "" }

func (m *Model) handleDone(msg doneMsg) tea.Cmd {
	if m.load.active {
		m.load.done = &msg
		return nil
	}
	m.Messages.SettleCompactions()
	if m.activeMode.ID != mode.SuperAgent {
		for id, child := range m.taskStates {
			if protocol.TaskActive(child.Status) {
				child.Status = "interrupted"
				m.taskStates[id] = child
			}
		}
	}
	finalBlocks := block.FilterFinalBlocks(m.Messages.ProcessingBlocks())
	if counts := m.taskCountText(); counts != "" {
		finalBlocks = append(finalBlocks, block.ContentBlock{Type: block.BlockSubtaskSummary, Content: counts, Done: true})
	}

	// Use msg.content (the final chat output) as primary rendered content.
	// AccumulatedText() may include intermediate turn text when Stop hooks
	// trigger additional agent loops, so fall back to it only when final output
	// is empty.
	accumulated := strings.TrimSpace(msg.content)
	if accumulated == "" {
		accumulated = strings.TrimSpace(m.Messages.AccumulatedText())
	}
	m.activeMode, m.activeModeOneShot = mode.Snapshot{}, false
	m.finishForeground(msg.runID)
	var telemetry *controlruntime.MetricsSnapshot
	if msg.metrics.HasTurnUsage() {
		telemetry = &msg.metrics
	}

	hasReply := accumulated != "" || len(finalBlocks) > 0
	if hasReply {
		role := controlruntime.DisplayMessage{Role: "assistant"}
		if source, ok := m.Runtime.(interface{ CurrentAssistantRole() (string, string) }); ok {
			role.RoleID, role.RoleDisplayName = source.CurrentAssistantRole()
		}
		assistant := message.ChatMessage{
			Role:            "assistant",
			Title:           transcript.RoleLabel(role),
			Content:         msg.content,
			RenderedContent: accumulated,
			Blocks:          finalBlocks,
		}
		if !msg.interrupted() {
			assistant.Telemetry = telemetry
			if telemetry == nil && msg.metrics.Duration != "" {
				assistant.Footer = "Duration: " + msg.metrics.Duration
			}
			m.history.Retain(assistant)
		}
		m.Messages.AddMessage(assistant)
	}
	if msg.interrupted() {
		m.Messages.AddMessage(msg.terminalNotice())
	}
	if telemetry != nil && (!hasReply || msg.interrupted()) {
		m.Messages.AddMessage(message.ChatMessage{Role: "telemetry", Telemetry: telemetry})
	}
	if msg.evidenceIncomplete {
		m.Messages.AddMessage(message.ChatMessage{Role: "system", Content: incompleteEvidenceMessage})
	}

	m.refreshRuntimeStatus()
	if m.Messages.Follow {
		m.Messages.GotoBottom()
	}
	if msg.interrupted() || msg.evidenceIncomplete {
		// Keep the live error or evidence warning visible; it may not exist in conversation history.
		return loadWorkspaceChanges(m.Runtime)
	}
	return m.refreshCompletedHistory(telemetry)
}

func (m *Model) refreshCompletedHistory(telemetry *controlruntime.MetricsSnapshot) tea.Cmd {
	refresh := m.history.Paging && m.history.Dirty
	m.history.Dirty = false
	if refresh {
		m.history.Telemetry = telemetry
		return tea.Batch(loadWorkspaceChanges(m.Runtime), m.loadSessionWindow(0, 0))
	}
	return loadWorkspaceChanges(m.Runtime)
}

func (m *Model) handleSpinnerTick(msg spinner.TickMsg) tea.Cmd {
	m.Spinner, _ = m.Spinner.Update(msg)
	if m.tasks.IsOpen() {
		m.tasks.SetSpinner(m.Spinner.View())
	}
	if m.state.prompting() {
		m.Messages.SetSpinnerView("")
		return nil
	}

	if m.state == stateProcessing {
		elapsed := time.Since(m.processingStart)
		statusText := fmt.Sprintf("%s (%.1fs)", m.processingPhase, elapsed.Seconds())
		spinnerView := m.Spinner.View()
		m.Messages.UpdateProcessing(func(p *processing.ProcessingItem) {
			p.SetSpinnerView(spinnerView)
			p.SetStatusText(statusText)
			if m.processingPhase != phaseCompacting {
				p.SetCompactCount(m.metrics.CompactCount)
			}
		})
		return spinnerTick()
	}

	return nil
}

func spinnerTick() tea.Cmd {
	return func() tea.Msg {
		time.Sleep(100 * time.Millisecond)
		return spinner.TickMsg{}
	}
}

func (m *Model) handleRuntimeEvent(ev controlruntime.Event) (cmd tea.Cmd) {
	defer func() {
		// Lifecycle changes should refresh an open overlay immediately rather
		// than depending on its polling timer. In-flight reads retain dirty.
		if refresh := m.tasks.Refresh(); refresh != nil {
			cmd = tea.Batch(cmd, refresh)
		}
	}()
	if !m.observeTaskLifecycle(ev) {
		return nil
	}
	switch ev.Type {
	case controlruntime.EventInteractionModeChanged:
		if m.sessionName == nil {
			m.closeSessionPickers()
		}
		m.refreshRuntimeStatus()
	case controlruntime.EventCompaction:
		if p, ok := ev.Payload.(controlruntime.CompactionPayload); ok {
			m.Messages.UpdateCompaction(p)
		}
	case controlruntime.EventInputAccepted:
		return m.onInputAccepted(ev)
	case controlruntime.EventSystemMessage:
		return m.onSystemMessage(ev)
	case controlruntime.EventRunStarted:
		return m.onRunStarted(ev)
	case controlruntime.EventAssistantDelta:
		if p, ok := ev.Payload.(controlruntime.DeltaPayload); ok {
			m.Messages.ProcessStreamText(p.Delta)
		}
	case controlruntime.EventAssistantReset:
		m.Messages.DiscardStreamText()
	case controlruntime.EventReasoningDelta:
		if p, ok := ev.Payload.(controlruntime.DeltaPayload); ok {
			m.Messages.ProcessThinkingText(p.Delta)
		}
	case controlruntime.EventPhaseChanged:
		if p, ok := ev.Payload.(controlruntime.PhasePayload); ok {
			m.setPhase(p.Phase)
		}
	case controlruntime.EventMetricsUpdated:
		if metrics, ok := ev.Payload.(controlruntime.MetricsSnapshot); ok {
			m.metrics = metrics
			m.Messages.UpdateProcessing(func(p *processing.ProcessingItem) {
				p.SetLiveOutputTokens(metrics.TurnCompletion)
			})
		}
	case controlruntime.EventTodosUpdated:
		if items, ok := ev.Payload.([]controlruntime.TodoItem); ok {
			m.Messages.SetTodos(items)
			if p := m.panel; p != nil && p.Title == "/todos" {
				if out, status, err := m.executeInteractiveCommand("/todos", m.displayedSession); err == nil && status == controlruntime.LocalCommandExecuted {
					offset := p.Body.YOffset()
					p.SetContent(out)
					p.Body.SetYOffset(offset)
				}
			}
		}
	case controlruntime.EventToolStarted, controlruntime.EventToolBlocked, controlruntime.EventToolPreview, controlruntime.EventToolCompleted:
		m.applyRuntimeToolEvent(ev)
	case controlruntime.EventApprovalRequested:
		if p, ok := ev.Payload.(controlruntime.ApprovalView); ok {
			m.enqueueRuntimePrompt(runtimePrompt{runID: ev.RunID, approval: &p})
		}
	case controlruntime.EventApprovalResolved:
		if p, ok := ev.Payload.(controlruntime.ApprovalView); ok {
			m.resolveRuntimePrompt(p.ID, true)
		}
	case controlruntime.EventQuestionRequested:
		if p, ok := ev.Payload.(controlruntime.QuestionView); ok {
			m.enqueueRuntimePrompt(runtimePrompt{runID: ev.RunID, question: &p})
		}
	case controlruntime.EventQuestionResolved:
		if p, ok := ev.Payload.(controlruntime.QuestionView); ok {
			m.resolveRuntimePrompt(p.ID, false)
		}
	case controlruntime.EventRunDone, controlruntime.EventRunCancelled, controlruntime.EventRunFailed:
		return m.finishRuntimeRun(ev)
	case controlruntime.EventSessionChanged:
		return m.onSessionChanged(ev)
	case controlruntime.EventConnectorStatus:
		if p, ok := ev.Payload.(controlruntime.ConnectorStatusPayload); ok && p.Message != "" {
			m.noticeCopy = ""
			m.commandNotice = components.CleanText(strings.Join(strings.Fields(p.Name+" · "+p.Message), " "))
		}
	}
	return nil
}

func (m *Model) finishRuntimeRun(ev controlruntime.Event) tea.Cmd {
	payload, _ := ev.Payload.(controlruntime.RunResult)
	done := doneMsg{runID: ev.RunID, evidenceIncomplete: payload.EvidenceIncomplete}
	control := m.runPanel != nil && m.commandRun == ev.RunID
	if control {
		if ev.Type != controlruntime.EventRunDone {
			reason := payload.Error
			if reason == "" {
				reason = string(ev.Type)
			}
			m.commandReply(reason)
		} else if m.runPanel.Busy && m.panel == m.runPanel {
			m.returnFromPanel(m.runPanel)
		}
		m.runPanel = nil
	} else {
		done.content, done.metrics = payload.Output, m.metrics
		switch ev.Type {
		case controlruntime.EventRunFailed:
			if payload.Error == "" {
				payload.Error = "run failed"
			}
			done.err = errors.New(payload.Error)
		case controlruntime.EventRunCancelled:
			done.cancelled = m.language.Text("本轮已取消。", "Run cancelled.")
			if m.escapeRequested {
				done.cancelled = m.language.Text("终端收到 Esc，本轮已停止。", "The terminal received Esc and stopped this run.")
			}
			if payload.Error != "" && payload.Error != "cancelled" {
				done.cancelled += " " + components.SingleLine(payload.Error)
			}
		}
	}
	m.finishQueuedInput(ev)
	wait := m.waitQueuedTurn(ev.RunID)
	return tea.Batch(m.handleDone(done), wait)
}

func (m *Model) onInputAccepted(ev controlruntime.Event) tea.Cmd {
	if ev.RunID == m.commandRun {
		if m.panel == m.runPanel {
			m.panel = nil
		}
		m.runPanel = nil
	}
	m.history.Dirty = true
	if p, ok := ev.Payload.(controlruntime.MessagePayload); ok {
		if !p.Steering && p.Source.Kind == "tui" && m.queue.awaitingRun == ev.RunID {
			m.queue.awaiting = nil
			m.queue.awaitingRun = ""
		}
		m.showRunMode(p)
		m.history.Input = p.Content
		title := ""
		if p.Source.Kind != "" && p.Source.Kind != "tui" {
			title = "You · " + p.Source.Kind
			if p.Sender.Display != "" {
				title += " " + p.Sender.Display
			} else if p.Sender.Username != "" {
				title += " @" + p.Sender.Username
			}
		}
		role := "user"
		if p.Source.Kind == "task_completion" {
			role = "system"
			title = ""
			// The coordinator input is a hidden runtime event in durable
			// history, not a visible user turn. Reconcile its answer by the
			// raw sequence range instead of looking for this display notice.
			m.history.Input = ""
		}
		m.Messages.AddMessage(message.ChatMessage{Role: role, Title: title, Content: p.Content})
		if p.Steering {
			m.Messages.UpdateProcessing((*processing.ProcessingItem).ClearStreams)
		} else {
			m.Messages.ClearProcessing()
		}
		m.Messages.GotoBottom()
	}
	return nil
}

func (m *Model) onSystemMessage(ev controlruntime.Event) tea.Cmd {
	if ev.Source.Kind == "mcp" {
		if p, ok := ev.Payload.(controlruntime.MessagePayload); ok {
			m.mcpNotice(ev.Source.ID, p.Content)
		}
		return nil
	}
	var clipboard tea.Cmd
	if p, ok := ev.Payload.(controlruntime.MessagePayload); ok && strings.TrimSpace(p.Content) != "" && !m.Messages.IsDuplicateCompactionResponse(p.Content) {
		if m.runPanel != nil && ev.RunID == m.commandRun && (ev.Source.Kind == "bot" || ev.Source.Kind == "runtime") {
			m.commandReply(p.Content)
			m.refreshRuntimeStatus()
			return nil
		}
		notice := message.ChatMessage{
			Role:            "system",
			Content:         p.Content,
			RenderedContent: p.Content,
		}
		m.Messages.AddMessage(notice)
		if m.load.active {
			m.load.notices = append(m.load.notices, notice)
		}
		if url := message.LastBareURL(p.Content); url != "" {
			clipboard = tea.SetClipboard(url)
		}
	}
	m.refreshRuntimeStatus()
	return clipboard
}

func (m *Model) onRunStarted(ev controlruntime.Event) tea.Cmd {
	m.escapeRequested = false
	// The first TUI run assigns an ID to the initially empty conversation.
	if ev.Source.Kind == "tui" && m.displayedSession == "" && !m.load.active {
		m.displayedSession = ev.SessionID
	}
	if m.sessionName != nil || m.picker.Mode {
		m.sessionName = nil
		m.closeSessionPickers()
	}
	m.activeMode, m.activeModeOneShot = mode.Snapshot{}, false
	super := false
	if source, ok := m.Runtime.(modeRuntime); ok {
		super = source.InteractionMode().Selected == mode.SuperAgent
	}
	if !super {
		m.taskStates = nil
	}
	m.taskSummarySyncedAt = time.Time{}
	reloadHistory := m.load.active && m.load.done != nil
	if reloadHistory {
		// A deferred terminal event belongs to the previous run. Never
		// apply it to the new run when an old history worker finishes.
		if m.load.done.interrupted() {
			notice := m.load.done.terminalNotice()
			m.Messages.AddMessage(notice)
			m.load.notices = append(m.load.notices, notice)
		}
		if m.load.done.evidenceIncomplete {
			notice := message.ChatMessage{Role: "system", Content: incompleteEvidenceMessage}
			m.Messages.AddMessage(notice)
			m.load.notices = append(m.load.notices, notice)
		}
		m.finishForeground(m.load.done.runID)
		m.load.done = nil
		m.load.phase = PhaseWaiting
	}
	m.history.Dirty = false
	if m.load.active {
		m.load.waitForRun = true
	}
	if m.state != stateProcessing {
		m.transitionTo(stateProcessing)
	}
	m.Messages.UpdateProcessing(func(item *processing.ProcessingItem) {
		item.SetSubagentSummary("")
		item.SetLiveOutputTokens(0)
	})
	m.metrics = controlruntime.MetricsSnapshot{}
	// A retained footer belongs to the previous run. In-flight history can
	// already contain the new assistant, even if this run later fails.
	m.history.BeginTurn()
	if reloadHistory {
		return tea.Batch(spinnerTick(), m.loadSessionWindow(0, 0))
	}
	return spinnerTick()
}

func (m *Model) applyRuntimeToolEvent(ev controlruntime.Event) {
	p, ok := ev.Payload.(controlruntime.ToolPayload)
	if !ok || interactiveTool(p.ToolName) {
		return
	}
	if p.SubAgentID == "" && p.ToolName == "task" && taskpanel.CanObserve(m.Runtime) {
		// Keep delegation visible in activity; full results belong in task details.
		switch ev.Type {
		case controlruntime.EventToolStarted:
			m.Messages.ProcessToolBlock(transcript.LiveToolBlock(m.language, p.ToolName, p.CallID, p.DisplayArguments()))
		case controlruntime.EventToolCompleted, controlruntime.EventToolBlocked:
			failed := p.IsError || ev.Type == controlruntime.EventToolBlocked
			m.Messages.FinishToolCall(p.CallID, "", "", failed)
			child := p.Evidence.Task
			if child.ID != "" && m.setTaskState(child) {
				m.updateTaskSummary()
			}
			if detail := api.TaskResultBlock(child, p.CallID, p.Output, failed); detail.IsError {
				m.Messages.ProcessToolBlock(block.ContentBlock{Type: block.BlockTool, ToolName: detail.ToolName, CallID: detail.CallID, Content: detail.Content, Done: true, IsError: true})
			}
		}
		return
	}
	transcript.ApplyTool(m.Messages, m.language, ev.Type, p)
}

// Model work is identified by the runtime's input acknowledgement. Until then,
// a slash or skill command may return just validation or management output.
func (m *Model) trackCommand(id controlruntime.RunID, input string) {
	p := commandpanel.New(input)
	m.commandRun, m.runPanel = id, p
	if id == "" || p == nil {
		return
	}
	if isNoticeCommand(p.Title) {
		return
	}
	if strings.HasPrefix(p.Title, "$") {
		return
	}
	p.Busy = true
	m.panel = p
	if p.Title == "/index rebuild" {
		p.Body.SetContent(m.language.Text("正在重建项目索引…", "Rebuilding the project index…"))
	}
}

// A dismissed pending panel consumes only its own command's reply. Separate
// clients and goal notifications still use their ordinary conversation route.
func (m *Model) commandReply(text string) {
	p := m.runPanel
	p.SetContent(text)
	if p.Title == "/export" && filepath.IsAbs(p.Content) && !strings.Contains(p.Content, "\n") {
		m.showCopyNotice(m.language.Text("会话已导出", "Session exported"), p.Content)
		return
	}
	if strings.HasPrefix(p.Title, "$") && strings.HasPrefix(p.Content, "Loaded skill ") {
		if p.Selection != "" && commandpanel.CanOpenResultMenu(m.Input, "") && m.openCommandMenu(p.Parent) {
			m.Input.SetValue(p.Parent)
			m.Suggestions.SelectValue(p.Selection)
		} else {
			m.commandNotice = p.Content
		}
		return
	}
	if p.Title == "/a2a check" && p.Selection != "" && m.panel == p && commandpanel.CanOpenResultMenu(m.Input, "") && m.openCommandMenu(p.Parent) {
		m.panel = nil
		m.Input.SetValue(p.Parent)
		m.Suggestions.SelectValue(p.Selection)
		if m.Suggestions.SetSelectedDetail(p.Selection, p.Content) {
			m.picker.CheckedAgent = p
			return
		}
	}
	if m.showInlineCommandNotice(p.Title, p.Content) {
		if m.panel == p {
			m.panel = nil
		}
		return
	}
	if !p.Dismissed && (m.panel == nil || m.panel == p) {
		m.panel = p
	} else {
		m.commandNotice = p.Title + " · " + strings.Join(strings.Fields(p.Content), " ")
	}
}

func (m *Model) mcpNotice(server, content string) {
	if p := m.panel; p != nil && p.Parent == "/mcp" && p.Selection == server {
		p.SetContent(content)
		return
	}
	if url := message.LastBareURL(content); url != "" {
		m.noticeCopy = url
		m.commandNotice = server + m.language.Text(" 授权链接已就绪 · Ctrl+Y 复制", " authorization link ready · Ctrl+Y copy")
	} else {
		m.commandNotice = components.CleanText(content)
		m.noticeCopy = ""
	}
	if m.Suggestions.IsMenu() && strings.EqualFold(m.picker.Page, "/mcp") {
		m.refreshOpenSuggestions()
	}
}
