// handlers.go — 按键处理 + 完成处理 + spinner tick + 调试日志。
package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"nekocode/interaction"
	"nekocode/interaction/tui/components"
	"nekocode/interaction/tui/components/block"
	"nekocode/interaction/tui/components/message"
	"nekocode/interaction/tui/components/processing"
	"nekocode/mode"
	controlruntime "nekocode/runtime"
	"nekocode/util/attachment"
	"nekocode/util/i18n"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
)

const (
	contentMarginV            = 2
	incompleteEvidenceMessage = "本次运行的记录不完整，部分操作无法核验。"
)

// --- done ---

func (m *Model) handleDone(msg doneMsg) tea.Cmd {
	if m.sessionLoading {
		m.sessionLoadDone = &msg
		return nil
	}
	// A foreground terminal event cannot dismiss prompts owned by workers.
	var remainingPrompts []runtimePrompt
	for _, p := range m.runtimePrompts {
		if p.survivesRun(msg.runID) {
			remainingPrompts = append(remainingPrompts, p)
		}
	}
	if len(remainingPrompts) > 0 {
		// Keep the active worker card intact: SetRequest would erase choices,
		// custom answers and cursor positions while the user is interacting.
		preserveActive := m.runtimePromptActive && m.runtimePrompts[0].survivesRun(msg.runID)
		confirm, question, modal := *m.ConfirmBar, *m.QuestionBar, m.state
		defer func() {
			m.runtimePrompts = remainingPrompts
			if preserveActive {
				*m.ConfirmBar, *m.QuestionBar = confirm, question
				m.runtimePromptActive = true
				m.preConfirmState = stateReady
				m.state = modal
				m.resizeMessages()
			} else {
				m.runtimePromptActive = false
				m.showRuntimePrompt()
			}
		}()
	}
	m.Messages.SettleCompactions()
	for id, status := range m.taskStates {
		if m.activeMode.ID == mode.SuperAgent {
			continue
		}
		if status == "running" || status == "queued" || status == "waiting_approval" || status == "waiting_question" {
			m.taskStates[id] = "interrupted"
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
	m.transitionTo(stateReady)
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
			Title:           historyRoleLabel(role),
			Content:         msg.content,
			RenderedContent: accumulated,
			Blocks:          finalBlocks,
		}
		if msg.err == nil {
			assistant.Telemetry = telemetry
			if telemetry == nil && msg.metrics.Duration != "" {
				assistant.Footer = "Duration: " + msg.metrics.Duration
			}
			m.retainCompletedTurn(assistant)
		}
		m.Messages.AddMessage(assistant)
	}
	if msg.err != nil {
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: fmt.Sprintf("Error: %v", msg.err)})
	}
	if telemetry != nil && (!hasReply || msg.err != nil) {
		m.Messages.AddMessage(message.ChatMessage{Role: "telemetry", Telemetry: telemetry})
	}
	if msg.evidenceIncomplete {
		m.Messages.AddMessage(message.ChatMessage{Role: "system", Content: incompleteEvidenceMessage})
	}

	m.refreshRuntimeStatus()
	if m.Messages.Follow {
		m.Messages.GotoBottom()
	}
	if msg.err != nil || msg.evidenceIncomplete {
		// Keep the live error or evidence warning visible; it may not exist in conversation history.
		return loadWorkspaceChanges(m.Runtime)
	}
	return m.refreshCompletedHistory(telemetry)
}

func (m *Model) refreshCompletedHistory(telemetry *controlruntime.MetricsSnapshot) tea.Cmd {
	refresh := m.sessionHistoryPaging && m.sessionHistoryDirty
	m.sessionHistoryDirty = false
	if refresh {
		m.refreshTelemetry = telemetry
		return tea.Batch(loadWorkspaceChanges(m.Runtime), m.loadSessionWindow(0, 0))
	}
	return loadWorkspaceChanges(m.Runtime)
}

// --- keys: confirm ---

func (m *Model) handleConfirmKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	var submitted bool
	switch msg.String() {
	case "enter":
		submitted = m.ConfirmBar.Submit()
	case "y", "Y":
		if m.ConfirmBar.IsDestructive() {
			submitted = m.ConfirmBar.Respond(true, false)
		} else {
			submitted = m.ConfirmBar.Submit()
		}
	case "tab":
		m.ConfirmBar.NextDetails()
		return m, nil
	case "left", "right":
		if m.ConfirmBar.IsDestructive() {
			delta := 1
			if msg.String() == "left" {
				delta = -1
			}
			m.ConfirmBar.Move(delta)
		}
		return m, nil
	case "up":
		m.ConfirmBar.Move(-1)
		return m, nil
	case "down":
		m.ConfirmBar.Move(1)
		return m, nil
	case "esc", "n", "N", "ctrl+c":
		submitted = m.ConfirmBar.Respond(false, false)
	default:
		return m, nil
	}
	if !submitted {
		return m, nil
	}
	m.finishPromptInput()
	if m.state == stateProcessing {
		return m, spinnerTick()
	}
	return m, nil
}

func (m *Model) handleQuestionKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := tea.Key(msg)
	if key.Text != "" && key.Text != " " {
		m.QuestionBar.Type(key.Text)
		m.resizeMessages()
		return m, nil
	}
	switch msg.String() {
	case "pgup":
		m.QuestionBar.Scroll(-1, m.Width, m.Height)
		return m, nil
	case "pgdown":
		m.QuestionBar.Scroll(1, m.Width, m.Height)
		return m, nil
	case "up":
		m.QuestionBar.Move(-1)
	case "down", "tab":
		m.QuestionBar.Move(1)
	case "backspace":
		m.QuestionBar.Backspace()
	case "delete":
		m.QuestionBar.DeleteForward()
	case "left":
		m.QuestionBar.MoveCustomCursor(-1)
	case "right":
		m.QuestionBar.MoveCustomCursor(1)
	case "home", "ctrl+a":
		m.QuestionBar.CustomCursorHome()
	case "end", "ctrl+e":
		m.QuestionBar.CustomCursorEnd()
	case "space":
		if m.QuestionBar.CustomActive() {
			m.QuestionBar.Type(" ")
		} else {
			m.QuestionBar.Toggle()
		}
	case "enter", "esc", "ctrl+c":
		if key.Code == tea.KeyEnter {
			if !m.QuestionBar.Submit() {
				m.resizeMessages()
				return m, nil
			}
		} else if !m.QuestionBar.Reject() {
			return m, nil
		}
		m.finishPromptInput()
		if m.state == stateProcessing {
			return m, spinnerTick()
		}
		return m, nil
	default:
		return m, nil
	}
	m.resizeMessages()
	return m, nil
}

// --- keys: question ---

// --- keys: dispatch ---

func (m *Model) handleKeyPress(msg tea.KeyPressMsg) tea.Cmd {
	if msg.String() == "v" && m.checkedAgent != nil && strings.TrimSpace(m.Input.Value()) == "/a2a" {
		if row, ok := m.Suggestions.Selected(); ok && row.Label == m.checkedAgent.selection {
			m.panel = m.checkedAgent
			return nil
		}
	}
	if msg.String() == "ctrl+y" && m.noticeCopy != "" {
		return tea.SetClipboard(m.noticeCopy)
	}
	if msg.String() != "ctrl+y" {
		m.commandNotice, m.noticeCopy = "", ""
	}

	switch msg.String() {
	case "alt+t":
		return m.openActivity()
	case "alt+p":
		out, status, err := m.executeInteractiveCommand("/todos", m.displayedSessionID())
		if err != nil {
			m.showCommandResult("/todos", err.Error())
			return nil
		}
		_, cmd := m.showLocalCommandResult("/todos", out, status)
		return cmd
	case "ctrl+o":
		return m.openModePicker()
	case "ctrl+g":
		return m.toggleTasks()
	case "ctrl+v", "alt+v":
		return m.readClipboardImage()
	case "ctrl+c":
		if m.Input.HasContent() {
			m.Input.Clear()
			m.Suggestions.Hide()
			m.commandMenuBack = nil
			m.resizeMessages()
			return nil
		}
		return tea.Quit

	case "up":
		if m.Suggestions.Visible() {
			m.Suggestions.Cycle(-1)
		} else if m.state == stateProcessing {
			_, cmd := m.Messages.Update(msg)
			return cmd
		} else if m.Input.CanCursorUp() {
			input, cmd := m.Input.Update(msg)
			m.Input = input
			m.resizeMessages()
			return cmd
		} else {
			m.Input.HistoryUp()
			m.resizeMessages()
		}
		return nil
	case "down":
		if m.Suggestions.Visible() {
			m.Suggestions.Cycle(1)
		} else if m.state == stateProcessing {
			_, cmd := m.Messages.Update(msg)
			return cmd
		} else if m.Input.CanCursorDown() {
			input, cmd := m.Input.Update(msg)
			m.Input = input
			m.resizeMessages()
			return cmd
		} else {
			m.Input.HistoryDown()
			m.resizeMessages()
		}
		return nil

	case "pgup", "pgdown":
		_, cmd := m.Messages.Update(msg)
		return cmd
	case "left":
		if m.Suggestions.CycleAction(-1) {
			return nil
		}
	case "right":
		if m.Suggestions.CycleAction(1) {
			return nil
		}
	}

	if msg.String() == "r" || msg.String() == "R" {
		cmd := m.requestSessionRename()
		if m.sessionName != nil {
			return cmd
		}
	}
	if m.state == stateProcessing {
		return m.handleProcessingKey(msg)
	}

	return m.handleIdleKey(msg)
}

func (m *Model) dismissCommandMenu() bool {
	if !m.Suggestions.Visible() {
		return false
	}
	if m.Suggestions.IsMenu() && len(m.commandMenuBack) > 0 && len(m.Input.ImageAttachments()) == 0 {
		last := len(m.commandMenuBack) - 1
		parent := m.commandMenuBack[last]
		m.commandMenuBack = m.commandMenuBack[:last]
		m.Input.SetValue(parent)
		m.Input.SetCursorEnd()
		m.openCommandMenu(parent)
		return true
	}
	// Directly typed subcommands and reopened result panels have no navigation stack.
	if m.Suggestions.IsMenu() && len(m.Input.ImageAttachments()) == 0 {
		if strings.HasPrefix(m.browsePage, "/im ") {
			parent := strings.TrimSpace(m.browsePage[:strings.LastIndexFunc(m.browsePage, unicode.IsSpace)])
			if m.openCommandMenu(parent) {
				m.Input.SetValue(parent)
				m.Input.SetCursorEnd()
				return true
			}
		}
	}
	if m.Suggestions.IsMenu() && m.canOpenResultMenu(m.browsePage) {
		m.Input.Clear()
	}
	m.closeSessionPickers()
	return true
}

func (m *Model) handleProcessingKey(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "enter":
		value := m.Input.Value()
		preserveImageDraft := false
		acceptedSubmit := false
		// Accept a highlighted suggestion first, mirroring the idle path:
		// without this the popup would be visible but not selectable.
		if m.Suggestions.Visible() && !m.Suggestions.MatchesInput(value) {
			parent := value
			wasMenu := m.Suggestions.IsMenu()
			selected, ok := m.Suggestions.Accept()
			if !ok {
				// Current item: keep the picker open with its hint.
				return nil
			}
			if selected.RefreshMenu != "" {
				return m.applyMenuAction(selected)
			}
			if !selected.Submit {
				m.Input.SetValue(selected.Value + " ")
				m.Input.SetCursorEnd()
				// Mirror the idle path: a command with a nested menu
				// (e.g. /permission → manual/full) expands it instead of
				// merely completing into the input.
				if m.openCommandMenu(selected.Value) {
					if wasMenu {
						m.commandMenuBack = append(m.commandMenuBack, parent)
					}
					return nil
				}
				m.Suggestions.Hide()
				m.resizeMessages()
				return nil
			}
			value = selected.Value
			acceptedSubmit = true
			preserveImageDraft = len(m.Input.ImageAttachments()) > 0
		}
		if value != "" {
			if !acceptedSubmit && m.openCommandMenu(value) {
				m.commandMenuBack = nil
				return nil
			}
			m.Suggestions.Hide()
			m.resizeMessages()
			images := inputImageAttachments(m.Input.ImageAttachments())
			if len(images) == 0 {
				m.rememberInput(value)
			}
			owner := m.displayedSessionID()
			if m.confirmCommand(value, owner, func() tea.Cmd {
				if handled, cmd := m.tryLocalCommandForSession(value, owner); handled {
					return cmd
				}
				if m.state == stateReady {
					return m.submitForSession(value, nil, owner)
				}
				m.showCommandResult(value, m.language.Text("请在当前任务结束后执行", "Wait for the current task to finish before running this command."))
				return nil
			}) {
				return nil
			}
			if handled, cmd := m.tryLocalCommand(value); handled {
				return cmd
			}
			if f := strings.Fields(value); len(f) > 0 && (strings.EqualFold(f[0], "/im") || strings.EqualFold(f[0], "/connect") || strings.EqualFold(f[0], "/disconnect")) {
				m.showCommandResult(value, m.language.Text("请在当前任务结束后执行渠道操作", "Wait for the current task to finish before changing channels."))
				return nil
			}
			m.Messages.GotoBottom()
			m.processingStart = time.Now()
			previousPhase := m.processingPhase
			m.processingPhase = phaseSteer
			m.Messages.SetProcessingStatus(phaseSteer)
			runImages := images
			if preserveImageDraft {
				runImages = nil
			}
			input := controlruntime.Input{
				Source: controlruntime.SourceRef{Kind: "tui"},
				Text:   value,
				Images: runImages,
			}
			var err error
			if rt, ok := m.Runtime.(interface {
				SteerRunIfCurrent(context.Context, string, controlruntime.Input) error
			}); ok {
				err = rt.SteerRunIfCurrent(context.Background(), m.displayedSession, input)
			} else {
				err = m.Runtime.SteerRun(context.Background(), "", input)
			}
			if err != nil {
				m.processingPhase = previousPhase
				m.Messages.SetProcessingStatus(previousPhase)
				m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: err.Error()})
			} else if preserveImageDraft {
				m.commandNotice = m.language.Text("命令已提交，图片草稿已保留。", "Command submitted. Images are still in the draft.")
			} else {
				m.Input.Reset()
				m.Input.SetSending(m.state == stateProcessing)
			}
		}
	case "esc":
		if m.dismissCommandMenu() {
			return nil
		}
		if err := m.Runtime.CancelRun(context.Background(), ""); err != nil {
			m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: err.Error()})
		} else {
			m.Messages.SetProcessingStatus("Aborted")
		}
	default:
		input, cmd := m.Input.Update(msg)
		m.Input = input
		m.refreshSuggestions()
		return cmd
	}
	return nil
}

func (m *Model) handleIdleKey(msg tea.KeyPressMsg) tea.Cmd {
	if (msg.String() == "d" || msg.String() == "D") && m.requestSessionDelete() {
		return nil
	}
	switch msg.String() {
	case "end":
		m.Messages.GotoBottom()
	case "tab":
		m.cycleSuggestion(1)
		return nil
	case "shift+tab":
		m.cycleSuggestion(-1)
		return nil
	case "esc":
		if m.dismissCommandMenu() {
			return nil
		}
	case "enter":
		value := m.Input.Value()
		if m.Suggestions.Visible() && !m.Suggestions.MatchesInput(value) {
			parent := value
			wasMenu := m.Suggestions.IsMenu()
			if selected, ok := m.Suggestions.Accept(); ok {
				if selected.RefreshMenu != "" {
					return m.applyMenuAction(selected)
				}
				if selected.Submit {
					images := inputImageAttachments(m.Input.ImageAttachments())
					m.commandMenuBack = nil
					m.resizeMessages()
					m.rememberInput(selected.Value)
					if len(images) == 0 {
						m.Input.SetValue(selected.Value + " ")
						m.Input.SetCursorEnd()
					}
					return m.startChatForSession(selected.Value, nil, m.commandMenuSession)
				}
				m.Input.SetValue(selected.Value + " ")
				m.Input.SetCursorEnd()
				if m.openCommandMenu(selected.Value) {
					if wasMenu {
						m.commandMenuBack = append(m.commandMenuBack, parent)
					}
					return nil
				}
			}
			m.resizeMessages()
			return nil
		}
		if value == "" {
			m.Messages.GotoBottom()
			return nil
		}
		if m.openCommandMenu(value) {
			m.commandMenuBack = nil
			return nil
		}
		m.Suggestions.Hide()
		m.commandMenuBack = nil
		m.resizeMessages()
		images := inputImageAttachments(m.Input.ImageAttachments())
		if len(images) == 0 {
			m.rememberInput(value)
		}
		return m.startChat(value, images)
	default:
		input, cmd := m.Input.Update(msg)
		m.Input = input
		m.refreshSuggestions()
		return cmd
	}
	return nil
}

type attachmentSessionRuntime interface {
	CurrentSessionID() string
	NewSession() (controlruntime.SessionMeta, error)
	ImageAttachmentsEnabled() bool
}

func (m *Model) handleClipboardImage(msg clipboardImageMsg) tea.Cmd {
	if msg.scope != m.clipboardScope() {
		return nil
	}
	if msg.scope.instructions != nil {
		if msg.err != nil {
			m.panel.actions.err = msg.err.Error()
			return nil
		}
		if msg.text == "" {
			m.panel.actions.err = m.language.Text("请复制文字后重试", "Copy text and try again")
			return nil
		}
		return m.updateTaskInput(tea.PasteMsg{Content: msg.text})
	}
	if msg.err != nil {
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: "读取剪贴板图片失败：" + msg.err.Error()})
		return nil
	}
	if msg.text != "" {
		input, cmd := m.Input.Update(tea.PasteMsg{Content: msg.text})
		m.Input = input
		m.refreshSuggestions()
		return cmd
	}
	if len(msg.data) == 0 {
		return nil
	}
	if m.Input.BrowsingHistory() {
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: "浏览历史记录时不能粘贴图片，请先按 ↓ 返回当前草稿"})
		return nil
	}
	sessionRuntime, ok := m.Runtime.(attachmentSessionRuntime)
	if !ok {
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: "当前运行时不支持图片附件"})
		return nil
	}
	if !sessionRuntime.ImageAttachmentsEnabled() {
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: "当前模型不支持图片且未配置图片理解模型；可在模型配置中开启 vision，或配置 image_understand_models"})
		return nil
	}
	sessionID := sessionRuntime.CurrentSessionID()
	if sessionID == "" {
		meta, err := sessionRuntime.NewSession()
		if err != nil {
			m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: "创建图片附件会话失败：" + err.Error()})
			return nil
		}
		sessionID = meta.ID
	}
	path, err := attachment.SaveImage(sessionID, msg.data)
	if err != nil {
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: "保存剪贴板图片失败：" + err.Error()})
		return nil
	}
	if !m.Input.AddImage(path) {
		_ = attachment.DeleteImage(path)
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: fmt.Sprintf("单条消息最多附加 %d 张图片", controlruntime.MaxImageAttachments)})
		return nil
	}
	m.refreshSuggestions()
	m.resizeMessages()
	return nil
}

func inputImageAttachments(images []components.InputImageAttachment) []controlruntime.ImageAttachment {
	out := make([]controlruntime.ImageAttachment, 0, len(images))
	for _, image := range images {
		out = append(out, controlruntime.ImageAttachment{Label: image.Label, Path: image.Path})
	}
	return out
}

// --- suggestions ---

func (m *Model) refreshSuggestions() {
	m.browsePage = ""
	m.sessionMenu = ""
	m.commandMenuSession = nil
	// Draft edits (including asynchronous paste) return focus to the input.
	m.modePicker = false
	m.commandMenuBack = nil
	value := m.Input.UntrimmedValue()
	prefix := ""
	if strings.HasPrefix(value, "/") {
		prefix = "/"
	} else if strings.HasPrefix(value, "$") {
		prefix = "$"
	}
	if prefix == "" {
		m.Suggestions.Hide()
		m.resizeMessages()
		return
	}
	if strings.HasPrefix(value, "/im ") {
		prefix = "/im"
	}
	menu, ok := m.Runtime.CommandMenu(i18n.WithLanguage(context.Background(), m.language), prefix)
	if prefix == "/" {
		menu = m.commandDirectory(menu, value)
		ok = true
	}
	if !ok {
		m.Suggestions.Hide()
		m.resizeMessages()
		return
	}
	menu = m.localizeMenu(prefix, menu)
	m.Suggestions.Refresh(value, menu.Items)
	m.resizeMessages()
}

func (m *Model) closeSessionPickers() {
	m.modePicker = false
	m.commandMenuSession = nil
	m.commandMenuBack = nil
	m.sessionMenu = ""
	m.Suggestions.Hide()
	m.resizeMessages()
}

// Keep a copy because a queued or paged submission can outlive this view.
func (m *Model) displayedSessionID() *string {
	if _, ok := m.Runtime.(sessionRunRuntime); !ok {
		return nil
	}
	id := m.displayedSession
	return &id
}

func (m *Model) openCommandMenu(input string) bool {
	return m.loadCommandMenu(input, false)
}

// A refresh keeps the selection and scroll position of the open picker.
func (m *Model) loadCommandMenu(input string, refresh bool) bool {
	input = strings.TrimSpace(input)
	if strings.HasPrefix(input, "/background") && strings.Fields(input)[0] == "/background" {
		return false
	}
	if input == "/inbox" || input == "/tasks" || input == "/turns" || (!strings.HasPrefix(input, "/") && !strings.HasPrefix(input, "$")) {
		return false
	}
	owner := m.displayedSessionID()
	readMenu := m.Runtime.CommandMenu
	if owner != nil {
		if scoped, ok := m.Runtime.(interface {
			CommandMenuIfCurrent(context.Context, string, string) (controlruntime.CommandMenu, bool)
		}); ok {
			readMenu = func(ctx context.Context, input string) (controlruntime.CommandMenu, bool) {
				return scoped.CommandMenuIfCurrent(ctx, *owner, input)
			}
		}
	}
	lookup := input
	if strings.EqualFold(input, "/help") {
		lookup = "/"
	}
	var menu controlruntime.CommandMenu
	var ok bool
	if strings.EqualFold(lookup, "/language") {
		menu, ok = m.languageMenu(), true
	}
	ctx := i18n.WithLanguage(context.Background(), m.language)
	if lookup == "/" {
		if !refresh {
			m.stopMenu = nil
		}
		root, _ := readMenu(ctx, "/")
		menu, ok = m.commandDirectory(root, "/"), true
	} else if !ok {
		menu, ok = readMenu(ctx, lookup)
	}
	if owner != nil && *owner != m.Runtime.(sessionRunRuntime).CurrentSessionID() {
		m.closeSessionPickers()
		if refresh {
			return false
		}
		m.commandNotice = m.language.Text("会话已切换，命令已保留在输入框中。", "Session changed. The command is still in the input box.")
		return true
	}
	if !ok {
		return false
	}
	m.pendingMenuRefresh = ""
	if menu.Pending {
		m.pendingMenuRefresh = input
	}
	menu = m.localizeMenu(lookup, menu)
	m.commandMenuSession = owner
	if refresh {
		m.Suggestions.RefreshMenu(menu.Title, menu.Empty, menu.Items)
	} else {
		m.Suggestions.OpenMenu(menu.Title, menu.Empty, menu.Items)
	}
	m.sessionMenu = ""
	if sessionMenuInput(input) {
		m.sessionMenu = input
		var hints []string
		if _, ok := m.Runtime.(sessionRenamer); ok {
			hints = append(hints, m.language.Text("r 命名", "r tag"))
		}
		if _, ok := m.Runtime.(sessionDeleter); ok {
			hints = append(hints, m.language.Text("d 删除", "d delete"))
		}
		m.Suggestions.SetActionHint(strings.Join(hints, "  "))
	}

	if refresh {
		m.resizeMessages()
		return true
	}
	if lookup == "/a2a" && m.checkedAgent != nil {
		m.Suggestions.SelectValue(m.checkedAgent.selection)
		m.Suggestions.SetSelectedDetail(m.checkedAgent.selection, m.checkedAgent.content)
	} else {
		m.checkedAgent = nil
	}
	m.Suggestions.SetBrowser(menu.BrowseRoot, menu.BrowseRoot != "" && !strings.EqualFold(input, menu.BrowseRoot))
	m.browsePage = input

	m.resizeMessages()
	return true
}

// Browsing never replaces the composer with the selected row or submits a turn.
func (m *Model) handleBrowseKey(key string) {
	root := m.Suggestions.BrowseRoot()
	switch key {
	case "up", "shift+tab":
		m.Suggestions.Cycle(-1)
	case "down", "tab":
		m.Suggestions.Cycle(1)
	case "enter":
		if item, ok := m.Suggestions.Selected(); ok && item.Value != "" {
			m.openCommandMenu(item.Value)
		}
	case "ctrl+c", "esc", "left":
		if key != "ctrl+c" && !strings.EqualFold(m.browsePage, root) {
			previous := m.browsePage
			if m.openCommandMenu(root) {
				m.Suggestions.SelectValue(previous)
				return
			}
		}
		if len(m.commandMenuBack) > 0 && key != "ctrl+c" && m.dismissCommandMenu() {
			return
		}
		m.closeSessionPickers()
		if len(m.Input.ImageAttachments()) == 0 {
			m.Input.Clear()
		}
		m.resizeMessages()
	}
}

// Apply an inline action without submitting the composer or moving the chat viewport.
func (m *Model) applyMenuAction(item controlruntime.CommandMenuItem) tea.Cmd {
	out, status, err := m.executeInteractiveCommand(item.Value, m.commandMenuSession)
	if err != nil {
		m.Suggestions.SetStatusHint(err.Error())
		return nil
	}
	if status != controlruntime.LocalCommandExecuted {
		m.Suggestions.SetStatusHint(m.language.Text("当前无法执行，请稍后重试", "Action unavailable. Try again shortly."))
		return nil
	}
	if item.RefreshMenu == "/a2a" {
		m.checkedAgent = nil
	}
	m.loadCommandMenu(item.RefreshMenu, true)
	m.Suggestions.SetStatusHint(out)
	return nil
}

func (m *Model) requestSessionDelete() bool {
	if !sessionMenuInput(m.Input.Value()) || !m.Suggestions.IsMenu() {
		return false
	}
	deleter, ok := m.Runtime.(sessionDeleter)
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
	menuInput := strings.TrimSpace(m.Input.Value())
	m.Suggestions.Hide()
	m.preConfirmState = m.state
	m.state = stateConfirming
	m.ConfirmBar.SetDestructive(
		m.language.Text("删除会话", "Delete session"),
		fmt.Sprintf(m.language.Text("确定删除会话 %s？会话记录和检查点将被永久删除。", "Permanently delete session %s, its history and checkpoints?"), sessionID),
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
	m.resizeMessages()
	return true
}

func sessionDeleteCommitted(err error) bool {
	type committedMutation interface{ MutationCommitted() bool }
	var committed committedMutation
	return errors.As(err, &committed) && committed.MutationCommitted()
}

func (m *Model) cycleSuggestion(delta int) {
	m.Suggestions.Cycle(delta)
}

// --- spinner ---

func (m *Model) handleSpinnerTick(msg spinner.TickMsg) tea.Cmd {
	m.Spinner, _ = m.Spinner.Update(msg)
	if m.tasks != nil && m.tasks.open && m.tasks.detail != nil && m.tasks.detail.processing != nil {
		d := m.tasks.detail
		d.processing.SetSpinnerView(m.Spinner.View())
		// The card is part of the history list, which caches rendered rows.
		// Refresh only the card so animation preserves the reader's position.
		if d.list != nil {
			d.list.InvalidateItem(d.list.Len() - 1)
		}
	}

	if m.state == stateConfirming {
		m.Messages.SetSpinnerView("")
		return nil
	}
	if m.state == stateQuestioning {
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
		if s := m.tasks; s != nil && s.open && s.listDirty && !s.listLoading {
			cmd = tea.Batch(cmd, m.loadTasks())
		}
	}()
	m.observeTaskLifecycle(ev)
	if strings.HasPrefix(string(ev.RunID), "task_") {
		// Background workers have independent history and metrics. Only their
		// interaction controls belong in the foreground event projection.
		switch ev.Type {
		case controlruntime.EventApprovalRequested, controlruntime.EventApprovalResolved,
			controlruntime.EventQuestionRequested, controlruntime.EventQuestionResolved:
		default:
			return nil
		}
	}
	if ev.Type == controlruntime.EventRunStarted && m.modePicker {
		m.modePicker = false
		m.Suggestions.Hide()
		m.resizeMessages()
	}
	switch ev.Type {
	case controlruntime.EventRunDone, controlruntime.EventRunCancelled, controlruntime.EventRunFailed:
		control := m.runPanel != nil && m.commandRun == ev.RunID
		if control {
			p := m.runPanel
			result, _ := ev.Payload.(controlruntime.RunResult)
			if ev.Type == controlruntime.EventRunFailed || ev.Type == controlruntime.EventRunCancelled {
				reason := result.Error
				if reason == "" {
					reason = string(ev.Type)
				}
				m.commandReply(reason)
			} else if p.busy && m.panel == p {
				m.returnFromPanel(p)
			}
			m.runPanel = nil
		}
		m.finishQueuedInput(ev)
		wait := m.waitQueuedTurn(ev.RunID)
		defer func() { cmd = tea.Batch(cmd, wait) }()
		if control {
			payload, _ := ev.Payload.(controlruntime.RunResult)
			return m.handleDone(doneMsg{runID: ev.RunID, evidenceIncomplete: payload.EvidenceIncomplete})
		}
	}
	switch ev.Type {
	case controlruntime.EventInteractionModeChanged:
		m.modePicker = false
		if m.sessionName == nil {
			m.Suggestions.Hide()
		}
		m.refreshRuntimeStatus()
		m.resizeMessages()
	case controlruntime.EventCompaction:
		if p, ok := ev.Payload.(controlruntime.CompactionPayload); ok {
			m.Messages.UpdateCompaction(p)
		}
	case controlruntime.EventInputAccepted:
		if ev.RunID == m.commandRun {
			if m.panel == m.runPanel {
				m.panel = nil
			}
			m.runPanel = nil
		}
		m.sessionHistoryDirty = true
		if p, ok := ev.Payload.(controlruntime.MessagePayload); ok {
			if !p.Steering && p.Source.Kind == "tui" && m.queue.awaitingRun == ev.RunID {
				m.queue.awaiting = nil
				m.queue.awaitingRun = ""
			}
			m.showRunMode(p)
			m.turnInput = p.Content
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
				m.turnInput = ""
			}
			m.Messages.AddMessage(message.ChatMessage{Role: role, Title: title, Content: p.Content})
			if p.Steering {
				m.Messages.UpdateProcessing((*processing.ProcessingItem).ClearStreams)
			} else {
				m.Messages.ClearProcessing()
			}
			m.Messages.GotoBottom()
		}
	case controlruntime.EventSystemMessage:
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
			if m.sessionLoading {
				m.sessionLoadNotices = append(m.sessionLoadNotices, notice)
			}
			if url := message.LastBareURL(p.Content); url != "" {
				clipboard = tea.SetClipboard(url)
			}
		}
		m.refreshRuntimeStatus()
		return clipboard
	case controlruntime.EventRunStarted:
		// The first TUI run assigns an ID to the initially empty conversation.
		if ev.Source.Kind == "tui" && m.displayedSession == "" && !m.sessionLoading {
			m.displayedSession = ev.SessionID
		}
		if m.sessionName != nil {
			m.Suggestions.Hide()
		}
		m.sessionName = nil
		m.sessionMenu = ""
		m.activeMode, m.activeModeOneShot = mode.Snapshot{}, false
		super := false
		if source, ok := m.Runtime.(modeRuntime); ok {
			super = source.InteractionMode().Selected == mode.SuperAgent
		}
		if !super {
			m.taskStates = nil
		}
		m.taskSummarySyncedAt = time.Time{}
		reloadHistory := m.sessionLoading && m.sessionLoadDone != nil
		if reloadHistory {
			// A deferred terminal event belongs to the previous run. Never
			// apply it to the new run when an old history worker finishes.
			if err := m.sessionLoadDone.err; err != nil {
				notice := message.ChatMessage{Role: "error", Content: fmt.Sprintf("Error: %v", err)}
				m.Messages.AddMessage(notice)
				m.sessionLoadNotices = append(m.sessionLoadNotices, notice)
			}
			if m.sessionLoadDone.evidenceIncomplete {
				notice := message.ChatMessage{Role: "system", Content: incompleteEvidenceMessage}
				m.Messages.AddMessage(notice)
				m.sessionLoadNotices = append(m.sessionLoadNotices, notice)
			}
			m.sessionLoadDone = nil
			m.transitionTo(stateReady)
			m.sessionLoadPhase = PhaseWaiting
		}
		m.sessionHistoryDirty = false
		if m.sessionLoading {
			m.sessionLoadWaitForRun = true
		}
		if m.state != stateProcessing {
			modal := m.state
			m.transitionTo(stateProcessing)
			if modal == stateConfirming || modal == stateQuestioning {
				// A remote run can start while the user is answering a prompt.
				// Start its background state without replacing that prompt.
				m.preConfirmState = stateProcessing
				m.state = modal
				m.resizeMessages()
			}
		}
		m.Messages.UpdateProcessing(func(item *processing.ProcessingItem) {
			item.SetSubagentSummary("")
			item.SetLiveOutputTokens(0)
		})
		m.metrics = controlruntime.MetricsSnapshot{}
		// A retained footer belongs to the previous run. In-flight history can
		// already contain the new assistant, even if this run later fails.
		m.refreshTelemetry = nil
		m.refreshTurn = nil
		m.turnInput = ""
		m.turnHistoryAfter = m.sessionHistoryTotal
		if reloadHistory {
			return tea.Batch(spinnerTick(), m.loadSessionWindow(0, 0))
		}
		return spinnerTick()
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
			m.Messages.SetTodos(todoItemsText(items))
			if p := m.panel; p != nil && p.title == "/todos" {
				if out, status, err := m.executeInteractiveCommand("/todos", m.displayedSessionID()); err == nil && status == controlruntime.LocalCommandExecuted {
					offset := p.body.YOffset()
					p.setContent(out)
					p.body.SetYOffset(offset)
				}
			}
		}
	case controlruntime.EventToolStarted:
		m.applyRuntimeToolEvent(ev)
	case controlruntime.EventToolBlocked:
		m.applyRuntimeToolEvent(ev)
	case controlruntime.EventToolPreview:
		m.applyRuntimeToolEvent(ev)
	case controlruntime.EventToolCompleted:
		m.applyRuntimeToolEvent(ev)
	case controlruntime.EventSubAgentStarted:
		if canObserveTasks(m.Runtime) {
			break
		}
		if p, ok := ev.Payload.(controlruntime.SubAgentPayload); ok {
			if p.Status == "queued" {
				break
			}
			m.Messages.AddSubAgent(p.ID, p.Profile, p.Color)
		}
	case controlruntime.EventSubAgentEnded:
		if canObserveTasks(m.Runtime) {
			break
		}
		if p, ok := ev.Payload.(controlruntime.SubAgentPayload); ok {
			m.Messages.RemoveSubAgent(p.ID)
		}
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
	case controlruntime.EventRunDone:
		payload, _ := ev.Payload.(controlruntime.RunResult)
		return m.handleDone(doneMsg{
			runID:              ev.RunID,
			content:            payload.Output,
			evidenceIncomplete: payload.EvidenceIncomplete,
			metrics:            m.metrics,
		})
	case controlruntime.EventRunFailed:
		payload, _ := ev.Payload.(controlruntime.RunResult)
		err := errors.New("run failed")
		if payload.Error != "" {
			err = errors.New(payload.Error)
		}
		return m.handleDone(doneMsg{
			runID:              ev.RunID,
			content:            payload.Output,
			evidenceIncomplete: payload.EvidenceIncomplete,
			metrics:            m.metrics,
			err:                err,
		})
	case controlruntime.EventRunCancelled:
		payload, _ := ev.Payload.(controlruntime.RunResult)
		return m.handleDone(doneMsg{runID: ev.RunID, metrics: m.metrics, content: payload.Output, evidenceIncomplete: payload.EvidenceIncomplete, err: errors.New("cancelled")})
	case controlruntime.EventSessionChanged:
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

		if p := m.panel; p != nil && p.activity != nil {
			p.activity.stopLoad()
		}
		m.panel, m.checkedAgent, m.commandNotice, m.noticeCopy = nil, nil, "", ""
		if m.commandRun != ev.RunID {
			m.runPanel = nil
		}
		m.closeSessionPickers()
		m.taskStates = nil
		m.taskSummarySyncedAt = time.Time{}
		if m.tasks != nil {
			m.closeTasks()
			m.tasks.detail = nil
			m.tasks.savedDetail = nil
			m.tasks.sessionID = ""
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
			m.sessionLoadNotices = append(m.sessionLoadNotices, message.ChatMessage{Role: "system", Content: text, RenderedContent: text})
		}
		return cmd
	case controlruntime.EventConnectorStatus:
		if p, ok := ev.Payload.(controlruntime.ConnectorStatusPayload); ok && p.Message != "" {
			m.noticeCopy = ""
			m.commandNotice = cleanPanelText(strings.Join(strings.Fields(p.Name+" · "+p.Message), " "))
		}
	}
	return nil
}

func (m *Model) liveToolBlock(name, id, args string) block.ContentBlock {
	tool := block.NewTool(name, id, args)
	if !interaction.EmptyToolArguments(args) {
		tool.ActivityBrief = interaction.ToolActivityBrief(name, args, m.language)
	}
	return tool
}

func (m *Model) applyRuntimeToolEvent(ev controlruntime.Event) {
	p, ok := ev.Payload.(controlruntime.ToolPayload)
	if !ok || interactiveTool(p.ToolName) {
		return
	}
	if p.SubAgentID == "" && p.ToolName == "task" && canObserveTasks(m.Runtime) {
		// Keep delegation visible in activity; full results belong in task details.
		if ev.Type == controlruntime.EventToolStarted {
			m.Messages.ProcessToolBlock(m.liveToolBlock(p.ToolName, p.CallID, p.DisplayArguments()))
		} else if ev.Type == controlruntime.EventToolCompleted || ev.Type == controlruntime.EventToolBlocked {
			m.Messages.FinishToolCall(p.CallID, "", "", p.IsError || ev.Type == controlruntime.EventToolBlocked)
		}
		// Actionable failures also remain available after the parent run settles.
		if ev.Type == controlruntime.EventToolCompleted && strings.HasPrefix(p.Output, "[Subagent returned a partial result]") {
			m.Messages.ProcessToolBlock(block.ContentBlock{Type: block.BlockTool, ToolName: "子任务未完成", CallID: p.CallID, Content: p.Output, Done: true, IsError: true})
		} else if ev.Type == controlruntime.EventToolBlocked || (ev.Type == controlruntime.EventToolCompleted && p.IsError) {
			m.Messages.ProcessToolBlock(block.ContentBlock{Type: block.BlockTool, ToolName: "子任务失败", CallID: p.CallID, Content: p.Output, Done: true, IsError: true})
		}
		return
	}
	switch ev.Type {
	case controlruntime.EventToolStarted, controlruntime.EventToolBlocked:
		tool := m.liveToolBlock(p.ToolName, p.CallID, p.DisplayArguments())
		tool.SubID, tool.SubColor = p.SubAgentID, p.SubAgentColor
		tool.Content = p.Preview
		if ev.Type == controlruntime.EventToolBlocked {
			tool.Content, tool.Done, tool.IsError = p.Output, true, true
		}
		m.Messages.ProcessToolBlock(tool)
	case controlruntime.EventToolPreview:
		m.Messages.UpdateToolPreviewForCall(p.CallID, p.SubAgentID, p.Preview, p.Decision)
	case controlruntime.EventToolCompleted:
		m.Messages.FinishToolCall(p.CallID, p.SubAgentID, p.Output, p.IsError)
	}
}
