package tui

import (
	"context"
	controlruntime "nekocode/runtime"
	"strings"
	"testing"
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
	if handled, _ := m.tryLocalCommand("/task-add task-A 保留  两个空格\n下一行"); !handled {
		t.Fatal("command not handled")
	}
	if rt.session != "parent" || rt.id != "task-A" || rt.text != "保留  两个空格\n下一行" || rt.runs != 0 {
		t.Fatalf("wrong routing: %+v", rt)
	}
	if handled, _ := m.tryLocalCommand("/task-stop task-B"); !handled || rt.stopped != "task-B" || rt.runs != 0 {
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
	if handled, _ := m.tryLocalCommand("/task-find task-A --after=7 " + query); !handled {
		t.Fatal("search not handled")
	}
	if rt.after != 7 || rt.query != query || rt.id != "task-A" || rt.session != "parent" || rt.runs != 0 {
		t.Fatalf("wrong search routing: %+v", rt)
	}
	if m.panel == nil || m.panel.nextPage == nil {
		t.Fatal("missing next page")
	}
	m.panel.nextPage()
	if rt.query != query || rt.after != 9 {
		t.Fatalf("next page query=%q after=%d", rt.query, rt.after)
	}
}

type backgroundQueryFake struct{ backgroundFakeRuntime }

func (f *backgroundQueryFake) BackgroundTasks(session string) ([]controlruntime.BackgroundTask, error) {
	f.session = session
	return []controlruntime.BackgroundTask{{ID: "child-A", Title: "compile", Status: "completed", Delivery: "delivered", DeliveryAttempts: 2}, {ID: "child-B", Title: "lint", Status: "queued"}}, nil
}

func (*backgroundQueryFake) CommandMenu(context.Context, string) (controlruntime.CommandMenu, bool) {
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
		if rt.runs != 0 || rt.session != "parent" || m.panel == nil || !strings.Contains(m.panel.content, "compile") || !strings.Contains(m.panel.content, "delivered") || strings.Contains(m.panel.content, "lint") != (query == "/background") {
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
	if rt.runs != 0 || m.panel == nil || m.panel.content == "" {
		t.Fatalf("unsupported background query reached model: runs %d, panel %+v", rt.runs, m.panel)
	}
}
