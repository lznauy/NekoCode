package tui

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/internal/commandpanel"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

type taskActionRuntime struct {
	taskSearchFake
	state, delivery string
}

func (r *taskActionRuntime) BackgroundTasks(session string) ([]controlruntime.BackgroundTask, error) {
	if r.state == "" {
		return nil, nil
	}
	return []controlruntime.BackgroundTask{{ID: "child", Status: r.state, Delivery: r.delivery}}, nil
}

func (r *taskActionRuntime) ExportSubagentOutputs(_ context.Context, session, id string, w io.Writer) error {
	r.session, r.id = session, id
	_, err := io.WriteString(w, "saved output")
	return err
}

func (r *taskActionRuntime) RetryBackgroundNotification(_ context.Context, session, id string) error {
	r.session, r.id = session, id
	return nil
}

func TestSelectedTaskControls(t *testing.T) {
	m := openedTaskModel(t)
	rt := &taskPanelRuntime{}
	m.Runtime = rt
	item := controlruntime.SubagentSummary{ID: "child", SessionID: "parent", Background: true, Title: "News", Status: "running"}
	setActionTask(m, rt, item)
	key := func(code rune) tea.Cmd { _, cmd := m.Update(tea.KeyPressMsg{Code: code}); return cmd }
	panelKey := key
	key('m')
	if m.panel != nil {
		t.Fatal("obsolete menu opened")
	}
	if !strings.Contains(m.tasks.View(150, 24), "追加指示") {
		t.Fatal("missing selected-task hints")
	}
	key('+')
	m.Update(tea.PasteMsg{Content: "Only report today's news"})
	m.Update(panelKey(tea.KeyEnter)())
	if rt.id != "child" || rt.text != "Only report today's news" || rt.session != "parent" {
		t.Fatal("instruction target", rt)
	}
	panelKey(tea.KeyEscape)
	key('x')
	panelKey(tea.KeyEnter)
	panelKey(tea.KeyEscape)
	if rt.stopped != "" {
		t.Fatal("cancel stopped task")
	}
	key('x')
	m.Update(panelKey('y')())
	if rt.stopped != "child" || rt.allStopped {
		t.Fatal("stop target", rt)
	}
	panelKey(tea.KeyEscape)
	item.Status = "completed"
	setActionTask(m, rt, item)
	key('+')
	key('x')
	if m.panel != nil || strings.Contains(m.tasks.View(150, 24), "停止此任务") {
		t.Fatal("completed task exposed live controls")
	}
	key('p')
	if !strings.Contains(m.tasks.View(150, 24), "当前会话") || strings.Contains(m.tasks.View(150, 24), "p 执行过程") {
		t.Fatal("task list exposed the activity shortcut")
	}
	key(tea.KeyEnter)
	if !strings.Contains(m.tasks.View(150, 24), item.Title) || !strings.Contains(m.tasks.View(150, 24), "Enter 执行过程") {
		t.Fatal("Enter did not open the selected task overview")
	}
	key('p')
	if !strings.Contains(m.tasks.View(150, 24), "Esc 概览") {
		t.Fatal("p did not open activity from the overview")
	}
	key(tea.KeyEscape)
	key(tea.KeyEscape)
	item.SessionID = "other"
	item.Status = "running"
	setActionTask(m, rt, item)
	key('x')
	if m.panel != nil {
		t.Fatal("archive exposed stop")
	}
}

func TestTaskInstructionFormPreservesPastesAndValidatesBytes(t *testing.T) {
	open := func(t *testing.T) (*Model, *taskPanelRuntime) {
		t.Helper()
		m := openedTaskModel(t)
		rt := &taskPanelRuntime{}
		m.Runtime = rt
		item := controlruntime.SubagentSummary{ID: "child", SessionID: "parent", Background: true, Status: "running"}
		setActionTask(m, rt, item)
		m.Update(tea.KeyPressMsg{Code: '+'})
		return m, rt
	}
	submit := func(m *Model) {
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if cmd != nil {
			m.Update(cmd())
		}
	}
	t.Run("multiline and literal tabs", func(t *testing.T) {
		m, rt := open(t)
		const yaml = "请更新 YAML：\nowner:\n  name: 小明"
		const makefile = "build:\n\tgo build ./..."
		m.Update(tea.PasteMsg{Content: yaml})
		m.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt})
		m.Update(tea.PasteMsg{Content: makefile})
		submit(m)
		if want := yaml + "\n" + makefile; rt.text != want || !m.panel.Action.Result {
			t.Fatalf("delivered %q, want %q", rt.text, want)
		}
	})
	t.Run("clipboard shortcut stays in its form", func(t *testing.T) {
		m, rt := open(t)
		originalDraft := m.Input.UntrimmedValue()
		_, read := m.Update(tea.KeyPressMsg{Code: 'v', Mod: tea.ModCtrl})
		scope := m.clipboardScope()
		if read == nil || scope.instructions == nil {
			t.Fatal("clipboard shortcut did not target the task form")
		}
		m.Update(clipboardImageMsg{scope: scope, text: "step one\n  step two"})
		submit(m)
		if rt.text != "step one\n  step two" || m.Input.UntrimmedValue() != originalDraft {
			t.Fatalf("misdirected paste: %q", rt.text)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		m.Update(tea.KeyPressMsg{Code: '+'})
		m.Update(clipboardImageMsg{scope: scope, text: "old clipboard"})
		if m.panel.Action.Value() != "" || m.Input.UntrimmedValue() != originalDraft {
			t.Fatal("a stale clipboard reply changed another draft")
		}
	})
	for _, valid := range []string{
		strings.Repeat("a", protocol.MaxBackgroundUpdateBytes),
		strings.Repeat("中", protocol.MaxBackgroundUpdateBytes/3) + "ab",
	} {
		m, rt := open(t)
		draft := valid + "!"
		m.Update(tea.PasteMsg{Content: draft})
		submit(m)
		status := m.panel.View(100, 16, m.language, "")
		if rt.text != "" || m.panel.Action.Result || m.panel.Action.Value() != draft || !strings.Contains(status, "8193") || !strings.Contains(status, "8192") {
			t.Fatalf("overflow: forwarded %d bytes, retained %d, status %q", len(rt.text), len(m.panel.Action.Value()), status)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
		submit(m)
		if rt.text != valid || !m.panel.Action.Result {
			t.Fatalf("corrected draft: delivered %d bytes, want %d", len(rt.text), len(valid))
		}
	}
	t.Run("paste beyond editor capacity", func(t *testing.T) {
		m, rt := open(t)
		m.Update(tea.PasteMsg{Content: "existing draft"})
		m.Update(tea.PasteMsg{Content: strings.Repeat("x", 40000)})
		m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
		submit(m)
		if m.panel.Action.Value() != "existing draft" || m.panel.Action.Err == "" || rt.text != "" {
			t.Fatal("oversized paste changed the existing draft or was silently ignored")
		}
	})
}

func TestTaskOutputActionsStayInProcessAndPinArchive(t *testing.T) {
	m := openedTaskModel(t)
	rt := &taskPanelRuntime{}
	m.Runtime = rt
	item := taskTestPage().Items[0]
	item.SessionID = "other"
	setActionTask(m, rt, item)
	m.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	key := func(code rune) tea.Cmd { _, cmd := m.Update(tea.KeyPressMsg{Code: code}); return cmd }
	panelKey := key
	key('p')
	key('/')
	m.Update(tea.PasteMsg{Content: "test output"})
	m.Update(panelKey(tea.KeyEnter)())
	if rt.session != "other" || rt.id != item.ID || rt.query != "test output" {
		t.Fatal("wrong search scope")
	}
	m.Update(panelKey('n')())
	if rt.after != 9 {
		t.Fatal("pagination lost cursor")
	}
	panelKey(tea.KeyEscape)
	if !strings.Contains(m.tasks.View(150, 24), "Esc 概览") || m.panel != nil {
		t.Fatal("lost activity view")
	}
	key('e')
	path := filepath.Join(t.TempDir(), "outputs.txt")
	m.Update(tea.PasteMsg{Content: path})
	m.Update(panelKey(tea.KeyEnter)())
	if content, err := os.ReadFile(path); err != nil || string(content) != "saved output" || rt.session != "other" || rt.id != item.ID {
		t.Fatal("export", err)
	}
	panelKey(tea.KeyEscape)
	key(tea.KeyEscape)
	item.SessionID = "parent"
	item.Background = true
	item.Delivery = "failed"
	item.DeliveryError = "review timed out"
	item.DeliveryAttempts = 2
	item.Status = "completed"
	key(tea.KeyEscape)
	setActionTask(m, rt, item)
	key(tea.KeyEnter)
	if view := m.tasks.View(150, 36); !strings.Contains(view, "review timed out") || !strings.Contains(view, "重试验收") {
		t.Fatal(view)
	}
	cmd := key('v')
	if cmd == nil {
		t.Fatal("missing review action")
	}
	m.Update(cmd())
	if rt.session != "parent" || rt.id != item.ID {
		t.Fatal("wrong review scope")
	}
}

type taskPanelRuntime struct {
	taskActionRuntime
	filter controlruntime.SubagentFilter
	items  []controlruntime.SubagentSummary
}

func (r *taskPanelRuntime) Subagents(f controlruntime.SubagentFilter) (controlruntime.SubagentPage, error) {
	r.filter = f
	return controlruntime.SubagentPage{SessionID: f.SessionID, Items: r.items, Total: len(r.items)}, nil
}

func (*taskPanelRuntime) SubagentHistory(string, string, int, int) (controlruntime.SubagentHistoryPage, error) {
	return taskTestHistory(), nil
}

func (*taskPanelRuntime) ShellProcessPage(string, string, int, int) (protocol.ShellProcessPage, error) {
	return protocol.ShellProcessPage{}, nil
}

func (*taskPanelRuntime) StopShellProcess(string, string) error { return nil }

func TestBatchStopOnlyOfferedForUnfinishedSessionWork(t *testing.T) {
	m := openedTaskModel(t)
	rt := &inboxTestRuntime{session: "parent"}
	m.Runtime = rt
	m.Input.SetValue("/")
	hasStop := func() bool {
		m.openCommandMenu("/")
		result := m.picker.StartStopQuery(m.Runtime, m.Suggestions, m.Input)()
		m.Update(result)
		m.Suggestions.SelectValue("/tasks-stop")
		item, ok := m.Suggestions.Selected()
		return ok && item.Value == "/tasks-stop"
	}
	rt.state = "completed"
	rt.delivery = "delivered"
	if hasStop() {
		t.Fatal("completed and delivered task still offers stop-all")
	}
	m.confirmCommand("/tasks-stop", m.displayedSession, func() tea.Cmd { t.Fatal("nothing to stop"); return nil })
	if m.panel.Confirm != nil {
		t.Fatal("empty session offered confirmation")
	}
	m.handlePanelKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	rt.delivery = ""
	if !hasStop() {
		t.Fatal("missing pending review")
	}
	rt.delivery = "delivered"
	rt.rows = []controlruntime.BackgroundDemand{{ID: "queued_1", Status: "queued", Input: controlruntime.Input{Text: "weather"}}}
	if !hasStop() {
		t.Fatal("missing queued demand")
	}
	didStop := false
	m.confirmCommand("/tasks-stop", m.displayedSession, func() tea.Cmd { didStop = true; return nil })
	if strings.Contains(m.panel.Content, "child") || !strings.Contains(m.panel.Content, "weather") {
		t.Fatal(m.panel.Content)
	}
	rt.session = "other"
	m.handlePanelKey(tea.KeyPressMsg{Code: 'y'})
	if didStop {
		t.Fatal("stop crossed sessions")
	}
}

func TestQueuedStopWithNoWorkFinishesWithoutConfirmation(t *testing.T) {
	rt := &backgroundFakeRuntime{}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	enqueueText(m, "/tasks-stop")
	m.transitionTo(stateReady)
	m.dispatchQueued()
	if len(m.queue.items) != 0 || rt.allStopped || m.panel == nil || m.panel.Confirm != nil {
		t.Fatal("an idle session must consume the queued stop without running it")
	}
}

type stopMenuTestRuntime struct {
	inboxTestRuntime
	reads int
}

func (r *stopMenuTestRuntime) BackgroundTasks(session string) ([]controlruntime.BackgroundTask, error) {
	r.reads++
	return r.inboxTestRuntime.BackgroundTasks(session)
}

func TestTypingStopPrefixDefersAndCoalescesQuery(t *testing.T) {
	rt := &stopMenuTestRuntime{inboxTestRuntime: inboxTestRuntime{session: "first"}}
	rt.state = "running"
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	var query tea.Cmd
	for _, key := range "/task" {
		_, cmd := m.Update(tea.KeyPressMsg{Code: key, Text: string(key)})
		if query == nil {
			query = cmd
		}
	}
	if query == nil || rt.reads != 0 {
		t.Fatalf("typed prefix dispatched %d synchronous reads", rt.reads)
	}
	var result *commandpanel.StopMenuLoaded
	var collect func(tea.Msg)
	collect = func(msg tea.Msg) {
		switch msg := msg.(type) {
		case tea.BatchMsg:
			for _, cmd := range msg {
				collect(cmd())
			}
		case commandpanel.StopMenuLoaded:
			result = &msg
		}
	}
	collect(query())
	if rt.reads != 1 || result == nil {
		t.Fatal("expected one deferred scope read")
	}
	rt.session = "second"
	m.Update(*result)
	m.Suggestions.SelectValue("/tasks-stop")
	if item, ok := m.Suggestions.Selected(); ok && item.Value == "/tasks-stop" {
		t.Fatal("previous session changed suggestions")
	}
	m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if m.Suggestions.Visible() || m.Input.Value() != "/tasks" {
		t.Fatal("stop completion crossed a session change before the new history loaded")
	}
	m.displayedSession = rt.session
	m.refreshSuggestions()
	if cmd := m.picker.StartStopQuery(m.Runtime, m.Suggestions, m.Input); cmd == nil {
		t.Fatal("new prefix retained previous session")
	}
}

func setActionTask(m *Model, rt *taskPanelRuntime, item controlruntime.SubagentSummary) {
	rt.items = []controlruntime.SubagentSummary{item}
	m.tasks.Runtime = rt
	m.handleTaskMessage(m.handleTaskKey(tea.KeyPressMsg{Code: 'r'})())
}

type retrySearchRuntime struct {
	taskPanelRuntime
	attempts int
}

func (r *retrySearchRuntime) SearchSubagentOutputs(_ context.Context, session, id, query string, after, limit int) (controlruntime.TaskSearchPage, error) {
	r.attempts++
	if r.attempts == 2 {
		return controlruntime.TaskSearchPage{}, errors.New("search unavailable")
	}
	if r.attempts == 3 && after != 9 {
		return controlruntime.TaskSearchPage{}, errors.New("lost page cursor")
	}
	return controlruntime.TaskSearchPage{Hits: []controlruntime.TaskSearchHit{{Sequence: r.attempts, Preview: query}}, HasMore: r.attempts == 1, Next: 9}, nil
}

func TestTaskSearchRetryKeepsResultsAndCursor(t *testing.T) {
	m := openedTaskModel(t)
	rt := &retrySearchRuntime{}
	m.Runtime = rt
	m.tasks.Runtime = rt
	item := taskTestPage().Items[0]
	m.openTaskAction(item, "find")
	m.routePaste(tea.PasteMsg{Content: "needle"})
	key := func(k rune) {
		t.Helper()
		cmd := m.handlePanelKey(tea.KeyPressMsg{Code: k})
		if cmd == nil {
			t.Fatal("missing search command")
		}
		m.Update(cmd())
	}
	key(tea.KeyEnter)
	key('n')
	if m.panel.Content != "#1 needle" || !strings.Contains(m.panelView().Content, "search unavailable") {
		t.Fatal("failed page replaced the last results or hid the error")
	}
	key('n')
	if m.panel.Content != "#3 needle" || m.panel.Action.Err != "" {
		t.Fatal("retry failed to resume the same page")
	}
}
