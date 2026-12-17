package tui

import (
	"context"
	"fmt"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"nekocode/agent/mode"
	"nekocode/client/tui/components"
	"nekocode/client/tui/components/processing"
	"nekocode/client/tui/internal/commandpanel"
	"nekocode/client/tui/internal/history"
	"nekocode/client/tui/internal/taskpanel"
	"nekocode/client/tui/styles"
	"nekocode/internal/attachment"
	"nekocode/internal/i18n"
	"nekocode/internal/interaction"
	"nekocode/internal/version"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

// RuntimeClient binds user actions to the conversation on screen, including
// empty drafts. Optional panels add their own capabilities.
type RuntimeClient interface {
	controlruntime.HumanInteraction
	controlruntime.RunEvents
	CancelRun(context.Context, controlruntime.RunID) error
	CurrentSessionID() string
	StartRunIfCurrent(context.Context, string, controlruntime.Input) (controlruntime.RunID, error)
	SteerRunIfCurrent(context.Context, string, controlruntime.Input) error
	// Unscoped lookup is for passive command name completion only.
	CommandMenu(context.Context, string) (controlruntime.CommandMenu, bool)
	CommandMenuIfCurrent(context.Context, string, string) (controlruntime.CommandMenu, bool)
	ExecuteInteractiveCommandIfCurrent(context.Context, string, string) (string, controlruntime.LocalCommandResult, error)
	ExecuteLocalCommandIfCurrent(context.Context, string, string) (string, controlruntime.LocalCommandResult, error)
	IsSlashCommand(string) bool
	CurrentModel() controlruntime.ModelSelection
	PermissionMode() string
	ContextSnapshot() controlruntime.ContextSnapshot
	WorkspaceChanges() controlruntime.WorkspaceChanges
	SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error)
	Close() error
}

var _ RuntimeClient = (*controlruntime.Runtime)(nil)

type Model struct {
	language i18n.Language
	panel    *commandpanel.Model
	picker   commandpanel.Directory
	// Retain the destination until the command finishes, even if its panel closes.
	commandRun                controlruntime.RunID
	runPanel                  *commandpanel.Model
	commandNotice, noticeCopy string

	queue          messageQueue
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

	activeMode          mode.Snapshot
	activeModeOneShot   bool
	modeChanging        bool
	state               chatState
	preConfirmState     chatState
	runtimePrompts      []runtimePrompt
	runtimePromptActive bool
	processingStart     time.Time
	processingPhase     string
	escapeRequested     bool
	Suggestions         *components.Suggestions
	ConfirmBar          *components.ConfirmBar
	QuestionBar         *components.QuestionBar
	Scrollbar           *components.Scrollbar
	runtimeEvents       <-chan controlruntime.Event

	metrics controlruntime.MetricsSnapshot

	displayedSession    string
	pendingInputHistory []string
	clipboardGeneration uint64
	load                sessionLoad
	history             history.Model
	board               superBoard
	tasks               *taskpanel.Model
	taskStates          map[string]protocol.TaskObservation // current parent run only
	taskSummarySyncedAt time.Time
}

func NewModel(rt RuntimeClient) (*Model, error) {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sty := styles.DefaultStyles()

	filter := controlruntime.EventFilter{}
	if taskpanel.CanObserve(rt) {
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
	m.displayedSession = rt.CurrentSessionID()
	m.setLanguage(loadLanguage())
	m.Input.SetTaskObserver(taskpanel.CanObserve(rt))
	if source, ok := rt.(commandpanel.ActivitySource); ok {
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
	return tea.Batch(m.Input.Init(), m.listenRuntimeEvent(), loadWorkspaceChanges(m.Runtime))
}

func loadWorkspaceChanges(rt RuntimeClient) tea.Cmd {
	return func() tea.Msg { return workspaceChangesMsg(rt.WorkspaceChanges()) }
}

// The history view and splash share the space above the fixed controls.
type chatLayout struct {
	prompt       string
	cursor       *tea.Cursor
	queue, board int
	room         int
}

func (m *Model) chatLayout() chatLayout {
	l := chatLayout{queue: m.queueHeight(), board: m.boardHeight()}
	switch m.state {
	case stateConfirming:
		l.prompt = m.ConfirmBar.View(m.Width, m.Height)
	case stateQuestioning:
		l.prompt, l.cursor = m.QuestionBar.ViewWithCursor(m.Width, m.Height)
	}
	l.room = m.Height - m.Input.Height() - l.queue - l.board - m.Suggestions.Height() - 1 // notice or spacer
	if m.sessionNameFocused() {
		l.room -= sessionNameHeight - 1
	}
	// Yield the inactive queue preview before hiding the input or active
	// menu. This only affects the current frame, not the queued drafts.
	if l.room < 0 && m.Suggestions.Visible() && !m.queue.managing {
		l.room += l.queue
		l.queue = 0
	}
	if l.prompt != "" {
		l.room -= lipgloss.Height(l.prompt)
	}
	return l
}

func (m *Model) resizeMessages() { m.resizeMessageViewport(m.chatLayout().room) }

func (m *Model) resizeMessageViewport(room int) {
	follow := m.Messages.Follow
	msgHeight := max(0, room-m.Header.Height()-1) // header includes one trailing blank row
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

// Process state and prompt focus are independent. The active card should
// return to the latest foreground state when it is answered.
func (m *Model) foregroundReady() {
	m.setPhase(PhaseReady)
	m.Messages.SetProcessing(false)
	m.Input.SetSending(false)
	if m.runtimePromptActive || m.state == stateConfirming && m.ConfirmBar.IsDestructive() {
		m.preConfirmState = stateReady
	} else {
		m.state = stateReady
		m.ConfirmBar.Clear()
		m.QuestionBar.Clear()
	}
	m.resizeMessages()
}

func (m *Model) transitionTo(state chatState) {
	switch state {
	case stateReady:
		// An abandoned submission or a session reset owns the whole queue.
		m.runtimePrompts = nil
		m.runtimePromptActive = false
		m.foregroundReady()
		return
	case stateProcessing:
		if m.state.prompting() {
			m.preConfirmState = stateProcessing
		} else {
			m.state = stateProcessing
		}
		m.processingStart = time.Now()
		m.setPhase(PhaseWaiting)
		m.Messages.SetProcessing(true)
		m.Messages.UpdateProcessing(func(item *processing.ProcessingItem) {
			item.SetStatusText(PhaseWaiting)
			if source, ok := m.Runtime.(commandpanel.ActivitySource); ok && source.SessionActivityReader() != nil {
				item.UseHistorySummary(m.language)
			}
		})
		m.Input.SetSending(true)
	default:
		m.state = state
	}
	m.resizeMessages()
}

func (m *Model) listenRuntimeEvent() tea.Cmd {
	ch := m.runtimeEvents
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

type chatState int

const (
	stateReady chatState = iota
	stateProcessing
	stateConfirming
	stateQuestioning
)

func (s chatState) prompting() bool { return s == stateConfirming || s == stateQuestioning }

type doneMsg struct {
	cancelled          string
	runID              controlruntime.RunID
	evidenceIncomplete bool
	content            string
	metrics            controlruntime.MetricsSnapshot
	err                error
}

type runtimeEventMsg struct {
	event controlruntime.Event
}

type workspaceChangesMsg controlruntime.WorkspaceChanges
