package tui

import (
	"fmt"
	"strings"
	"testing"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/internal/i18n"
	controlruntime "nekocode/runtime"
	"nekocode/tui/components/message"
)

func TestHistoryPageSchedulesSpinnerFromReady(t *testing.T) {
	m, err := NewModel(&windowSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(m.loadSessionMessages()().(sessionLoadedMsg))
	cmd := m.requestHistoryPage(-1)
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatal("history page must schedule both loading and the spinner")
	}
	var tick spinner.TickMsg
	var loaded sessionLoadedMsg
	hasTick, hasLoad := false, false
	for _, command := range batch {
		switch msg := command().(type) {
		case spinner.TickMsg:
			tick, hasTick = msg, true
		case sessionLoadedMsg:
			loaded, hasLoad = msg, true
		}
	}
	if !hasTick || !hasLoad {
		t.Fatalf("missing scheduled work: spinner=%v load=%v", hasTick, hasLoad)
	}
	before := m.Spinner.View()
	_, next := m.Update(tick)
	if m.Spinner.View() == before || next == nil {
		t.Fatal("scheduled tick must advance and continue the loading animation")
	}
	m.Update(loaded)
	if m.load.active || m.state != stateReady {
		t.Fatal("history load did not return to ready")
	}
	_, next = m.Update(tick)
	if next != nil {
		t.Fatal("loading animation must stop after the page is loaded")
	}
}

type windowSessionRuntime struct {
	tickFakeBot
	requests []int
	total    int
}

func (b *windowSessionRuntime) SessionMessages() []controlruntime.DisplayMessage {
	panic("full history must not be read")
}

func (b *windowSessionRuntime) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	b.requests = append(b.requests, before)
	total := b.total
	if total == 0 {
		total = 10000
	}
	end := before - 1
	if before == 0 {
		end = total
	}
	first := end - limit + 1
	if first < 1 {
		first = 1
	}
	var messages []controlruntime.DisplayMessage
	for i := first; i <= end; i++ {
		messages = append(messages, controlruntime.DisplayMessage{Sequence: i, Role: "user", Content: fmt.Sprint(i)})
	}
	return controlruntime.SessionHistoryWindow{Messages: messages, Before: first, End: end, Total: total, HasMore: first > 1}, nil
}

func TestSessionWindowPagesWithoutRetainingHistory(t *testing.T) {
	b := &windowSessionRuntime{}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.loadSessionMessages()
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	for i := 0; i < 20; i++ {
		cmd = m.requestHistoryPage(-1)
		if cmd == nil {
			t.Fatal("missing older page command")
		}
		m.applySessionLoaded(sessionLoadResult(t, cmd))
		if m.Messages.Len() > 102 {
			t.Fatalf("retained older page bodies: %d", m.Messages.Len())
		}
	}
	if m.history.Page != 20 || b.requests[1] != 9951 {
		t.Fatalf("wrong cursors: %v", b.requests)
	}
	cmd = m.requestHistoryPage(1)
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	if m.history.Page != 19 {
		t.Fatal("cannot navigate newer")
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "new input"}})
	cmd = m.handleDone(doneMsg{})
	if cmd == nil || !m.load.active {
		t.Fatal("completed run must refresh bounded latest window")
	}
}

func TestHistoryScrollTopIncludesFollowingMessages(t *testing.T) {
	for _, total := range []int{101, 201} {
		t.Run(fmt.Sprint(total), func(t *testing.T) {
			m, err := NewModel(&windowSessionRuntime{total: total})
			if err != nil {
				t.Fatal(err)
			}
			m.Update(tea.WindowSizeMsg{Width: 100, Height: 32})
			page := sessionLoadResult(t, m.loadSessionMessages())
			m.applySessionLoaded(page)
			for page.Raw.HasMore {
				m.Messages.ScrollToTop()
				_, cmd := m.Messages.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
				older := sessionLoadResult(t, cmd)
				if older.Raw.End < page.Raw.Before || older.Raw.Before >= page.Raw.Before {
					t.Fatalf("discontinuous older page: end %d, previous start %d", older.Raw.End, page.Raw.Before)
				}
				m.applySessionLoaded(older)
				page = older
			}
			m.Messages.ScrollToTop()
			top := ansi.Strip(m.Messages.Render())
			if !strings.Contains(top, "› 1 ") || !strings.Contains(top, "› 2 ") {
				t.Fatalf("top of history should show the first message and its successor: %q", top)
			}
			for m.history.Page > 0 {
				m.Messages.ScrollToBottom()
				_, cmd := m.Messages.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
				newer := sessionLoadResult(t, cmd)
				if newer.Raw.Before > page.Raw.End || newer.Raw.End <= page.Raw.End {
					t.Fatalf("discontinuous newer page: start %d, previous end %d", newer.Raw.Before, page.Raw.End)
				}
				m.applySessionLoaded(newer)
				page = newer
			}
			if page.Raw.End != total {
				t.Fatalf("ended at %d of %d records", page.Raw.End, total)
			}
		})
	}
}

// Internal events can fill entire raw pages without producing a visible item.
type hiddenHistoryRuntime struct {
	windowSessionRuntime
	firstMessage int
}

func (b *hiddenHistoryRuntime) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	page, err := b.windowSessionRuntime.SessionHistoryWindow(before, limit)
	for len(page.Messages) > 0 && page.Messages[0].Sequence < b.firstMessage {
		page.Messages = page.Messages[1:]
	}
	return page, err
}

func TestHiddenHistoryPrefixKeepsFirstVisiblePage(t *testing.T) {
	rt := &hiddenHistoryRuntime{windowSessionRuntime: windowSessionRuntime{total: 1401}, firstMessage: 1401}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 32})
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	previous := m.Messages
	before := ansi.Strip(previous.Render())
	if !strings.Contains(before, "1401") {
		t.Fatal(before)
	}
	_, cmd := previous.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	if m.Messages != previous || m.history.Page != 0 || ansi.Strip(m.Messages.Render()) != before {
		t.Fatalf("hidden prefix replaced visible history on page %d: %q", m.history.Page, ansi.Strip(m.Messages.Render()))
	}
	if _, cmd := m.Messages.Update(tea.KeyPressMsg{Code: tea.KeyUp}); cmd != nil {
		t.Fatal("repeated the exhausted history read")
	}
}

type telemetryWindowRuntime struct{ tickFakeBot }

func (b *telemetryWindowRuntime) SessionMessages() []controlruntime.DisplayMessage {
	panic("full history must not be read")
}

func (b *telemetryWindowRuntime) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	return controlruntime.SessionHistoryWindow{
		Messages: []controlruntime.DisplayMessage{{Role: "user", Content: "question", Sequence: 1}, {Role: "assistant", Content: "answer", Sequence: 2}},
		Before:   1, End: 2, Total: 2,
	}, nil
}

func TestCompletedHistoryRefreshKeepsTurnTelemetry(t *testing.T) {
	m, err := NewModel(&telemetryWindowRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "question"}})
	cmd := m.handleDone(doneMsg{content: "answer", metrics: controlruntime.MetricsSnapshot{
		TurnTotal: 1050, TurnInput: 1000, TurnCached: 900, TurnNew: 100, TurnOutput: 50, TurnCacheReported: true,
	}})
	m.applySessionLoaded(sessionLoadResult(t, cmd))

	items := m.Messages.Items()
	if _, ok := items[len(items)-1].(*message.AssistantMessageItem); !ok {
		t.Fatalf("last item = %T, want assistant", items[len(items)-1])
	}
	rendered := ansi.Strip(m.Messages.Render())
	for _, want := range []string{"缓存 900", "未缓存 100", "本次命中 90.00%"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("refreshed assistant telemetry missing %q: %s", want, rendered)
		}
	}
}

func TestLatestTelemetrySurvivesReloadButDoesNotLeakToOlderPage(t *testing.T) {
	m, err := NewModel(&telemetryWindowRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	m.history.Telemetry = &controlruntime.MetricsSnapshot{TurnInput: 1000, TurnOutput: 50}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionWindow(0, 0)))
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionWindow(0, 0)))
	if !strings.Contains(ansi.Strip(m.Messages.Render()), "总计") {
		t.Fatal("latest telemetry disappeared after reload")
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionWindow(2, 1)))
	if strings.Contains(ansi.Strip(m.Messages.Render()), "总计") {
		t.Fatal("latest telemetry leaked to an older page")
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionWindow(0, 0)))
	if !strings.Contains(ansi.Strip(m.Messages.Render()), "总计") {
		t.Fatal("latest telemetry disappeared after paging back")
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	if strings.Contains(ansi.Strip(m.Messages.Render()), "总计") {
		t.Fatal("telemetry leaked into a newly loaded session")
	}
}

func TestQueuedChatStartsAfterConcurrentControlRunCompletes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &windowSessionRuntime{}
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
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleDone(doneMsg{})
	m.Update(loaded)
	if len(b.submitted) != 1 || b.submitted[0] != "queued input" || len(m.queue.items) != 0 {
		t.Fatal("queued chat was stranded after deferred control completion")
	}
}

// Execute the load command inside a batch without starting an unrelated tick loop.
func sessionLoadResult(t *testing.T, cmd tea.Cmd) sessionLoadedMsg {
	t.Helper()
	switch msg := cmd().(type) {
	case sessionLoadedMsg:
		return msg
	case tea.BatchMsg:
		for _, command := range msg {
			if loaded, ok := command().(sessionLoadedMsg); ok {
				return loaded
			}
		}
	}
	t.Fatal("command did not schedule a history load")
	return sessionLoadedMsg{}
}

func TestFailedTurnDoesNotRestorePreviousTurnTelemetry(t *testing.T) {
	m, err := NewModel(&telemetryWindowRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	m.history.Telemetry = &controlruntime.MetricsSnapshot{TurnInput: 1000, TurnOutput: 50}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionWindow(0, 0)))
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "next question"}})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunFailed, Payload: controlruntime.RunResult{Error: "failed"}})
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionWindow(0, 0)))
	if strings.Contains(ansi.Strip(m.Messages.Render()), "总计") {
		t.Fatal("previous turn telemetry restored after a failed turn")
	}
}

func TestHistoryWorkerCannotRestoreTelemetryFromPreviousRun(t *testing.T) {
	m, err := NewModel(&telemetryWindowRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	m.history.Telemetry = &controlruntime.MetricsSnapshot{TurnInput: 1000, TurnOutput: 50}
	load := m.loadSessionWindow(0, 0)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	loaded := sessionLoadResult(t, load)
	retry := m.applySessionLoaded(loaded)
	if retry == nil || !m.load.active {
		t.Fatal("history worker with stale telemetry must be rebuilt")
	}
	m.applySessionLoaded(sessionLoadResult(t, retry))
	if strings.Contains(ansi.Strip(m.Messages.Render()), "总计") {
		t.Fatal("in-flight history restored previous run telemetry")
	}
}

type retryWindowRuntime struct {
	windowSessionRuntime
	failNext bool
}

func (b *retryWindowRuntime) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	if b.failNext {
		b.failNext = false
		return controlruntime.SessionHistoryWindow{}, fmt.Errorf("temporary history read failure")
	}
	return b.windowSessionRuntime.SessionHistoryWindow(before, limit)
}

func TestFailedHistoryPageCanRetryWithoutSkipping(t *testing.T) {
	b := &retryWindowRuntime{}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	before, _, _ := m.history.Target(-1)
	b.failNext = true
	m.applySessionLoaded(sessionLoadResult(t, m.requestHistoryPage(-1)))
	if m.load.active || m.state != stateReady || m.history.Page != 0 {
		t.Fatal("failed page left the session busy or advanced the page")
	}
	m.applySessionLoaded(sessionLoadResult(t, m.requestHistoryPage(-1)))
	if m.load.active || m.state != stateReady || m.history.Page != 1 {
		t.Fatal("failed page could not be retried")
	}
	if len(b.requests) != 2 || b.requests[1] != before {
		t.Fatalf("retry skipped a history window: %v", b.requests)
	}
}

func TestSameHistoryWindowRefreshPreservesManualReadingPosition(t *testing.T) {
	m, err := NewModel(&windowSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	m.Messages.ScrollBy(-5)
	m.Messages.SetFollow(false)
	wantIndex, wantLine := m.Messages.ViewportAnchor()
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionWindow(0, 0)))
	index, line := m.Messages.ViewportAnchor()
	if m.Messages.Follow || index != wantIndex || line != wantLine {
		t.Fatalf("refresh moved manual reading position: %d,%d -> %d,%d, follow=%v", wantIndex, wantLine, index, line, m.Messages.Follow)
	}
}

type completedTurnWindowRuntime struct {
	tickFakeBot
	history []controlruntime.DisplayMessage
}

func (b *completedTurnWindowRuntime) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	for i := range b.history {
		b.history[i].Sequence = i + 1
	}
	return controlruntime.SessionHistoryWindow{Messages: b.history, Before: 1, End: len(b.history), Total: len(b.history)}, nil
}

func TestRestoredSessionKeepsCompletionMissingFromHistory(t *testing.T) {
	for _, persisted := range []string{"none", "input", "complete"} {
		for _, metered := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/metered=%v", persisted, metered), func(t *testing.T) {
				b := &completedTurnWindowRuntime{history: []controlruntime.DisplayMessage{{Role: "user", Content: "previous question"}, {Role: "assistant", Content: "previous answer"}}}
				m, err := NewModel(b)
				if err != nil {
					t.Fatal(err)
				}
				m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
				m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
				m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
				m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "new question", Source: controlruntime.SourceRef{Kind: "tui"}}})
				const reply = "reply must remain visible"
				m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: reply}})
				if persisted != "none" {
					b.history = append(b.history, controlruntime.DisplayMessage{Role: "user", Content: "new question"})
				}
				if persisted == "complete" {
					b.history = append(b.history, controlruntime.DisplayMessage{Role: "assistant", Content: reply})
				}
				var metrics controlruntime.MetricsSnapshot
				if metered {
					metrics = controlruntime.MetricsSnapshot{TurnInput: 1000, TurnOutput: 12}
				}
				cmd := m.handleDone(doneMsg{content: reply, metrics: metrics})
				if m.load.active {
					m.applySessionLoaded(sessionLoadResult(t, cmd))
				}
				clean := ansi.Strip(m.View().Content)
				if !strings.Contains(clean, reply) {
					t.Fatalf("history refresh erased the completion: %q", clean)
				}
				var all strings.Builder
				for _, item := range m.Messages.Items() {
					all.WriteString(ansi.Strip(item.Render(80)))
				}
				if strings.Count(all.String(), reply) != 1 || strings.Count(all.String(), "new question") != 1 {
					t.Fatalf("completed turn was lost or duplicated: %q", all.String())
				}
				m.applySessionLoaded(sessionLoadResult(t, m.loadSessionWindow(0, 0)))
				if !strings.Contains(ansi.Strip(m.View().Content), reply) {
					t.Fatal("reloading history erased the transient completion")
				}
			})
		}
	}
}

func TestHistoryWorkerRetainsPriorErrorDuringNextRun(t *testing.T) {
	b := &completedTurnWindowRuntime{history: []controlruntime.DisplayMessage{{Role: "user", Content: "previous question"}, {Role: "assistant", Content: "previous answer"}}}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "failed question"}})
	m.applySessionLoaded(sessionLoadResult(t, m.handleDone(doneMsg{content: "quota error"})))
	load := m.loadSessionWindow(0, 0)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	retry := m.applySessionLoaded(sessionLoadResult(t, load))
	if retry == nil || !m.load.active {
		t.Fatal("worker with a stale active turn was accepted")
	}
	m.applySessionLoaded(sessionLoadResult(t, retry))
	found := false
	for _, item := range m.Messages.Items() {
		if strings.Contains(ansi.Strip(item.Render(80)), "quota error") {
			found = true
		}
	}
	if !found || m.state != stateProcessing {
		t.Fatal("history worker discarded the prior error or ended the new run")
	}
}

func TestUnpersistedTurnSurvivesFollowingRun(t *testing.T) {
	b := &completedTurnWindowRuntime{history: []controlruntime.DisplayMessage{{Role: "user", Content: "old question"}, {Role: "assistant", Content: "old answer"}}}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "failed question"}})
	m.applySessionLoaded(sessionLoadResult(t, m.handleDone(doneMsg{content: "first quota error"})))
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "successful question"}})
	b.history = append(b.history, controlruntime.DisplayMessage{Role: "user", Content: "successful question"}, controlruntime.DisplayMessage{Role: "assistant", Content: "successful answer"})
	m.applySessionLoaded(sessionLoadResult(t, m.handleDone(doneMsg{content: "successful answer"})))
	var all strings.Builder
	for _, item := range m.Messages.Items() {
		all.WriteString(ansi.Strip(item.Render(80)))
	}
	text := all.String()
	for _, want := range []string{"failed question", "first quota error", "successful question", "successful answer"} {
		if strings.Count(text, want) != 1 {
			t.Fatalf("turn was erased or duplicated: %q", want)
		}
	}
	if strings.Index(text, "first quota error") > strings.Index(text, "successful question") {
		t.Fatal("transient turn moved after the following persisted turn")
	}
}

// Coordinator notifications occupy a raw transcript sequence but are hidden
// from visible session history. This matches the standard runtime projection.
type coordinatorHistoryRuntime struct {
	completedTurnWindowRuntime
	rawTotal int
}

func (b *coordinatorHistoryRuntime) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	return controlruntime.SessionHistoryWindow{Messages: b.history, Before: 1, End: b.rawTotal, Total: b.rawTotal}, nil
}

func TestCoordinatorCompletionReconcilesHiddenInputWithoutDuplicate(t *testing.T) {
	for _, persisted := range []bool{false, true} {
		t.Run(fmt.Sprintf("persisted=%v", persisted), func(t *testing.T) {
			b := &coordinatorHistoryRuntime{completedTurnWindowRuntime: completedTurnWindowRuntime{history: []controlruntime.DisplayMessage{
				{Role: "user", Content: "check background work", Sequence: 1},
				{Role: "assistant", Content: "previous response", Sequence: 2},
			}}, rawTotal: 2}
			m, err := NewModel(b)
			if err != nil {
				t.Fatal(err)
			}
			m.Update(tea.WindowSizeMsg{Width: 100, Height: 32})
			m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "后台任务已返回结果，正在验收。", Source: controlruntime.SourceRef{Kind: "task_completion"}}})
			const reply = "前端回归检查已返回。核心结论：验收结果仅显示一次。"
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: reply}})
			b.rawTotal = 3 // the hidden runtime notification
			if persisted {
				b.history = append(b.history, controlruntime.DisplayMessage{Role: "assistant", Content: reply, Sequence: 4})
				b.rawTotal = 4
			}
			cmd := m.handleDone(doneMsg{content: reply, metrics: controlruntime.MetricsSnapshot{TurnInput: 185200, TurnOutput: 366}})
			m.applySessionLoaded(sessionLoadResult(t, cmd))
			assertOnce := func() {
				t.Helper()
				var text strings.Builder
				for _, item := range m.Messages.Items() {
					text.WriteString(ansi.Strip(item.Render(100)))
				}
				if got := strings.Count(text.String(), reply); got != 1 {
					t.Fatalf("coordinator reply rendered %d times: %s", got, text.String())
				}
				if got := strings.Count(text.String(), "185.6k tok"); got != 1 {
					t.Fatalf("coordinator usage footer rendered %d times: %s", got, text.String())
				}
			}
			assertOnce()
			if !persisted {
				b.history = append(b.history, controlruntime.DisplayMessage{Role: "assistant", Content: reply, Sequence: 4})
				b.rawTotal = 4
			}
			m.applySessionLoaded(sessionLoadResult(t, m.loadSessionWindow(0, 0)))
			assertOnce()
			if m.history.PendingCount() != 0 {
				t.Fatal("committed coordinator reply remained in transient history")
			}
		})
	}
}

func TestRepeatedCoordinatorRepliesRemainSeparateTurns(t *testing.T) {
	const reply = "Still reviewing background work."
	b := &coordinatorHistoryRuntime{completedTurnWindowRuntime: completedTurnWindowRuntime{history: []controlruntime.DisplayMessage{
		{Role: "user", Content: "review", Sequence: 1}, {Role: "assistant", Content: reply, Sequence: 2},
	}}, rawTotal: 2}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 32})
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "后台任务已返回结果，正在验收。", Source: controlruntime.SourceRef{Kind: "task_completion"}}})
	b.rawTotal = 3
	cmd := m.handleDone(doneMsg{content: reply, metrics: controlruntime.MetricsSnapshot{TurnInput: 1000, TurnOutput: 12}})
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	var text strings.Builder
	for _, item := range m.Messages.Items() {
		text.WriteString(ansi.Strip(item.Render(100)))
	}
	if got := strings.Count(text.String(), reply); got != 2 {
		t.Fatalf("separate identical replies collapsed: count=%d %s", got, text.String())
	}
	b.history = append(b.history, controlruntime.DisplayMessage{Role: "assistant", Content: reply, Sequence: 4})
	b.rawTotal = 4
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionWindow(0, 0)))
	text.Reset()
	for _, item := range m.Messages.Items() {
		text.WriteString(ansi.Strip(item.Render(100)))
	}
	if got := strings.Count(text.String(), reply); got != 2 || m.history.PendingCount() != 0 {
		t.Fatalf("separate committed turns were duplicated or lost: count=%d transient=%d %s", got, m.history.PendingCount(), text.String())
	}
}

func TestHistoryWindowRejectsMissingSequence(t *testing.T) {
	b := &coordinatorHistoryRuntime{completedTurnWindowRuntime: completedTurnWindowRuntime{history: []controlruntime.DisplayMessage{{Role: "assistant", Content: "incomplete"}}}, rawTotal: 1}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	result := sessionLoadResult(t, m.loadSessionMessages())
	if result.Err == nil || !strings.Contains(result.Err.Error(), "sequence") {
		t.Fatalf("missing sequence: %v", result.Err)
	}
}

type groupedShellHistory struct{ tickFakeBot }

func (*groupedShellHistory) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	if before != 0 {
		return controlruntime.SessionHistoryWindow{}, fmt.Errorf("unexpected page change")
	}
	start := max(1, 124-limit)
	page := controlruntime.SessionHistoryWindow{Before: start, End: 123, Total: 123, HasMore: start > 1}
	if start == 1 {
		page.Messages = append(page.Messages, controlruntime.DisplayMessage{Sequence: 1, Role: "user", Content: "question"})
	}
	answer := controlruntime.DisplayMessage{Sequence: 123, Role: "assistant", Content: strings.Repeat("answer\n", 40) + "final line"}
	for i := 0; i < 52; i++ {
		if 3+i*2 >= start {
			answer.Blocks = append(answer.Blocks, controlruntime.DisplayBlock{ToolName: "shell", Content: "hidden output"})
		}
	}
	page.Messages = append(page.Messages, answer)
	return page, nil
}

func TestLongShellTurnKeepsQuestionSummaryAndAnswer(t *testing.T) {
	m, err := NewModel(&groupedShellHistory{})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 32})
	m.setLanguage(i18n.Chinese)
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	if !strings.Contains(ansi.Strip(m.Messages.Render()), "final line") {
		t.Fatal("missing answer")
	}
	m.Messages.ScrollToTop()
	_, cmd := m.Messages.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	top := ansi.Strip(m.Messages.Render())
	if cmd != nil || !strings.Contains(top, "question") || !strings.Contains(top, "52 次调用") || strings.Contains(top, "hidden output") {
		t.Fatal(top)
	}
}

func TestHistoryScrollCrossesWindowOneLineAtATime(t *testing.T) {
	m, err := NewModel(&windowSessionRuntime{total: 301})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 32})
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	for _, direction := range []int{-1, 1} {
		key := tea.KeyUp
		if direction < 0 {
			m.Messages.ScrollToTop()
		} else {
			m.Messages.ScrollToBottom()
			key = tea.KeyDown
		}
		rows := func() []string { return strings.Split(ansi.Strip(m.Messages.Render()), "\n") }
		before := rows()
		_, cmd := m.Messages.Update(tea.KeyPressMsg{Code: key})
		m.applySessionLoaded(sessionLoadResult(t, cmd))
		after := rows()
		if direction < 0 {
			before, after = after, before
		}
		if strings.Join(before[1:], "\n") != strings.Join(after[:len(after)-1], "\n") {
			t.Fatalf("viewport jumped: %q -> %q", before, after)
		}
	}
}

// byteCappedToolHistory simulates a session where large shell JSONL records hit
// the raw disk byte cap after ~60 records, returning only one 3-line collapsed
// shell summary per raw read even when limit is larger.
type byteCappedToolHistory struct{ tickFakeBot }

func (*byteCappedToolHistory) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	const total = 240
	end := total
	if before > 0 {
		end = before - 1
	}
	// Simulate a raw byte cap of 60 records regardless of larger limit.
	span := min(limit, 60)
	start := max(1, end-span+1)
	page := controlruntime.SessionHistoryWindow{Before: start, End: end, Total: total, HasMore: start > 1}
	switch {
	case end > 120:
		// Pure shell-call stretch split across two byte-capped chunks (121..180 and 181..240).
		blocks := make([]controlruntime.DisplayBlock, 0, 30)
		for range 30 {
			blocks = append(blocks, controlruntime.DisplayBlock{ToolName: "shell", Content: "output"})
		}
		page.Messages = []controlruntime.DisplayMessage{{Sequence: end, Role: "assistant", RoleID: "builtin/default", Blocks: blocks}}
	default:
		// Older conversation above the shell stretch fills the viewport.
		for seq := start; seq <= end; seq += 2 {
			page.Messages = append(page.Messages,
				controlruntime.DisplayMessage{Sequence: seq, Role: "user", Content: fmt.Sprintf("user prompt %d", seq)},
				controlruntime.DisplayMessage{Sequence: min(end, seq+1), Role: "assistant", RoleID: "builtin/default", Content: fmt.Sprintf("assistant reply %d", seq+1)},
			)
		}
	}
	return page, nil
}

func TestByteCappedToolHeavyHistoryStitchesToFillViewport(t *testing.T) {
	m, err := NewModel(&byteCappedToolHistory{})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 32})
	m.setLanguage(i18n.Chinese)
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))

	if m.Messages.TotalContentHeight() <= m.Messages.Height() {
		t.Fatalf("byte-capped shell stretch left viewport underfilled: content=%d viewport=%d", m.Messages.TotalContentHeight(), m.Messages.Height())
	}
	rendered := ansi.Strip(m.Messages.Render())
	if !strings.Contains(rendered, "60 次调用") {
		t.Fatalf("expected split shell chunks (30+30) to merge into one 60-call group, got:\n%s", rendered)
	}
	if !strings.Contains(rendered, "user prompt") {
		t.Fatalf("expected stitched older conversation to appear above shell block, got:\n%s", rendered)
	}
}
