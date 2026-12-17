package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/agent/mode"
	"nekocode/client/tui/components/message"
	"nekocode/client/tui/internal/taskpanel"
	"nekocode/internal/i18n"
	"nekocode/protocol"
	rt "nekocode/runtime"
)

type boardRuntime struct {
	taskFakeRuntime
	session, command string
	selected         mode.ID
}

func (r *boardRuntime) CurrentSessionID() string { return r.session }
func (r *boardRuntime) InteractionMode() rt.InteractionMode {
	return rt.InteractionMode{Selected: r.selected, Options: mode.Definitions()}
}

func (r *boardRuntime) SetInteractionModeIfCurrent(_ string, id mode.ID) error {
	r.selected = id
	return nil
}

func (r *boardRuntime) ExecuteInteractiveCommandIfCurrent(_ context.Context, id, input string) (string, rt.LocalCommandResult, error) {
	r.command = id + " " + input
	return "reviewed patch", rt.LocalCommandExecuted, nil
}

func (r *boardRuntime) Subagents(f rt.SubagentFilter) (rt.SubagentPage, error) {
	items := []rt.SubagentSummary{
		{ID: "a", Title: "Build index", Status: "running", GroupID: "first"},
		{ID: "b", Title: "Run tests", Status: "waiting_dependencies", After: []string{"a"}, GroupID: "first"},
		{ID: "c", Title: "\x1b[31mCheck\nresults", Status: "completed", Attention: "check_failed", GroupID: "second", Isolation: "snapshot", AttemptReport: protocol.AttemptReport{ReportedFileCount: 1}},
	}
	for i := range items {
		items[i].SessionID = f.SessionID
		items[i].Background = true
	}
	return rt.SubagentPage{SessionID: f.SessionID, Items: items, Total: len(items)}, nil
}

func newBoardModel(t *testing.T) (*Model, *boardRuntime) {
	t.Helper()
	r := &boardRuntime{session: "parent", selected: mode.SuperAgent}
	m, err := NewModel(r)
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.English)
	_, cmd := m.Update(tea.WindowSizeMsg{Width: 96, Height: 28})
	if cmd == nil {
		t.Fatal("missing board refresh")
	}
	m.Update(cmd())
	if len(m.board.groups) != 1 {
		t.Fatalf("groups=%d", len(m.board.groups))
	}
	return m, r
}

func TestSuperBoardScreenBudgetAndSession(t *testing.T) {
	m, r := newBoardModel(t)
	for _, lang := range []i18n.Language{i18n.English, i18n.Chinese} {
		m.setLanguage(lang)
		for _, size := range [][2]int{{30, 18}, {48, 20}, {80, 24}, {126, 36}} {
			w, h := size[0], size[1]
			m.Update(tea.WindowSizeMsg{Width: w, Height: h})
			n := m.boardHeight()
			if n > 0 {
				v := m.boardView()
				if lipgloss.Height(v) != n || lipgloss.Width(v) > w {
					t.Fatalf("%dx%d board %q", w, h, v)
				}
			}
			frame := m.View()
			if lipgloss.Height(frame.Content) > h {
				t.Fatalf("overflow %dx%d\n%s", w, h, ansi.Strip(frame.Content))
			}
		}
		m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: strings.Repeat("long conversation\n", 60)})
	}
	m.state = stateConfirming
	if m.boardHeight() != 0 {
		t.Fatal("board ate approval space")
	}
	m.state = stateReady
	old := m.board.generation
	r.session = "new"
	m.displayedSession = "new"
	refresh := m.syncBoard()
	m.applyBoard(boardLoaded{generation: old, session: "parent"})
	if len(m.board.groups) != 0 || !m.board.loading || refresh == nil {
		t.Fatal("stale session")
	}
	m.Update(refresh())
	if m.board.session != "new" || len(m.board.groups) != 1 {
		t.Fatal("session refresh")
	}
}

func TestSuperBoardWorktreeScopedToTask(t *testing.T) {
	m, r := newBoardModel(t)
	page, _ := r.Subagents(rt.SubagentFilter{SessionID: r.session})
	item := page.Items[2]
	m.handleTaskMessage(m.toggleTasks()().(tea.BatchMsg)[0]())
	m.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Input.SetValue("keep")
	for _, pair := range []struct{ key, op string }{{"w", "diff"}, {"i", "verify"}} {
		cmd := m.handleTaskKey(tea.KeyPressMsg{Code: rune(pair.key[0]), Text: pair.key})
		if cmd == nil {
			t.Fatal(pair)
		}
		m.Update(cmd())
		if r.command != "parent /worktree "+pair.op+" c" || m.panel == nil || m.panel.Content != "reviewed patch" {
			t.Fatal(r.command, m.panel)
		}
		m.returnFromPanel(m.panel)
		if !m.tasks.IsOpen() || m.Input.Value() != "keep" {
			t.Fatal("lost task or draft")
		}
	}
	if m.inspectWorktree(item, "apply") != nil {
		t.Fatal("write shortcut")
	}
	cmd := m.inspectWorktree(item, "diff")
	result := cmd()
	r.session = "other"
	m.Update(result)
	if m.panel != nil || m.inspectWorktree(item, "diff") != nil {
		t.Fatal("session boundary")
	}
}

func TestSuperBoardDraftResize(t *testing.T) {
	for _, lang := range []i18n.Language{i18n.English, i18n.Chinese} {
		m, _ := newBoardModel(t)
		m.setLanguage(lang)

		m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: strings.Repeat("长段落 🐈 ABC ", 60)})
		draft := strings.Repeat("新需求请看这个地方\n", 6) + "abc"
		m.Input.SetValue(draft)
		for _, size := range [][2]int{{128, 24}, {48, 14}, {14, 12}, {10, 10}, {96, 18}, {160, 36}} {
			w, h := size[0], size[1]
			m.Update(tea.WindowSizeMsg{Width: w, Height: h})
			v := m.View()
			raw := ansi.Strip(v.Content)
			if lipgloss.Width(v.Content) > w || lipgloss.Height(v.Content) > h || v.Cursor == nil || v.Cursor.Y >= h || v.Cursor.X >= w || m.Input.Value() != draft || !strings.Contains(strings.Split(raw, "\n")[v.Cursor.Y], "abc") {
				t.Fatalf("%s %dx%d cursor %+v\n%s", lang, w, h, v.Cursor, raw)
			}
			if w >= 128 && (m.Messages.Width() != w || m.boardHeight() != 1 || !strings.Contains(raw, "Build index")) {
				t.Fatal(raw)
			}
		}
	}
}

func TestSuperBoardProgressAndLiveRequestsOnly(t *testing.T) {
	m, r := newBoardModel(t)
	m.setLanguage(i18n.Chinese)
	m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: "报告"})
	raw := ansi.Strip(m.View().Content)
	for _, hide := range []string{"需关注", "待你处理", "Alt+G", "Alt+J", "Alt+M", "Alt+A", "Check results", "验证缺口", "执行者"} {
		if strings.Contains(raw, hide) {
			t.Fatal(raw)
		}
	}
	if !strings.Contains(raw, "Build index") || strings.Contains(raw, "Run tests") || !strings.Contains(raw, "0/2") || !strings.Contains(raw, "Ctrl+G") {
		t.Fatal(raw)
	}
	items := []rt.SubagentSummary{}
	for i := 0; i < 13; i++ {
		items = append(items, rt.SubagentSummary{SessionID: "parent", Background: true, GroupID: string(rune('a' + i%3)), Title: "旧任务", Status: "partial", Attention: "verification_gap"})
	}
	m.board.groups = nil
	m.board.groupTasks(items)
	if m.boardHeight() != 0 {
		t.Fatal("settled history displaced conversation")
	}
	items[1].Status = "waiting_approval"
	items[1].Title = "需要授权"
	items[1].GroupTitle = "检查工作区"
	items[2].Status = "waiting_question"
	items[3].SessionID = "another"
	items[3].Status = "waiting_approval"
	m.board.groups = nil
	m.board.groupTasks(items)
	raw = ansi.Strip(m.boardView())
	if !strings.Contains(raw, "2 个任务等待确认") || !strings.Contains(raw, "Ctrl+G") || strings.Contains(raw, "验证缺口") {
		t.Fatal(raw)
	}
	r.selected = mode.Standard
	m.applyModeStatus(r.InteractionMode())
	m.syncBoard()
	if m.boardHeight() != 0 || len(m.board.groups) != 0 {
		t.Fatal("stale progress after mode change")
	}
}

func TestSuperBoardKeepsOnlyActiveWorkAndOpenReviews(t *testing.T) {
	m, _ := newBoardModel(t)
	for _, delivery := range []string{"pending", "claimed", "delivered", "failed", "stopped"} {
		m.board.groups = nil
		m.board.groupTasks([]rt.SubagentSummary{
			{SessionID: "parent", Background: true, GroupID: "waiting", Status: "waiting_dependencies"},
			{SessionID: "parent", Background: true, GroupID: "review", Status: "completed", Delivery: delivery},
		})
		groups := m.board.groups
		if len(groups) == 0 || groups[0].id != "waiting" || groups[0].first.Status != "waiting_dependencies" {
			t.Fatalf("lost dependency wait for %s: %+v", delivery, groups)
		}
		if delivery == "pending" || delivery == "claimed" {
			if len(groups) != 2 || groups[1].id != "review" || !strings.Contains(taskpanel.BoardStatus(m.language, *groups[1].first), "Finalizing") {
				t.Fatalf("lost open review %s: %+v", delivery, groups)
			}
		} else if len(groups) != 1 {
			t.Fatalf("settled or failed review %s counted as active: %+v", delivery, groups)
		}
	}
}

func TestBoardSelectsFirstHighestPriorityTaskAndCountsWholeGroup(t *testing.T) {
	m, _ := newBoardModel(t)
	items := []rt.SubagentSummary{
		{Title: "Review", Status: "completed", Delivery: "pending"},
		{Title: "Queued", Status: "queued"},
		{Title: "First", Status: "running", Prompt: "private", Result: "large"},
		{Title: "Second", Status: "running"},
		{Title: "Done", Status: "completed"},
	}
	for i := range items {
		items[i].SessionID, items[i].GroupID, items[i].Background = "parent", "group", true
	}
	m.board.groups = nil
	m.board.groupTasks(items)
	items[2].Title = "changed"
	if got := ansi.Strip(m.boardView()); !strings.Contains(got, "First") || !strings.Contains(got, "2/5") {
		t.Fatal(got)
	}
	if first := m.board.groups[0].first; first.Prompt != "" || first.Result != "" {
		t.Fatal("board retained task content")
	}
}
