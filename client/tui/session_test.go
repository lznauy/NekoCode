package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components/message"
	"nekocode/client/tui/internal/history"
	controlruntime "nekocode/runtime"
)

func TestRunTerminalPreservesLocalDeletionConfirmation(t *testing.T) {
	for _, eventType := range []controlruntime.EventType{controlruntime.EventRunDone, controlruntime.EventRunFailed, controlruntime.EventRunCancelled} {
		t.Run(string(eventType), func(t *testing.T) {
			m, err := NewModel(&statusFakeBot{})
			if err != nil {
				t.Fatal(err)
			}
			m.preConfirmState = stateReady
			m.state = stateConfirming
			m.ConfirmBar.SetDestructive("delete", "description", "delete", func(bool) {})
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
			m.enqueueRuntimePrompt(runtimePrompt{approval: &controlruntime.ApprovalView{ID: "queued", ToolName: "shell"}})
			m.handleRuntimeEvent(controlruntime.Event{Type: eventType, Payload: controlruntime.RunResult{}})
			if m.state != stateConfirming || !m.ConfirmBar.IsDestructive() || m.preConfirmState != stateReady {
				t.Fatal("run completion erased local deletion confirmation or restored wrong return state")
			}
			if len(m.runtimePrompts) != 0 || m.runtimePromptActive {
				t.Fatal("run completion retained runtime prompts")
			}
		})
	}
}

func TestUnrelatedSessionDeletionKeepsCurrentHistory(t *testing.T) {
	b := &completedTurnWindowRuntime{history: []controlruntime.DisplayMessage{{Role: "user", Content: "old"}, {Role: "assistant", Content: "answer"}}}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	m.history.Retain(message.ChatMessage{Role: "assistant", Content: "unsaved current reply"})
	m.history.Telemetry = &controlruntime.MetricsSnapshot{TurnTotal: 42}
	m.history.Page = 2
	generation := m.load.generation
	cmd := m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSessionChanged, Payload: controlruntime.SessionPayload{ID: "current", Reason: "delete", ChangedID: "other", CurrentChanged: false}})
	if cmd != nil || m.history.PendingCount() != 1 || m.history.Telemetry == nil || m.history.Page != 2 || generation != m.load.generation {
		t.Fatal("deleting unrelated session reset current history")
	}
}

func TestSessionSwitchDiscardsDeferredOldRunState(t *testing.T) {
	b := &completedTurnWindowRuntime{history: []controlruntime.DisplayMessage{{Role: "user", Content: "old session question"}}}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "old session question"}})
	stale := m.loadSessionWindow(0, 0)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone, Payload: controlruntime.RunResult{Output: "PRIVATE OLD SESSION ANSWER"}})
	m.load.notices = []message.ChatMessage{{Role: "system", Content: "old session notice"}}
	m.Input.SetValue("old session queued input")
	m.enqueueDraft(nil, m.displayedSession)
	b.history = []controlruntime.DisplayMessage{{Role: "user", Content: "new session question"}}
	cmd := m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSessionChanged, Payload: controlruntime.SessionPayload{ID: "new", Reason: "resume", CurrentChanged: true}})
	next := m.applySessionLoaded(sessionLoadResult(t, cmd))
	if m.load.active {
		m.applySessionLoaded(sessionLoadResult(t, next))
	}
	m.applySessionLoaded(sessionLoadResult(t, stale))
	if m.load.done != nil || len(m.queue.items) != 0 || len(b.submitted) != 0 || m.state != stateReady {
		t.Fatal("old run state or queued input crossed session boundary")
	}
	for _, item := range m.Messages.Items() {
		rendered := ansi.Strip(item.Render(80))
		for _, old := range []string{"PRIVATE OLD SESSION ANSWER", "old session notice"} {
			if strings.Contains(rendered, old) {
				t.Fatalf("old session content leaked: %s", old)
			}
		}
	}
}

func TestSessionNavigationAndCurrentDeletionReload(t *testing.T) {
	for _, payload := range []controlruntime.SessionPayload{{ID: "resumed", Reason: "resume", CurrentChanged: true}, {ID: "new", Reason: "delete", ChangedID: "old", CurrentChanged: true}} {
		m, err := NewModel(&completedTurnWindowRuntime{})
		if err != nil {
			t.Fatal(err)
		}
		cmd := m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSessionChanged, Payload: payload})
		if cmd == nil || !m.load.active {
			t.Fatalf("session change was ignored: %+v", payload)
		}
	}
}

func TestSessionSwitchDuringLiveCommandStillWaitsForCompletion(t *testing.T) {
	m, err := NewModel(&completedTurnWindowRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	cmd := m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSessionChanged, Payload: controlruntime.SessionPayload{ID: "new", Reason: "resume", CurrentChanged: true}})
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	if m.state != stateProcessing || !m.load.waitForRun {
		t.Fatal("session switch finished a live command")
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone, Payload: controlruntime.RunResult{}})
	if m.state != stateReady {
		t.Fatal("command completion did not restore ready state")
	}
}

func TestRunTerminalStillClearsRuntimePrompt(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.enqueueRuntimePrompt(runtimePrompt{approval: &controlruntime.ApprovalView{ID: "old", ToolName: "shell"}})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone, Payload: controlruntime.RunResult{}})
	if m.state != stateReady || m.runtimePromptActive || len(m.runtimePrompts) != 0 {
		t.Fatal("terminal preserved runtime prompt instead of just local confirmation")
	}
}

func TestSessionSwitchCancelsLocalDestructiveConfirmation(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	replied, allowed := false, true
	m.preConfirmState = stateReady
	m.state = stateConfirming
	m.ConfirmBar.SetDestructive("delete", "old task", "delete", func(ok bool) { replied = true; allowed = ok })
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSessionChanged, Payload: controlruntime.SessionPayload{ID: "new", Reason: "resume"}})
	if !replied || allowed || m.state == stateConfirming {
		t.Fatal("old destructive confirmation survived session switch")
	}
	if len(m.load.notices) != 1 {
		t.Fatal("cancellation notice missing")
	}
}

func TestFailedHistoryLoadDoesNotFinishLiveRun(t *testing.T) {
	m, err := NewModel(&immediateSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	m.loadSessionMessages()
	m.Messages.ProcessStreamText("still running")
	m.applySessionLoaded(sessionLoadedMsg{generation: m.load.generation, Window: history.Window{Err: errors.New("disk unavailable")}})
	if m.state != stateProcessing || !m.Messages.Processing || !strings.Contains(m.Messages.AccumulatedText(), "still running") {
		t.Fatal("history read failure finished live run and discarded its output")
	}
	m.handleDone(doneMsg{content: "finished"})
	if m.state != stateReady {
		t.Fatal("real completion did not release input")
	}
}

func TestHistoryLoadRestoresLiveRunPhase(t *testing.T) {
	m, err := NewModel(&immediateSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	m.setPhase("Generating answer")
	cmd := m.loadSessionMessages()
	m.applySessionLoaded(cmd().(sessionLoadedMsg))
	if m.processingPhase != "Generating answer" {
		t.Fatalf("live run stuck in history phase: %q", m.processingPhase)
	}
}

func TestControlRunCompletionKeepsSystemResponse(t *testing.T) {
	m, err := NewModel(&windowSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.loadSessionMessages()
	m.applySessionLoaded(cmd().(sessionLoadedMsg))
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSystemMessage, Payload: controlruntime.MessagePayload{Content: "command response must stay visible"}})
	m.handleDone(doneMsg{})
	if m.load.active {
		t.Fatal("control-only completion refreshes history and discards its non-persistent response")
	}
}

func TestHistoryLoadKeepsBackgroundSystemNotice(t *testing.T) {
	m, err := NewModel(&immediateSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.loadSessionMessages()
	loaded := cmd().(sessionLoadedMsg)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSystemMessage, Payload: controlruntime.MessagePayload{Content: "background notification"}})
	m.applySessionLoaded(loaded)
	found := false
	for _, item := range m.Messages.Items() {
		if strings.Contains(item.Render(100), "background notification") {
			found = true
		}
	}
	if !found {
		t.Fatal("asynchronous history replacement discarded a newly delivered background notification")
	}
}

func TestHistoryNoticeSurvivesDeferredCompletionRefresh(t *testing.T) {
	m, err := NewModel(&windowSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.loadSessionMessages()
	m.applySessionLoaded(cmd().(sessionLoadedMsg))
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "input"}})
	cmd = m.loadSessionWindow(0, 0)
	loaded := cmd().(sessionLoadedMsg)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSystemMessage, Payload: controlruntime.MessagePayload{Content: "keep this notice"}})
	m.handleDone(doneMsg{})
	followup := m.applySessionLoaded(loaded)
	if !m.load.active || followup == nil {
		t.Fatal("test did not exercise deferred completion refresh")
	}
	for _, command := range followup().(tea.BatchMsg) {
		if next, ok := command().(sessionLoadedMsg); ok {
			m.applySessionLoaded(next)
		}
	}
	found := false
	for _, item := range m.Messages.Items() {
		if strings.Contains(item.Render(100), "keep this notice") {
			found = true
		}
	}
	if !found {
		t.Fatal("deferred completion refresh discarded the newly delivered notice")
	}
}

func TestDeferredOldCompletionCannotFinishNewRun(t *testing.T) {
	m, err := NewModel(&windowSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.loadSessionMessages()
	m.applySessionLoaded(cmd().(sessionLoadedMsg))
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "first input"}})
	cmd = m.loadSessionWindow(0, 0)
	stale := cmd().(sessionLoadedMsg)
	m.handleDone(doneMsg{content: "first answer"})
	reload := m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "second input"}})
	m.Messages.ProcessStreamText("second run is live")
	m.applySessionLoaded(stale)
	if m.state != stateProcessing || !strings.Contains(m.Messages.AccumulatedText(), "second run is live") || !m.load.waitForRun {
		t.Fatal("deferred completion of old run ended or cleared the new run")
	}
	for _, cmd := range reload().(tea.BatchMsg) {
		if loaded, ok := cmd().(sessionLoadedMsg); ok {
			m.applySessionLoaded(loaded)
		}
	}
	if m.state != stateProcessing || !strings.Contains(m.Messages.AccumulatedText(), "second run is live") {
		t.Fatal("replacement history did not preserve the new run")
	}
}

func TestDeferredFailureRemainsVisibleWhenNewRunStarts(t *testing.T) {
	m, err := NewModel(&windowSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	m.loadSessionWindow(0, 0)
	m.handleDone(doneMsg{err: errors.New("first run failed")})
	reload := m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	for _, cmd := range reload().(tea.BatchMsg) {
		if loaded, ok := cmd().(sessionLoadedMsg); ok {
			m.applySessionLoaded(loaded)
		}
	}
	found := false
	for _, item := range m.Messages.Items() {
		if strings.Contains(ansi.Strip(item.Render(100)), "first run failed") {
			found = true
		}
	}
	if !found {
		t.Fatal("new run discarded the previous deferred failure notification")
	}
}

func TestWorkerQuestionDuringHistoryLoadRestoresForegroundState(t *testing.T) {
	for _, nextRun := range []bool{false, true} {
		t.Run(map[bool]string{false: "idle", true: "next run"}[nextRun], func(t *testing.T) {
			m, err := NewModel(&windowSessionRuntime{})
			if err != nil {
				t.Fatal(err)
			}
			m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
			if nextRun {
				m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted, RunID: "first"})
			}
			load := m.loadSessionWindow(0, 0)
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventQuestionRequested, RunID: "task_worker",
				Payload: controlruntime.QuestionView{ID: "worker", SubAgentID: "worker", Questions: []controlruntime.QuestionItem{{Question: "Which output?", Custom: true}}}})
			m.QuestionBar.Type("keep-my-draft")
			want := stateReady
			if nextRun {
				m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventApprovalRequested, RunID: "first",
					Payload: controlruntime.ApprovalView{ID: "old", ToolName: "read"}})
				m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone, RunID: "first"})
				stale := load
				load = m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted, RunID: "second"})
				m.applySessionLoaded(sessionLoadResult(t, stale))
				want = stateProcessing
			}
			for tries := 0; tries < 3 && m.load.active; tries++ {
				load = m.applySessionLoaded(sessionLoadResult(t, load))
			}
			if m.load.active || !m.runtimePromptActive || len(m.runtimePrompts) != 1 || m.state != stateQuestioning ||
				!strings.Contains(m.QuestionBar.View(80, 30), "keep-my-draft") {
				t.Fatal("history refresh lost the worker question or retained an old foreground prompt")
			}
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventQuestionResolved, RunID: "task_worker", Payload: controlruntime.QuestionView{ID: "worker"}})
			if m.state != want || m.Messages.Processing != nextRun || m.processingPhase == phaseSessionLoading {
				t.Fatalf("after answering: state=%v want=%v processing=%t phase=%s", m.state, want, m.Messages.Processing, m.processingPhase)
			}
		})
	}
}

type busyWindowRuntime struct {
	windowSessionRuntime
	busy     bool
	attempts int
}

func (b *busyWindowRuntime) StartRun(ctx context.Context, input controlruntime.Input) (controlruntime.RunID, error) {
	b.attempts++
	if b.busy {
		return "", errors.New("another run is still active")
	}
	return b.tickFakeBot.StartRun(ctx, input)
}

func (b *busyWindowRuntime) StartRunIfCurrent(ctx context.Context, session string, input controlruntime.Input) (controlruntime.RunID, error) {
	if session != b.CurrentSessionID() {
		return "", errors.New("queued session changed")
	}
	return b.StartRun(ctx, input)
}

func TestPendingChatWaitsForRunThatStartsDuringHistoryLoad(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &busyWindowRuntime{}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.loadSessionMessages()
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	cmd = m.requestHistoryPage(-1)
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	cmd = m.startChat("queued input", nil)
	loaded := cmd().(sessionLoadedMsg)
	b.busy = true
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.Update(loaded)
	if b.attempts != 0 || len(m.queue.items) != 1 || m.state != stateProcessing || !m.Messages.Processing {
		t.Fatal("history completion submitted queued input into a live run and cleared its display")
	}
	b.busy = false
	m.Update(doneMsg{})
	if b.attempts != 1 || len(b.submitted) != 1 || len(m.queue.items) != 0 {
		t.Fatal("queued input was not resumed after the real completion")
	}
}

func TestFailedHistoryLoadDoesNotSubmitDeferredChat(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &busyWindowRuntime{}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.loadSessionMessages()
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	cmd = m.requestHistoryPage(-1)
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	m.startChat("queued input", nil)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.Update(doneMsg{})
	m.applySessionLoaded(sessionLoadedMsg{generation: m.load.generation, Window: history.Window{Err: errors.New("history unavailable")}})
	if b.attempts != 0 || len(m.queue.items) != 1 || !m.queue.managing {
		t.Fatal("failed history load should pause the unsent draft for review")
	}
}

func TestHistoryLoadPreservesNextDraft(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &busyWindowRuntime{}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	m.Update(sessionLoadResult(t, m.loadSessionMessages()))
	m.Update(sessionLoadResult(t, m.requestHistoryPage(-1)))
	m.Input.SetValue("first")
	_, load := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(tea.PasteMsg{Content: "second"})
	m.Update(sessionLoadResult(t, load))
	if len(b.submitted) != 1 || b.submitted[0] != "first" || m.Input.Value() != "second" {
		t.Fatalf("submitted %v, remaining draft %q", b.submitted, m.Input.Value())
	}
}

func TestHistoryRebuildPreservesPendingInteraction(t *testing.T) {
	for _, question := range []bool{false, true} {
		t.Run(map[bool]string{false: "approval", true: "question"}[question], func(t *testing.T) {
			m, err := NewModel(&immediateSessionRuntime{})
			if err != nil {
				t.Fatal(err)
			}
			m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
			m.transitionTo(stateProcessing)
			cmd := m.loadSessionMessages()
			loaded := cmd().(sessionLoadedMsg)
			want := stateConfirming
			if question {
				want = stateQuestioning
				m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventQuestionRequested, Payload: controlruntime.QuestionView{ID: "q", Questions: []controlruntime.QuestionItem{{Question: "choose", Options: []controlruntime.QuestionOption{{Label: "yes"}}}}}})
			} else {
				m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventApprovalRequested, Payload: controlruntime.ApprovalView{ID: "a", ToolName: "shell"}})
			}
			m.Update(tea.WindowSizeMsg{Width: 110, Height: 35})
			retry := m.applySessionLoaded(loaded)
			if retry == nil || m.state != want {
				t.Fatalf("history resize dismissed pending interaction: got state %v want %v", m.state, want)
			}
			m.applySessionLoaded(retry().(sessionLoadedMsg))
			if m.state != want {
				t.Fatal("loaded history dismissed pending interaction")
			}
		})
	}
}
