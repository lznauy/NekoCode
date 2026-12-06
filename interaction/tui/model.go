// model.go — Model 结构体 + 初始化 + 状态切换。
package tui

import (
	"context"
	"fmt"
	"nekocode/interaction"
	"nekocode/mode"
	"nekocode/protocol"
	"nekocode/util/i18n"
	"strings"
	"time"

	"nekocode/interaction/tui/components"
	"nekocode/interaction/tui/components/message"
	"nekocode/interaction/tui/components/processing"
	"nekocode/interaction/tui/styles"
	controlruntime "nekocode/runtime"
	"nekocode/util/attachment"
	"nekocode/util/version"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type RuntimeClient interface {
	controlruntime.Interaction
	IsSlashCommand(string) bool
	SteerRun(context.Context, controlruntime.RunID, controlruntime.Input) error
	ExecuteLocalCommand(context.Context, string) (string, controlruntime.LocalCommandResult)
	CurrentModel() controlruntime.ModelSelection
	PermissionMode() string
	ContextSnapshot() controlruntime.ContextSnapshot
	WorkspaceChanges() controlruntime.WorkspaceChanges
	SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error)
	Close() error
}

type sessionDeleter interface {
	DeleteSession(string) error
}

type Model struct {
	language     i18n.Language
	checkedAgent *commandPanel
	panel        *commandPanel
	// Retain the destination until the command finishes, even if its panel closes.
	commandRun                controlruntime.RunID
	runPanel                  *commandPanel
	commandNotice, noticeCopy string

	queue          messageQueue
	sessionMenu    string
	sessionName    *sessionNameEditor
	Runtime        RuntimeClient
	Header         *components.Header
	Messages       *components.Messages
	Input          *components.Input
	Splash         *components.Splash
	Spinner        spinner.Model
	Width          int
	Height         int
	Ready          bool
	terminalWidth  int
	terminalHeight int

	activeMode            mode.Snapshot
	activeModeOneShot     bool
	modePicker            bool
	modeChanging          bool
	state                 chatState
	preConfirmState       chatState
	runtimePrompts        []runtimePrompt
	runtimePromptActive   bool
	processingStart       time.Time
	processingPhase       string
	Suggestions           *components.Suggestions
	ConfirmBar            *components.ConfirmBar
	QuestionBar           *components.QuestionBar
	Scrollbar             *components.Scrollbar
	runtimeEvents         <-chan controlruntime.Event
	metrics               controlruntime.MetricsSnapshot
	commandMenuBack       []string
	browsePage            string
	pendingMenuRefresh    string
	stopMenu              *stopMenuQuery
	menuRefreshScheduled  bool
	commandMenuSession    *string
	displayedSession      string
	pendingInputHistory   []string
	clipboardGeneration   uint64
	sessionLoadGeneration uint64
	sessionLoading        bool
	sessionLoadStarted    time.Time
	sessionLoadLabel      string
	sessionLoadWaitForRun bool
	sessionLoadPhase      string
	sessionLoadDone       *doneMsg
	sessionLoadNotices    []message.ChatMessage
	sessionHistoryCursors []int
	sessionHistoryPage    int
	sessionHistoryBefore  int
	sessionHistoryTotal   int
	turnHistoryAfter      int
	turnInput             string
	refreshTurn           *completedTurn
	transientTurns        []*completedTurn
	sessionHistoryPaging  bool
	sessionHistoryDirty   bool
	refreshTelemetry      *controlruntime.MetricsSnapshot
	tasks                 *taskOverlay
	taskStates            map[string]string // current parent run only
	taskSummarySyncedAt   time.Time
}

func NewModel(rt RuntimeClient) (*Model, error) {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sty := styles.DefaultStyles()

	filter := controlruntime.EventFilter{}
	if canObserveTasks(rt) {
		filter.ExcludeSubagentDetails = true
	}
	events, err := interaction.SubscribeRunEvents(context.Background(), rt, filter)
	if err != nil {
		return nil, fmt.Errorf("subscribe runtime events: %w", err)
	}
	m := &Model{
		Runtime:       rt,
		Header:        components.NewHeader(80, version.Version),
		Messages:      components.NewMessages(80, 14, &sty),
		Input:         components.NewInput(80),
		Splash:        components.NewSplash(80, 24),
		Spinner:       sp,
		Suggestions:   components.NewSuggestions(&sty),
		ConfirmBar:    components.NewConfirmBar(&sty),
		QuestionBar:   components.NewQuestionBar(&sty),
		Scrollbar:     components.NewScrollbar(&sty),
		Width:         80,
		Height:        24,
		state:         stateReady,
		runtimeEvents: events,
	}
	if source, ok := rt.(sessionSelectionReader); ok {
		m.displayedSession = source.CurrentSessionID()
	}
	m.setLanguage(loadLanguage())
	m.Input.SetTaskObserver(canObserveTasks(rt))
	if source, ok := rt.(activitySource); ok {
		m.Input.SetActivityHistory(source.SessionActivityReader() != nil)
	}
	m.Input.SetHistory(loadInputHistory())
	m.Input.SetImageCleanup(func(path string) { _ = attachment.DeleteImage(path) })
	m.refreshRuntimeStatus()

	return m, nil
}

type runtimeViewStatus struct {
	selection  controlruntime.ModelSelection
	context    controlruntime.ContextSnapshot
	permission string
	mode       controlruntime.InteractionMode
}

func readRuntimeViewStatus(rt RuntimeClient) runtimeViewStatus {
	status := runtimeViewStatus{selection: rt.CurrentModel(), context: rt.ContextSnapshot(), permission: rt.PermissionMode()}
	if source, ok := rt.(modeRuntime); ok {
		status.mode = source.InteractionMode()
	}
	return status
}

func (m *Model) refreshRuntimeStatus() { m.applyRuntimeViewStatus(readRuntimeViewStatus(m.Runtime)) }

func (m *Model) applyRuntimeViewStatus(status runtimeViewStatus) {
	m.Header.SetContext(status.context.Used, status.context.Budget, status.context.CompactionThreshold,
		status.context.CacheHitTokens, status.context.CacheMissTokens)
	label := status.selection.Model
	if status.selection.Provider != "" && status.selection.Model != "" {
		label = status.selection.Provider + "/" + status.selection.Model
	} else if status.selection.Provider != "" {
		label = status.selection.Provider
	}
	m.Input.SetModel(label)
	m.Input.SetReasoningEffort(status.selection.ReasoningEffort)
	m.Input.SetPermissionMode(status.permission)
	m.applyModeStatus(status.mode)
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.Input.Init(), listenRuntimeEvent(m.runtimeEvents), loadWorkspaceChanges(m.Runtime))
}

func loadWorkspaceChanges(rt RuntimeClient) tea.Cmd {
	return func() tea.Msg { return workspaceChangesMsg(rt.WorkspaceChanges()) }
}

func (m *Model) resizeMessages() {
	m.resizeMessageViewport(m.confirmBarView())
}

func (m *Model) resizeMessageViewport(confirmBar string) {
	follow := m.Messages.Follow
	extra := m.queueHeight()
	if confirmBar != "" {
		extra += lipgloss.Height(confirmBar)
	}
	if m.sessionNameFocused() {
		extra += sessionNameHeight - 1 // Replace the menu's one-line hints with a two-line editor.
	}
	if m.state == stateQuestioning {
		extra += m.QuestionBar.Height(m.Width, m.Height)
	}
	if m.Suggestions.Visible() {
		extra += m.Suggestions.Height()
	}
	msgHeight := max(0, m.Height-m.Header.Height()-m.Input.Height()-contentMarginV-extra)
	// Reflow at the new width before deciding whether the scrollbar needs
	// a row; measuring the old layout can overflow the frame until the next
	// resize event (or leave a spare row when widening the terminal).
	width := m.Width
	if m.Messages.Width() != width {
		m.Messages.SetSize(width, m.Messages.Height())
	}
	// On ultra-narrow terminals without a framed header, the horizontal
	// scrollbar occupies 1 row above the header when content overflows.
	if m.Header.Height() < 3 {
		totalHeight, _, _ := m.Messages.ScrollbarMetrics()
		if totalHeight > msgHeight && msgHeight > 0 {
			msgHeight--
		}
	}
	m.Messages.SetSize(width, msgHeight)
	if follow {
		m.Messages.GotoBottom()
	}
}

func (m *Model) transitionTo(state chatState) {
	// Runtime completion owns runtime prompts, not an unrelated local dialog.
	preserveLocalConfirmation := state == stateReady && m.state == stateConfirming && !m.runtimePromptActive && m.ConfirmBar.IsDestructive()
	m.state = state
	switch state {
	case stateReady:
		m.runtimePrompts = nil
		m.runtimePromptActive = false
		m.setPhase(PhaseReady)
		m.Messages.SetProcessing(false)
		m.Input.SetSending(false)
		if preserveLocalConfirmation {
			m.state = stateConfirming
			m.preConfirmState = stateReady
		} else {
			m.ConfirmBar.Clear()
		}
		m.QuestionBar.Clear()
	case stateProcessing:
		m.processingStart = time.Now()
		m.setPhase(PhaseWaiting)
		m.Messages.SetProcessing(true)
		m.Messages.UpdateProcessing(func(item *processing.ProcessingItem) {
			item.SetStatusText(PhaseWaiting)
			if source, ok := m.Runtime.(activitySource); ok && source.SessionActivityReader() != nil {
				item.UseHistorySummary(m.language)
			}
		})
		m.Input.SetSending(true)
	case stateConfirming:
	}
	m.resizeMessages()
}

func listenRuntimeEvent(ch <-chan controlruntime.Event) tea.Cmd {
	return func() tea.Msg {
		if ch == nil {
			return nil
		}
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return runtimeEventMsg{event: ev}
	}
}

// Processing phases displayed in the status line during agent execution.
const (
	phaseSteer          = "Processing new input..."
	phaseCompacting     = "Compacting context..."
	phaseSessionLoading = "正在加载会话…"
	PhaseReady          = "Ready"
	PhaseWaiting        = "Waiting"
)

func (m *Model) setPhase(p string) {
	if m.processingPhase == phaseSteer && p == PhaseWaiting {
		return
	}
	m.processingPhase = p
}

func todoItemsText(items []controlruntime.TodoItem) string {
	if len(items) == 0 {
		return ""
	}
	done := protocol.CountCompleted(items)
	if done == len(items) {
		return fmt.Sprintf("✓ %d/%d", done, len(items))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Tasks %d/%d", done, len(items))
	for _, it := range items {
		fmt.Fprintf(&b, "\n%s %s", it.StatusIcon(), todoRowText(it))
	}
	return b.String()
}
