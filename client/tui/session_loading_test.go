package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components/block"
	controlruntime "nekocode/runtime"
)

type delayedSessionRuntime struct {
	tickFakeBot
	entered chan struct{}
	release chan struct{}
}

func (b *delayedSessionRuntime) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	close(b.entered)
	<-b.release
	return controlruntime.SessionHistoryWindow{Before: 1, End: 2, Total: 2, Messages: []controlruntime.DisplayMessage{{Sequence: 1, Role: "user", Content: "restored question"}, {Sequence: 2, Role: "assistant", Content: "restored answer"}}}, nil
}

func TestSessionChangedDoesNotBlockEventLoop(t *testing.T) {
	b := &delayedSessionRuntime{entered: make(chan struct{}), release: make(chan struct{})}
	defer close(b.release)
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan tea.Cmd, 1)
	go func() {
		done <- m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSessionChanged, Payload: controlruntime.SessionPayload{ID: "second", Reason: "resume", ChangedID: "second", CurrentChanged: true}})
	}()
	select {
	case cmd := <-done:
		if cmd == nil {
			t.Fatal("session load must schedule background work")
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("session change blocked event loop while reading history")
	}
}

func TestSessionChangeRetiresOpenAgentMenu(t *testing.T) {
	b := &commandFakeBot{menus: map[string]controlruntime.CommandMenu{
		"/a2a": {Items: []controlruntime.CommandMenuItem{{Label: "writer", Value: "/a2a check writer", Submit: true}}},
	}}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("/a2a")
	if !m.openCommandMenu("/a2a") {
		t.Fatal("menu not open")
	}
	m.picker.Back = []string{"/"}
	for _, reason := range []string{"rename", "delete"} {
		m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSessionChanged, Payload: controlruntime.SessionPayload{
			Reason: reason, ChangedID: "other", CurrentChanged: false,
		}})
		if !m.Suggestions.IsMenu() {
			t.Fatalf("%s dismissed active menu", reason)
		}
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSessionChanged, Payload: controlruntime.SessionPayload{
		ID: "second", Reason: "resume", CurrentChanged: true,
	}})
	if m.Suggestions.Visible() || len(m.picker.Back) != 0 || m.Input.Value() != "/a2a" {
		t.Fatalf("old menu visible=%v back=%v draft=%q", m.Suggestions.Visible(), m.picker.Back, m.Input.Value())
	}
}

type switchingMenuRuntime struct {
	commandFakeBot
	current, switchBeforeAdmission string
}

func (r *switchingMenuRuntime) CurrentSessionID() string { return r.current }

func (r *switchingMenuRuntime) StartRunIfCurrent(ctx context.Context, id string, input controlruntime.Input) (controlruntime.RunID, error) {
	if id != r.current {
		return "", fmt.Errorf("session changed")
	}
	return r.StartRun(ctx, input)
}

func (r *switchingMenuRuntime) SteerRunIfCurrent(ctx context.Context, id string, input controlruntime.Input) error {
	_, err := r.StartRunIfCurrent(ctx, id, input)
	return err
}

func (r *switchingMenuRuntime) ExecuteInteractiveCommandIfCurrent(context.Context, string, string) (string, controlruntime.LocalCommandResult, error) {
	if r.switchBeforeAdmission != "" {
		r.current = r.switchBeforeAdmission
	}
	return "", controlruntime.LocalCommandRequiresIdle, nil
}

func TestTypedInputStaysWithDisplayedSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name, input string
		key         rune
	}{
		{"submit", "/a2a disable writer", tea.KeyEnter},
		{"queue", "/a2a disable writer", tea.KeyTab},
		{"open", "/a2a", tea.KeyEnter},
		{"plain submit", "notes for this session", tea.KeyEnter},
		{"plain queue", "queued notes for this session", tea.KeyTab},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &switchingMenuRuntime{current: "first", commandFakeBot: commandFakeBot{menus: map[string]controlruntime.CommandMenu{
				"/a2a": {Items: []controlruntime.CommandMenuItem{{Label: "writer", Value: "/a2a disable writer", Submit: true}}},
			}}}
			m, err := NewModel(r)
			if err != nil {
				t.Fatal(err)
			}
			if tc.key == tea.KeyTab {
				m.transitionTo(stateProcessing)
			}
			m.Update(tea.PasteMsg{Content: tc.input})
			r.current = "second"
			queueKey(m, tc.key, 0)
			if m.Suggestions.IsMenu() || len(r.submittedInputs()) != 0 || len(m.queue.items) != 0 || m.Input.Value() != tc.input {
				t.Fatalf("before switch notification: menu=%v submitted=%v queue=%d draft=%q", m.Suggestions.IsMenu(), r.submittedInputs(), len(m.queue.items), m.Input.Value())
			}
			reload := m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSessionChanged, Payload: controlruntime.SessionPayload{ID: "second", Reason: "resume", CurrentChanged: true}})
			queueKey(m, tc.key, 0)
			if m.Suggestions.IsMenu() || len(r.submittedInputs()) != 0 || len(m.queue.items) != 0 || m.Input.Value() != tc.input {
				t.Fatalf("while the old history is still displayed: menu=%v submitted=%v queue=%d draft=%q", m.Suggestions.IsMenu(), r.submittedInputs(), len(m.queue.items), m.Input.Value())
			}
			m.Update(reload())
			queueKey(m, tc.key, 0)
			switch tc.name {
			case "submit", "plain submit":
				if got := r.submittedInputs(); len(got) != 1 || got[0] != tc.input {
					t.Fatalf("after reload submitted=%v", got)
				}
			case "queue", "plain queue":
				if len(m.queue.items) != 1 || m.queue.session != "second" {
					t.Fatalf("after reload queue=%d session=%q", len(m.queue.items), m.queue.session)
				}
				r.current = "third"
				m.transitionTo(stateReady)
				m.dispatchQueued()
				if len(m.queue.items) != 0 || len(r.submittedInputs()) != 0 {
					t.Fatal("queue crossed another session switch")
				}
			case "open":
				if !m.Suggestions.IsMenu() {
					t.Fatal("menu unavailable after reload")
				}
			}
		})
	}
}

func TestSteeringKeepsDraftOnSessionSwitchDuringAdmission(t *testing.T) {
	for _, owner := range []string{"", "first"} {
		r := &switchingMenuRuntime{current: owner, switchBeforeAdmission: "second"}
		m, err := NewModel(r)
		if err != nil {
			t.Fatal(err)
		}
		m.transitionTo(stateProcessing)
		m.Input.SetValue("first session only")
		queueKey(m, tea.KeyEnter, 0)
		if r.current != "second" || len(r.submittedInputs()) != 0 || m.Input.Value() != "first session only" {
			t.Fatalf("owner=%q current=%q submitted=%v draft=%q", owner, r.current, r.submittedInputs(), m.Input.Value())
		}
	}
}

func TestTypedAgentCommandChecksSessionAgainAtAdmission(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := &switchingMenuRuntime{}
	m, err := NewModel(r)
	if err != nil {
		t.Fatal(err)
	}
	// The first turn creates an ID without switching the TUI to another conversation.
	r.current = "first"
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted, SessionID: r.current, Source: controlruntime.SourceRef{Kind: "tui"}})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone})
	const cmd = "/a2a disable writer"
	m.Update(tea.PasteMsg{Content: cmd})
	queueKey(m, tea.KeyEnter, 0)
	if got := r.submittedInputs(); len(got) != 1 || got[0] != cmd {
		t.Fatalf("first session command was not admitted: %v", got)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone})
	r.switchBeforeAdmission = "second"
	m.Update(tea.PasteMsg{Content: cmd})
	queueKey(m, tea.KeyEnter, 0)
	if r.current != "second" || len(r.submittedInputs()) != 1 || m.Input.Value() != cmd {
		t.Fatalf("switch during Enter: session=%q submitted=%v draft=%q", r.current, r.submittedInputs(), m.Input.Value())
	}
}

func TestOldMenuCannotExecuteOrQueueBeforeSessionNotification(t *testing.T) {
	for _, key := range []rune{tea.KeyEnter, tea.KeyTab} {
		r := &switchingMenuRuntime{current: "first", commandFakeBot: commandFakeBot{menus: map[string]controlruntime.CommandMenu{
			"/a2a": {Items: []controlruntime.CommandMenuItem{{Label: "writer", Value: "/a2a disable writer", Submit: true}}},
		}}}
		m, err := NewModel(r)
		if err != nil {
			t.Fatal(err)
		}
		if key == tea.KeyTab {
			m.transitionTo(stateProcessing)
		}
		m.Input.SetValue("/a2a")
		if !m.openCommandMenu("/a2a") {
			t.Fatal("menu not open")
		}
		r.current = "second"
		queueKey(m, key, 0)
		if m.Suggestions.IsMenu() || len(r.submittedInputs()) != 0 || len(m.queue.items) != 0 {
			t.Errorf("after switch key %v: menu=%v submitted=%v queued=%d", key, m.Suggestions.IsMenu(), r.submittedInputs(), len(m.queue.items))
		}
	}
}

func TestSessionLoadKeepsSpinnerAliveAndDefersCompletion(t *testing.T) {
	b := &delayedSessionRuntime{entered: make(chan struct{}), release: make(chan struct{})}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	cmd := m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSessionChanged, Payload: controlruntime.SessionPayload{ID: "second", Reason: "resume", ChangedID: "second", CurrentChanged: true}})
	result := make(chan tea.Msg, 1)
	go func() { result <- cmd() }()
	select {
	case <-b.entered:
	case <-time.After(time.Second):
		close(b.release)
		t.Fatal("background load did not start")
	}
	before := m.Spinner.View()
	m.handleSpinnerTick(spinner.TickMsg{})
	if before == m.Spinner.View() {
		close(b.release)
		t.Fatal("spinner did not advance while history blocked")
	}
	m.handleDone(doneMsg{})
	if !m.load.active || m.load.done == nil || m.state != stateProcessing {
		close(b.release)
		t.Fatal("completion discarded loading state")
	}
	close(b.release)
	var loaded tea.Msg
	select {
	case loaded = <-result:
	case <-time.After(time.Second):
		t.Fatal("history never finished")
	}
	m.Update(loaded)
	if m.load.active || m.load.done != nil || m.state != stateReady {
		t.Fatal("loading/completion state not settled")
	}
	if m.Messages.Len() != 2 || !strings.Contains(ansi.Strip(m.Messages.Render()), "restored answer") {
		t.Fatalf("restored history lost: items=%d render=%q", m.Messages.Len(), ansi.Strip(m.Messages.Render()))
	}
}

type immediateSessionRuntime struct{ tickFakeBot }

func (*immediateSessionRuntime) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	return controlruntime.SessionHistoryWindow{Before: 1, End: 1, Total: 1, Messages: []controlruntime.DisplayMessage{{Sequence: 1, Role: "user", Content: "latest history"}}}, nil
}

func TestStaleSessionLoadCannotReplaceNewLoad(t *testing.T) {
	m, err := NewModel(&immediateSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	first := m.loadSessionMessages()
	second := m.loadSessionMessages()
	firstResult := first().(sessionLoadedMsg)
	m.applySessionLoaded(firstResult)
	if !m.load.active {
		t.Fatal("stale result ended current load")
	}
	secondResult := second().(sessionLoadedMsg)
	m.applySessionLoaded(secondResult)
	if m.load.active || m.Messages.Len() != 1 || m.state != stateReady {
		t.Fatal("newest load not applied")
	}
}

type switchingHistoryRuntime struct {
	switchingMenuRuntime
	cursors       []int
	nextPageOwner string
}

func (r *switchingHistoryRuntime) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	r.cursors = append(r.cursors, before)
	owner := r.current
	if r.nextPageOwner != "" {
		owner, r.nextPageOwner = r.nextPageOwner, ""
	}
	seq := 2
	if before > 0 {
		seq = before - 1
	}
	return controlruntime.SessionHistoryWindow{
		SessionID: &owner, Before: seq, End: seq, Total: 2, HasMore: seq > 1,
		Messages: []controlruntime.DisplayMessage{{Role: "user", Sequence: seq, Content: owner + " history"}},
	}, nil
}

func TestSessionPageFromInterveningSelectionNeverDisplayed(t *testing.T) {
	rt := &switchingHistoryRuntime{switchingMenuRuntime: switchingMenuRuntime{current: "first"}}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
	// The session was second at transcript read time, and first again by display.
	rt.nextPageOwner = "second"
	retry := m.applySessionLoaded(sessionLoadResult(t, m.requestHistoryPage(-1)))
	if !m.load.active || retry == nil || strings.Contains(m.Messages.Render(), "second history") {
		t.Fatal("history from an intervening selection was accepted")
	}
	m.applySessionLoaded(sessionLoadResult(t, retry))
	if m.history.Page != 1 || m.history.Before != 1 || m.displayedSession != "first" || !strings.Contains(m.Messages.Render(), "first history") {
		t.Fatal("the requested page was not restored")
	}
}

func TestSessionSwitchDuringPaginationRestartsAtLatest(t *testing.T) {
	for _, when := range []string{"before read", "before display"} {
		t.Run(when, func(t *testing.T) {
			rt := &switchingHistoryRuntime{switchingMenuRuntime: switchingMenuRuntime{current: "first"}}
			m, err := NewModel(rt)
			if err != nil {
				t.Fatal(err)
			}
			m.applySessionLoaded(sessionLoadResult(t, m.loadSessionMessages()))
			older := m.requestHistoryPage(-1)
			if when == "before read" {
				rt.current = "second"
			}
			page := sessionLoadResult(t, older)
			rt.current = "second"
			reload := m.applySessionLoaded(page)
			if !m.load.active || reload == nil || m.displayedSession != "first" {
				t.Fatalf("old page accepted: loading=%v display=%q page=%d", m.load.active, m.displayedSession, m.history.Page)
			}
			m.applySessionLoaded(sessionLoadResult(t, reload))
			if m.displayedSession != "second" || m.history.Page != 0 || rt.cursors[len(rt.cursors)-1] != 0 {
				t.Fatalf("switched session inherited old page: display=%q page=%d cursors=%v", m.displayedSession, m.history.Page, rt.cursors)
			}
		})
	}
}

func TestResizedSessionLoadRebuildsInBackground(t *testing.T) {
	m, err := NewModel(&immediateSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.loadSessionMessages()
	result := cmd().(sessionLoadedMsg)
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 35})
	rebuild := m.applySessionLoaded(result)
	if rebuild == nil || !m.load.active {
		t.Fatal("resize must rebuild off event loop")
	}
	m.applySessionLoaded(rebuild().(sessionLoadedMsg))
	if m.load.active || m.Messages.Width() != 110 || m.Messages.Height() <= 0 || m.state != stateReady {
		t.Fatal("history restored at wrong size")
	}
}

func TestSessionLoadWaitsForActualRunCompletion(t *testing.T) {
	m, err := NewModel(&immediateSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	cmd := m.loadSessionMessages()
	m.applySessionLoaded(cmd().(sessionLoadedMsg))
	if m.load.active || m.state != stateProcessing {
		t.Fatal("load completion finished a live run")
	}
	m.handleDone(doneMsg{})
	if m.state != stateReady {
		t.Fatal("actual run completion did not release input")
	}
}

func TestSessionLoadPreservesInFlightStreamAndTools(t *testing.T) {
	m, err := NewModel(&immediateSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	cmd := m.loadSessionMessages()
	loaded := cmd().(sessionLoadedMsg)
	m.Messages.ProcessToolBlock(block.ContentBlock{Type: block.BlockTool, ToolName: "read", Content: "pending tool"})
	m.Messages.ProcessStreamText("before refresh")
	m.applySessionLoaded(loaded)
	if !m.Messages.Processing {
		t.Fatal("restoring history removed the live processing item")
	}
	m.Messages.ProcessStreamText(" after refresh")
	if got := m.Messages.AccumulatedText(); !strings.Contains(got, "before refresh") || !strings.Contains(got, "after refresh") {
		t.Fatalf("lost live deltas: %q", got)
	}
	blocks := m.Messages.ProcessingBlocks()
	found := false
	for _, b := range blocks {
		if b.ToolName == "read" {
			found = true
		}
	}
	if !found {
		t.Fatal("restoring history lost the pending tool")
	}
}

func TestSessionLoadHintDelayAndCompletion(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "failure"}[fail], func(t *testing.T) {
			m, err := NewModel(&windowSessionRuntime{})
			if err != nil {
				t.Fatal(err)
			}
			m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
			m.applySessionLoaded(m.loadSessionMessages()().(sessionLoadedMsg))
			m.Messages.ScrollToTop()
			load := m.loadSessionWindow(9901, 1)
			started := m.load.started
			normal := m.Header.View()
			if got := m.sessionHeaderView(started.Add(sessionLoadHintDelay - time.Nanosecond)); got != normal {
				t.Fatal("fast history reads must not flash a header hint")
			}
			scrollY, height := m.Messages.ScrollY(), m.Messages.Height()
			slow := m.sessionHeaderView(started.Add(sessionLoadHintDelay))
			if !strings.Contains(ansi.Strip(slow), "正在加载更早消息…") {
				t.Fatalf("slow history read has no visible top hint: %q", slow)
			}
			if lipgloss.Height(slow) != lipgloss.Height(normal) || m.Messages.Height() != height || m.Messages.ScrollY() != scrollY {
				t.Fatal("showing the hint changed the viewport or reading position")
			}
			loaded := load().(sessionLoadedMsg)
			if fail {
				loaded.Err = errors.New("history unavailable")
			}
			m.Update(loaded)
			if strings.Contains(ansi.Strip(m.sessionHeaderView(started.Add(time.Second))), "正在加载") {
				t.Fatal("completion left the loading hint visible")
			}
		})
	}
}

func TestSessionLoadHintResetsForNewRequest(t *testing.T) {
	m, err := NewModel(&windowSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	old := m.loadSessionWindow(9901, 1)().(sessionLoadedMsg)
	m.load.started = time.Now().Add(-time.Second)
	if m.sessionHeaderView(time.Now()) == m.Header.View() {
		t.Fatal("test did not start with a visible hint")
	}
	m.history.Page = 1
	load := m.loadSessionWindow(0, 0)
	started := m.load.started
	m.Update(old)
	if !m.load.active || m.sessionHeaderView(started) != m.Header.View() {
		t.Fatal("new request inherited the hint or stale completion ended it")
	}
	if !strings.Contains(ansi.Strip(m.sessionHeaderView(started.Add(sessionLoadHintDelay))), "正在加载较新消息…") {
		t.Fatal("newer history load has the wrong direction label")
	}
	m.Update(load().(sessionLoadedMsg))
	if strings.Contains(ansi.Strip(m.sessionHeaderView(started.Add(time.Second))), "正在加载") {
		t.Fatal("fast completion produced a delayed hint")
	}
}

func TestSessionLoadHintFitsNarrowHeader(t *testing.T) {
	m, err := NewModel(&windowSessionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 10, Height: 20})
	m.loadSessionWindow(9901, 1)
	header := m.sessionHeaderView(m.load.started.Add(sessionLoadHintDelay))
	lines := strings.Split(header, "\n")
	if len(lines) != 3 || ansi.StringWidth(lines[1]) > 10 {
		t.Fatalf("hint wrapped or overflowed the header: %q", header)
	}
}
