package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	controlruntime "nekocode/runtime"
)

type backgroundFakeRuntime struct {
	localFakeBot
	session, id, text, stopped string
	allStopped                 bool
}

func (*backgroundFakeRuntime) CurrentSessionID() string { return "parent" }
func (*backgroundFakeRuntime) BackgroundTasks(string) ([]controlruntime.BackgroundTask, error) {
	return nil, nil
}

func (b *backgroundFakeRuntime) AppendBackgroundTask(_ context.Context, session, id, text string) error {
	b.session, b.id, b.text = session, id, text
	return nil
}

func (b *backgroundFakeRuntime) CancelBackgroundTask(_ context.Context, session, id string) error {
	b.session, b.stopped = session, id
	return nil
}

func TestBackgroundCommandsAddressExplicitTaskWithoutForegroundRun(t *testing.T) {
	rt := &backgroundFakeRuntime{}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	m.state = stateProcessing
	handled, cmd := m.tryLocalCommand("/task-add task-A 保留  两个空格\n下一行")
	if !handled || cmd == nil || rt.id != "" {
		t.Fatal("command not handled")
	}
	m.Update(cmd())
	if rt.session != "parent" || rt.id != "task-A" || rt.text != "保留  两个空格\n下一行" || rt.runs != 0 {
		t.Fatalf("wrong routing: %+v", rt)
	}
	handled, cmd = m.tryLocalCommand("/task-stop task-B")
	if !handled || cmd == nil || rt.stopped != "" {
		t.Fatal("stop not queued")
	}
	m.Update(cmd())
	if rt.stopped != "task-B" || rt.runs != 0 {
		t.Fatal("cancel routed to foreground")
	}
}

func (b *backgroundFakeRuntime) StopBackgroundTasks(_ context.Context, session string) error {
	b.session = session
	b.allStopped = true
	return nil
}

func TestStopAllCommandUsesSessionController(t *testing.T) {
	rt := &backgroundFakeRuntime{}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	if handled, _ := m.tryLocalCommand("/tasks-stop"); !handled || !rt.allStopped || rt.session != "parent" || rt.runs != 0 {
		t.Fatalf("wrong stop target: %+v", rt)
	}
}

type taskSearchFake struct {
	backgroundFakeRuntime
	after int
	query string
}

func (f *taskSearchFake) SearchSubagentOutputs(_ context.Context, parent, id, query string, after, limit int) (controlruntime.TaskSearchPage, error) {
	f.session = parent
	f.id = id
	f.query = query
	f.after = after
	return controlruntime.TaskSearchPage{Hits: []controlruntime.TaskSearchHit{{Sequence: 9, Preview: "match"}}, Next: 9, HasMore: true}, nil
}

func TestTaskSearchCommandUsesServerCursorWithoutForegroundRun(t *testing.T) {
	rt := &taskSearchFake{}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	const query = "needle  text\nwith\ttabs"
	handled, cmd := m.tryLocalCommand("/task-find task-A --after=7 " + query)
	if !handled {
		t.Fatal("search not handled")
	}
	if cmd == nil || rt.query != "" || m.panel == nil || !m.panel.Busy {
		t.Fatal("search ran on the UI thread")
	}
	m.Update(cmd())
	if rt.after != 7 || rt.query != query || rt.id != "task-A" || rt.session != "parent" || rt.runs != 0 {
		t.Fatalf("wrong search routing: %+v", rt)
	}
	next := m.handlePanelKey(tea.KeyPressMsg{Code: 'n', Text: "n"})
	if next == nil || rt.after != 7 {
		t.Fatal("missing asynchronous next page")
	}
	m.Update(next())
	if rt.query != query || rt.after != 9 {
		t.Fatalf("next page query=%q after=%d", rt.query, rt.after)
	}
	if more := m.handlePanelKey(tea.KeyPressMsg{Code: 'n', Text: "n"}); more != nil {
		t.Fatal("repeated a page with a stationary cursor")
	}
}

type backgroundQueryFake struct{ backgroundFakeRuntime }

func (f *backgroundQueryFake) BackgroundTasks(session string) ([]controlruntime.BackgroundTask, error) {
	f.session = session
	return []controlruntime.BackgroundTask{{ID: "child-A", Title: "compile", Status: "completed", Delivery: "delivered", DeliveryAttempts: 2}, {ID: "child-B", Title: "lint", Status: "queued"}}, nil
}

func (*backgroundQueryFake) CommandMenuIfCurrent(context.Context, string, string) (controlruntime.CommandMenu, bool) {
	return controlruntime.CommandMenu{}, true
}

func TestLegacyBackgroundCommandRemainsLocal(t *testing.T) {
	rt := &backgroundQueryFake{}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"/background", "/background child-A"} {
		if m.loadCommandMenu(query, false) {
			t.Fatalf("runtime menu intercepted %q", query)
		}
		m.startChat(query, nil)
		if rt.runs != 0 || rt.session != "parent" || m.panel == nil || !strings.Contains(m.panel.Content, "compile") || !strings.Contains(m.panel.Content, "delivered") || strings.Contains(m.panel.Content, "lint") != (query == "/background") {
			t.Fatalf("query %q ran %d model calls or returned the wrong tasks: %+v", query, rt.runs, m.panel)
		}
	}
}

func TestLegacyBackgroundCommandUnsupportedRuntimeStaysLocal(t *testing.T) {
	rt := &localFakeBot{}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	m.startChat("/background child-A", nil)
	if rt.runs != 0 || m.panel == nil || m.panel.Content == "" {
		t.Fatalf("unsupported background query reached model: runs %d, panel %+v", rt.runs, m.panel)
	}
}

type readOnlyTaskSource struct {
	localFakeBot
	current string
	task    *taskActionRuntime
}

func (s *readOnlyTaskSource) CurrentSessionID() string { return s.current }
func (s *readOnlyTaskSource) SearchSubagentOutputs(ctx context.Context, session, id, query string, after, limit int) (controlruntime.TaskSearchPage, error) {
	return s.task.SearchSubagentOutputs(ctx, session, id, query, after, limit)
}

func TestTaskCommandChecksSessionBeforeReadAndDisplay(t *testing.T) {
	source := &readOnlyTaskSource{current: "first", task: &taskActionRuntime{}}
	m, err := NewModel(source)
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.startChat("/task-find child lookup", nil)
	if cmd == nil || m.panel == nil || source.runs != 0 {
		t.Fatal("a read-only task query must stay local")
	}
	msg := cmd()
	if source.task.query != "lookup" {
		t.Fatal("read-only runtime did not receive the query")
	}
	source.current = "second"
	m.Update(msg)
	if m.panel != nil {
		t.Fatal("stale query published in a different session")
	}
	source.current = "first"
	cmd = m.startChat("/task-find child stale", nil)
	source.current = "second"
	m.Update(cmd())
	if m.panel != nil || source.task.query != "lookup" {
		t.Fatal("stale query executed")
	}
	source.current = "first"
	cmd = m.startChat("/task-find child late", nil)
	m.handlePanelKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.showInfo("current", "keep me")
	m.Update(cmd())
	if m.panel == nil || m.panel.Content != "keep me" {
		t.Fatal("a closed search overwrote another panel")
	}
}

func TestTaskCommandExportsOnceOffUIThread(t *testing.T) {
	rt := &taskActionRuntime{}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "output file")
	cmd := m.startChat("/task-export child "+path, nil)
	if _, err := os.Stat(path); !os.IsNotExist(err) || cmd == nil {
		t.Fatal("export blocked UI")
	}
	m.Update(cmd())
	if data, err := os.ReadFile(path); err != nil || string(data) != "saved output" || rt.session != "parent" || rt.id != "child" || m.panel != nil {
		t.Fatalf("export=%q error=%v", data, err)
	}
	if m.noticeCopy != path {
		t.Fatal("missing export path")
	}
	rt.id = ""
	m.Update(m.startChat("/task-export child "+path, nil)())
	if rt.id != "" || m.panel == nil || m.panel.Content == "" {
		t.Fatal("existing file was not rejected")
	}
}

type inboxTestRuntime struct {
	taskPanelRuntime
	session            string
	rows               []controlruntime.BackgroundDemand
	resumed, discarded controlruntime.RunID
}

func (r *inboxTestRuntime) CurrentSessionID() string { return r.session }
func (r *inboxTestRuntime) BackgroundDemands(string) ([]controlruntime.BackgroundDemand, error) {
	return append([]controlruntime.BackgroundDemand(nil), r.rows...), nil
}

func (r *inboxTestRuntime) ResumeBackgroundDemand(_ context.Context, _ string, id controlruntime.RunID) error {
	r.resumed = id
	r.rows[1].Status = "queued"
	return nil
}

func (r *inboxTestRuntime) DiscardBackgroundDemand(_ context.Context, _ string, id controlruntime.RunID) error {
	r.discarded = id
	r.rows[0].Status = "cancelled"
	return nil
}

func TestInboxNavigationKeepsTaskSelectionAndDraft(t *testing.T) {
	m := openedTaskModel(t)
	source := &inboxTestRuntime{session: "parent", rows: []controlruntime.BackgroundDemand{
		{ID: "one", Status: "failed", Input: controlruntime.Input{Text: "First request"}},
		{ID: "two", Status: "pending", Input: controlruntime.Input{Text: "Second request\nwith details"}},
	}}
	m.Runtime = source
	m.tasks.Runtime = source
	draft, selected := m.Input.Value(), m.tasks.View(100, 24)
	key := func(code rune) {
		_, cmd := m.Update(tea.KeyPressMsg{Code: code})
		if cmd != nil {
			m.Update(cmd())
		}
		if m.Input.Value() != draft || !m.tasks.IsOpen() {
			t.Fatal("navigation changed the draft or closed the task list")
		}
	}
	key('i')
	key(tea.KeyDown)
	key(tea.KeyEnter)
	if !strings.Contains(m.panel.Content, "Second request\nwith details") || source.resumed != "" {
		t.Fatal("opening a request should only display its text")
	}
	key('r')
	if source.resumed != "two" || !strings.Contains(m.panelView().Content, "排队") {
		t.Fatal("resume did not target the selected request")
	}
	key(tea.KeyEscape)
	key(tea.KeyUp)
	key(tea.KeyEnter)
	source.session = "other"
	key('d')
	if source.discarded != "" || !strings.Contains(m.panelView().Content, "重新打开") {
		t.Fatal("mutation crossed a session change")
	}
	source.session = "parent"
	key('d')
	if source.discarded != "one" || !strings.Contains(m.panelView().Content, "已取消") {
		t.Fatal("discard did not refresh the original request")
	}
	key(tea.KeyEscape)
	key(tea.KeyEscape)
	if m.panel != nil || m.tasks.View(100, 24) != selected {
		t.Fatal("Escape lost the parent task selection")
	}
}

func TestInboxCommandAndLateLoad(t *testing.T) {
	m := openedTaskModel(t)
	m.closeTasks()
	m.Runtime = &inboxTestRuntime{session: "parent"}
	handled, cmd := m.tryLocalCommand("/inbox")
	if !handled || cmd == nil || m.panel == nil || !m.panel.Busy {
		t.Fatal("slash entry did not open inbox")
	}
	m.handlePanelKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.Update(cmd())
	if m.panel != nil {
		t.Fatal("a late read reopened the inbox")
	}
}
