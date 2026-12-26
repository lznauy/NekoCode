package taskpanel

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	controlruntime "nekocode/runtime"
)

type requestBrowserRuntime struct{ taskFakeRuntime }

func (*requestBrowserRuntime) Subagents(f controlruntime.SubagentFilter) (controlruntime.SubagentPage, error) {
	items := []controlruntime.SubagentSummary{{GroupID: "first", Title: "第一项需求", GroupSize: 1, Status: "running"}, {GroupID: "second", GroupTitle: "第二项需求", Title: "第二项需求", GroupSize: 2, Status: "running"}}
	if f.GroupID == "first" {
		items = []controlruntime.SubagentSummary{{ID: "only", GroupID: "first", Title: "唯一执行项", Status: "running", Background: true}}
	} else if f.GroupID == "second" {
		items = []controlruntime.SubagentSummary{{ID: "test-agent", GroupID: "second", GroupTitle: "第二项需求", Title: "检查接口", Status: "running", Recorded: true}, {ID: "verify", GroupID: "second", Title: "检查配置", Status: "queued"}}
	} else if !f.GroupRequests {
		items = nil
	}
	for i := range items {
		items[i].SessionID = f.SessionID
	}
	return controlruntime.SubagentPage{SessionID: f.SessionID, Items: items, Total: len(items)}, nil
}

func TestTaskRequestNavigation(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &requestBrowserRuntime{}
	action := false
	m.Action = func(controlruntime.SubagentSummary, string) tea.Cmd { action = true; return nil }
	m.Confirm = func(string, string, string, func(bool)) { action = true }
	s := m.overlay
	load := func(cmd tea.Cmd) {
		t.Helper()
		if cmd == nil {
			t.Fatal("missing load")
		}
		m.Update(cmd().(taskListMsg))
	}
	load(m.loadTasks())
	processKey(m, "down")
	selected := s.selected
	if !strings.Contains(ansi.Strip(m.View(90, 20)), "› 第二项需求") {
		t.Fatal(m.View(90, 20))
	}
	for _, key := range []string{"+", "x", "d"} {
		processKey(m, key)
		if action {
			t.Fatal(key)
		}
	}
	late := m.loadTasks()
	load(processKey(m, "enter"))
	load(late)
	if s.groupID != "second" || len(s.listPage.Items) != 2 || s.listPage.Items[0].ID != "test-agent" {
		t.Fatal(s.listPage.Items)
	}
	processKey(m, "enter")
	if s.detail == nil || s.detail.id != "test-agent" {
		t.Fatal("missing task detail")
	}
	processKey(m, "enter")
	if s.detail.process == nil {
		t.Fatal("missing activity")
	}
	processKey(m, "esc")
	if s.detail == nil || s.detail.process != nil {
		t.Fatal("activity did not return to overview")
	}
	processKey(m, "esc")
	if s.detail != nil || s.groupID != "second" || s.selected != "test-agent" {
		t.Fatal("lost child selection")
	}
	load(processKey(m, "esc"))
	if !s.open || s.groupID != "" || s.selected != selected {
		t.Fatalf("lost parent %q %q", s.selected, selected)
	}
	processKey(m, "esc")
	if s.open {
		t.Fatal("lost draft")
	}
}

func TestSingleRequestOpensDetailAndRestoresList(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &requestBrowserRuntime{}
	s := m.overlay
	m.Update(m.loadTasks()())
	original := s.selected
	if raw := ansi.Strip(m.View(80, 20)); !strings.Contains(raw, "2 项需求 · 3 个子任务") || strings.Contains(raw, "1/1") {
		t.Fatal(raw)
	}
	m.Update(processKey(m, "enter")())
	if s.detail == nil || s.detail.id != "only" {
		t.Fatal("did not open single worker")
	}
	batch := processKey(m, "esc")().(tea.BatchMsg)
	m.Update(batch[0]())
	if s.detail != nil || s.groupID != "" || s.selected != original || !s.open {
		t.Fatal("lost request selection")
	}
	pending := processKey(m, "enter")().(taskListMsg)
	pending.page.Items = append(pending.page.Items, controlruntime.SubagentSummary{SessionID: s.sessionID, GroupID: "first", ID: "late", Status: "running"})
	pending.page.Total = 2
	m.Update(pending)
	if s.detail != nil || len(s.listPage.Items) != 2 || s.groupID != "first" {
		t.Fatal("hid a newly added worker")
	}
}

func TestRequestProgressPreview(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &requestBrowserRuntime{}
	m.Update(m.loadTasks()())
	processKey(m, "down")
	m.Update(processKey(m, "enter")())
	s := m.overlay
	s.listPage.Items[0].Status = "completed"
	s.listPage.Items[0].Result = "通过检查\n下一行"
	raw := ansi.Strip(m.View(80, 20))
	if !strings.Contains(raw, "通过检查 下一行") || !strings.Contains(raw, "第二项需求") || !strings.Contains(raw, "子任务") {
		t.Fatal(raw)
	}
	processKey(m, "down")
	if strings.Contains(ansi.Strip(m.View(80, 20)), "通过检查") {
		t.Fatal("stale preview")
	}
}
