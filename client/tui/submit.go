package tui

import (
	"context"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/components"
	"nekocode/client/tui/components/message"
	"nekocode/internal/i18n"
	"nekocode/internal/slash"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

// Resolve the highlighted row before choosing between a new turn and steering.
// A menu action owns its command text, never the images in the composer.
func (m *Model) submitInput() tea.Cmd {
	value := m.Input.Value()
	if m.Suggestions.Visible() && !m.Suggestions.MatchesInput(value) {
		parent := m.picker.Page
		selected, ok := m.Suggestions.Accept()
		if !ok {
			return nil
		}
		if selected.RefreshMenu != "" {
			return m.applyMenuAction(selected)
		}
		if len(m.Input.ImageAttachments()) == 0 && (!selected.Submit || m.state != stateProcessing) {
			m.Input.SetValue(selected.Value + " ")
			m.Input.SetCursorEnd()
		}
		if !selected.Submit {
			if !m.openCommandMenu(selected.Value) {
				m.closeSessionPickers()
			} else if parent != "" && m.Suggestions.IsMenu() {
				m.picker.Back = append(m.picker.Back, parent)
			}
			return nil
		}
		m.rememberInput(selected.Value)
		return m.startChat(selected.Value, nil)
	}
	if value == "" {
		if m.state != stateProcessing {
			m.Messages.GotoBottom()
		}
		return nil
	}
	if m.openCommandMenu(value) {
		m.picker.Back = nil
		return nil
	}
	images := inputImageAttachments(m.Input.ImageAttachments())
	if len(images) == 0 {
		m.rememberInput(value)
	}
	return m.startChat(value, images)
}

func (m *Model) startChat(value string, images []controlruntime.ImageAttachment) tea.Cmd {
	owner := m.commandSession()
	m.closeSessionPickers()
	if m.confirmCommand(value, owner, func() tea.Cmd {
		return m.submitForSession(value, images, owner, true)
	}) {
		return nil
	}
	return m.submitForSession(value, images, owner, false)
}

func (m *Model) submitForSession(value string, images []controlruntime.ImageAttachment, sessionID string, confirmed bool) tea.Cmd {
	if handled, cmd := m.tryLocalCommandForSession(value, sessionID); handled {
		return cmd
	}
	if m.state == stateProcessing {
		// A task may have started or finished while the confirmation was open.
		// Never forward a confirmed management command as model input.
		if confirmed {
			m.showCommandResult(value, m.language.Text("请在当前任务结束后执行", "Wait for the current task to finish before running this command."))
			return nil
		}
		return m.steerInput(value, images, sessionID)
	}
	if m.history.Paging && m.history.Page > 0 {
		if !m.enqueueDraft(m.menuSubmissionDraft(value, images), sessionID) {
			return nil
		}
		return m.loadSessionWindow(0, 0)
	}
	return m.beginChat(value, images, false, sessionID)
}

func (m *Model) steerInput(value string, images []controlruntime.ImageAttachment, sessionID string) tea.Cmd {
	switch name, _ := slash.Split(value); name {
	case "/im", "/connect", "/disconnect":
		m.showCommandResult(value, m.language.Text("请在当前任务结束后执行渠道操作", "Wait for the current task to finish before changing channels."))
		return nil
	}
	m.Messages.GotoBottom()
	previousPhase, previousStart := m.processingPhase, m.processingStart
	m.processingStart = time.Now()
	m.processingPhase = phaseSteer
	m.Messages.SetProcessingStatus(phaseSteer)
	input := controlruntime.Input{
		Source: controlruntime.SourceRef{Kind: "tui"},
		Text:   value,
		Images: images,
	}
	err := m.Runtime.SteerRunIfCurrent(context.Background(), sessionID, input)
	if err != nil {
		m.processingPhase, m.processingStart = previousPhase, previousStart
		m.Messages.SetProcessingStatus(previousPhase)
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: err.Error()})
	} else if len(images) == 0 && len(m.Input.ImageAttachments()) > 0 {
		m.commandNotice = m.language.Text("命令已提交，图片草稿已保留。", "Command submitted. Images are still in the draft.")
	} else {
		m.Input.Reset()
		m.Input.SetSending(m.state == stateProcessing)
	}
	return nil
}

// A menu can submit its own text while the composer still owns other content.
// A nil override lets the caller transfer the full composer draft.
func (m *Model) menuSubmissionDraft(value string, images []controlruntime.ImageAttachment) *components.InputDraft {
	if len(images) == 0 && (value != m.Input.Value() || len(m.Input.ImageAttachments()) > 0) {
		return components.NewTextDraft(value)
	}
	return nil
}

func (m *Model) beginChat(value string, images []controlruntime.ImageAttachment, queued bool, sessionID string) tea.Cmd {
	m.transitionTo(stateProcessing)
	m.Messages.SetSpinnerView(m.Spinner.View())
	status := PhaseWaiting
	if name, args := slash.Split(value); name == "/compact" {
		status = phaseCompacting
	} else if name == "/sessions" && args != "" {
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
	id, err := m.Runtime.StartRunIfCurrent(ctx, sessionID, input)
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
	if id != "" && m.displayedSession == "" && !m.load.active {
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
