package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components"
	"nekocode/client/tui/components/message"
	"nekocode/client/tui/styles"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func TestBackgroundEventsDoNotChangeForegroundProjection(t *testing.T) {
	m := openedTaskModel(t)
	m.closeTasks()
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted, RunID: "foreground"})
	m.taskStates = map[string]protocol.TaskObservation{"foreground-child": {Status: "running"}}
	m.metrics = controlruntime.MetricsSnapshot{TurnPrompt: 7}
	before := ansi.Strip(m.Messages.Render())
	events := []controlruntime.Event{
		{Type: controlruntime.EventCompaction, Payload: controlruntime.CompactionPayload{ID: "background-compact", Status: "started", Trigger: "auto"}},
		{Type: controlruntime.EventMetricsUpdated, Payload: controlruntime.MetricsSnapshot{TurnPrompt: 99}},
		{Type: controlruntime.EventToolStarted, Payload: controlruntime.ToolPayload{CallID: "background-call", SubAgentID: "background-child", ToolName: "shell", Preview: "background-tool"}},
		{Type: controlruntime.EventSubAgentStarted, Payload: controlruntime.SubAgentPayload{ID: "background-child", SessionID: "other-session", Status: "running"}},
	}
	for _, event := range events {
		event.RunID = "task_background-child"
		m.handleRuntimeEvent(event)
	}
	after := ansi.Strip(m.Messages.Render())
	if after != before {
		t.Fatalf("background event changed foreground render:\nbefore=%s\nafter=%s", before, after)
	}
	if m.metrics.TurnPrompt != 7 {
		t.Fatal("background metrics replaced foreground usage")
	}
	if len(m.taskStates) != 1 || m.taskStates["foreground-child"].Status != "running" {
		t.Fatalf("background lifecycle polluted foreground summary: %+v", m.taskStates)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventApprovalRequested, RunID: "task_background-child", Payload: controlruntime.ApprovalView{ID: "background-approval", SubAgentID: "background-child", ToolName: "shell"}})
	if m.state != stateConfirming {
		t.Fatal("background approval was hidden")
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventApprovalResolved, RunID: "task_background-child", Payload: controlruntime.ApprovalView{ID: "background-approval", SubAgentID: "background-child"}})
	if m.state != stateProcessing {
		t.Fatal("background approval resolution was hidden")
	}
}

func TestTodoFloatPreservesUnderlayOutsideFrame(t *testing.T) {
	m := openedTaskModel(t)
	background := lipgloss.NewStyle().Background(lipgloss.Color("#354657")).Width(80).Height(24).Render("主窗口")
	underlay := lipgloss.NewCanvas(80, 24).Compose(lipgloss.NewLayer(background))
	m.showCommandResult("/todos", "已完成 0/1\n▸ 1. 检查")
	canvas := lipgloss.NewCanvas(80, 24).Compose(lipgloss.NewLayer(m.todoPopupView(background).Content))
	ox, oy := -1, -1
	for y := range 24 {
		for x := range 80 {
			if canvas.CellAt(x, y).Content == "╭" {
				ox, oy = x, y
			}
		}
	}
	if ox < 1 || oy < 1 {
		t.Fatal("short checklist must float inside the conversation")
	}
	for y := 0; y < 24; y++ {
		for x := 0; x < 80; x++ {
			inside := x >= ox && x <= 79-ox && y >= oy && y <= 23-oy
			got := canvas.CellAt(x, y)
			if got.Width == 0 {
				continue
			}
			if !inside {
				want := underlay.CellAt(x, y).Style.Bg
				if got.Style.Bg == nil || want == nil {
					t.Fatal("lost explicit parent background")
				}
				r, g, b, a := got.Style.Bg.RGBA()
				wr, wg, wb, wa := want.RGBA()
				if r != wr || g != wg || b != wb || a != wa {
					t.Fatalf("background escaped frame at %d,%d", x, y)
				}
			} else if got.Style.Bg == nil {
				t.Fatalf("straight border/interior has a background hole at %d,%d", x, y)
			}
		}
	}

}

func TestTaskOverlayPreservesMainDraftAndScroll(t *testing.T) {
	m := openedTaskModel(t)
	index, line := m.Messages.ViewportAnchor()
	draft := m.Input.Value()
	openTestDetail(m)
	m.Update(tea.PasteMsg{Content: "不能进入主输入框"})
	m.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyUp})
	m.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if !strings.Contains(m.tasks.View(150, 24), "当前会话") || !m.tasks.IsOpen() {
		t.Fatal("Esc did not return to the task list")
	}
	m.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.tasks.IsOpen() || m.Input.Value() != draft {
		t.Fatal("overlay damaged main draft")
	}
	gotIndex, gotLine := m.Messages.ViewportAnchor()
	if gotIndex != index || gotLine != line {
		t.Fatal("overlay moved main viewport")
	}
}

func TestTaskOverlayCoversTerminal(t *testing.T) {
	m := openedTaskModel(t)
	for _, size := range [][2]int{{120, 36}, {80, 24}, {40, 12}, {20, 10}, {12, 6}, {6, 3}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		view := m.View().Content
		if lipgloss.Width(view) != size[0] || lipgloss.Height(view) != size[1] {
			t.Fatalf("overlay overflows %v: %dx%d", size, lipgloss.Width(view), lipgloss.Height(view))
		}
		if size[0] >= 60 && size[1] >= 16 {
			lines := strings.Split(ansi.Strip(view), "\n")
			wantBorder := "   ╭" + strings.Repeat("─", size[0]-8) + "╮"
			if strings.TrimSpace(lines[0]+lines[1]+lines[len(lines)-2]+lines[len(lines)-1]) != "" ||
				strings.TrimRight(lines[2], " ") != wantBorder {
				t.Fatalf("task panel lost its centered margins at %v", size)
			}
		}
		if strings.Contains(ansi.Strip(view), m.Input.Value()) {
			t.Fatal("covered conversation draft is still visible")
		}
	}
}

func TestTaskOverlayApprovalTemporarilyOwnsFocus(t *testing.T) {
	m := openedTaskModel(t)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventApprovalRequested, Payload: controlruntime.ApprovalView{ID: "approval", ToolName: "shell", SubAgentID: "test-agent"}})
	if m.state != stateConfirming || !m.tasks.IsOpen() {
		t.Fatal("approval did not suspend observation")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.state == stateConfirming || !m.tasks.IsOpen() {
		t.Fatal("approval did not restore observer")
	}
}

func TestTaskOverlayTerminalPreview(t *testing.T) {
	if os.Getenv("NEKOCODE_TASK_INTERACTIVE") == "" {
		t.Skip("interactive preview not requested")
	}
	m := openedTaskModel(t)
	if os.Getenv("NEKOCODE_TASK_PREVIEW_HUNDRED") == "1" {
		page := hundredTaskTestPage()
		m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
		for _, item := range page.Items {
			kind := controlruntime.EventSubAgentStarted
			if item.Status == "completed" {
				kind = controlruntime.EventSubAgentEnded
			}
			m.handleRuntimeEvent(controlruntime.Event{Type: kind, Payload: controlruntime.SubAgentPayload{ID: item.ID, Status: item.Status}})
		}
		refreshTestTasks(m, page)
	}
	m.Input.Clear()
	if _, err := tea.NewProgram(m).Run(); err != nil {
		t.Fatal(err)
	}
}

func hundredTaskTestPage() controlruntime.SubagentPage {
	page := controlruntime.SubagentPage{SessionID: "parent", Total: 100}
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("agent-%03d", i)
		if i == 0 {
			id = "test-agent"
		}
		status := "completed"
		if i < 8 {
			status = "running"
		} else if i < 40 {
			status = "queued"
		}
		page.Items = append(page.Items, controlruntime.SubagentSummary{ID: id, SessionID: "parent", Profile: "explore", Prompt: fmt.Sprintf("检查样例文件 %d 的接口兼容性", i), Status: status, Recorded: status != "queued", TranscriptSeq: 4})
	}
	return page
}

func TestHundredTaskOverlayResizesAndPreservesMainDraft(t *testing.T) {
	m := openedTaskModel(t)
	page := hundredTaskTestPage()
	page.Items[99].Title = "Last worker 099"
	refreshTestTasks(m, page)
	draft := m.Input.Value()
	for _, size := range [][2]int{{120, 36}, {80, 24}, {40, 12}, {20, 10}, {80, 24}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		m.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyEnd})
		if !strings.Contains(ansi.Strip(m.tasks.View(150, 24)), "› Last worker 099") {
			t.Fatal("cannot navigate to last of 100 tasks", m.tasks.View(150, 24))
		}
		m.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyHome})
		openTestDetail(m)
		view := m.View().Content
		if lipgloss.Width(view) > size[0] || lipgloss.Height(view) > size[1] {
			t.Fatal("large task detail overflowed resized terminal")
		}
		m.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyEscape})
		m.toggleTasks()
		m.toggleTasks()
		if m.Input.Value() != draft || !strings.Contains(m.tasks.View(150, 24), "100") {
			t.Fatal("overlay lost main draft or task rows")
		}
	}
}

func TestTaskOverlaySnapshots(t *testing.T) {
	dir := os.Getenv("NEKOCODE_TASK_SNAPSHOTS")
	if dir == "" {
		t.Skip("snapshot export not requested")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	m := openedTaskModel(t)
	for _, detail := range []bool{false, true} {
		if detail {
			openTestDetail(m)
		}
		for _, size := range [][2]int{{100, 30}, {40, 12}} {
			m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			name := fmt.Sprintf("tasks-%t-%dx%d.txt", detail, size[0], size[1])
			if err := os.WriteFile(filepath.Join(dir, name), []byte(ansi.Strip(m.View().Content)), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

type taskBackgroundRenderCounter struct {
	components.Item
	renders int
}

func (c *taskBackgroundRenderCounter) Render(width int) string {
	c.renders++
	return c.Item.Render(width)
}

func TestTaskOverlayDefersHiddenMainRendering(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	m.Messages.SetProcessing(true)
	items := m.Messages.Items()
	counter := &taskBackgroundRenderCounter{Item: items[len(items)-1]}
	m.Messages.ReplaceItem(len(items)-1, counter)
	_ = m.View()
	before := counter.renders
	for range 20 {
		m.Messages.ProcessStreamText(" retained")
		_ = m.View()
	}
	m.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	_ = m.View()
	if counter.renders != before {
		t.Fatalf("hidden main card rendered %d extra times before returning from detail", counter.renders-before)
	}
	m.closeTasks()
	_ = m.View()
	if counter.renders != before+1 || m.Messages.AccumulatedText() != strings.Repeat(" retained", 20) || !m.Messages.AtBottom() {
		t.Fatal("closing overlay did not render all accumulated main output once at the bottom")
	}
}

func TestTaskPanelResizesAndYieldsToFocusedControls(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	m.Messages.SetProcessing(true)
	_ = m.View()
	m.Messages.ProcessStreamText("new main text")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	frame := m.View().Content
	if lipgloss.Width(frame) != 100 || lipgloss.Height(frame) != 30 {
		t.Fatal("task panel did not resize")
	}
	m.Messages.ProcessStreamText(" after resize")
	for _, state := range []chatState{stateQuestioning, stateConfirming} {
		m.state = state
		if view := m.View().Content; !strings.Contains(view, "after resize") {
			t.Fatal("focused controls did not restore the live conversation")
		}
		m.state = stateProcessing
		_ = m.View()
	}
	m.closeTasks()
	view := m.View()
	if !strings.Contains(view.Content, "after resize") {
		t.Fatal("main streaming output disappeared after closing overlay")
	}
}

func TestMainStreamReusesTaskViewUntilTaskFrame(t *testing.T) {
	m := openedTaskModel(t)
	listen := openTestDetail(m)
	m.Messages.SetProcessing(true)
	before := m.View().Content
	m.Update(runtimeEventMsg{event: controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: "main-only delta"}}})
	if m.tasks.CachedView(func(string) string { t.Fatal("frame cache invalidated"); return "" }) != before || m.View().Content != before || m.Messages.AccumulatedText() != "main-only delta" {
		t.Fatal("main delta failed to preserve the visible task frame and accumulate data")
	}
	streamTestFrame(m, listen, "NEW_TASK_FRAME")
	// Bubble Tea can process another delta before it paints the new frame.
	m.Update(runtimeEventMsg{event: controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: "next main delta"}}})
	if !strings.Contains(m.View().Content, "NEW_TASK_FRAME") {
		t.Fatal("main stream cache hid a newer task frame")
	}
}

func BenchmarkTaskMainStreamWhileDetailOpen(b *testing.B) {
	m := openedTaskModel(b)
	openTestDetail(m)
	m.Messages.SetProcessing(true)
	m.Messages.ProcessStreamText(strings.Repeat("Streaming **main output**.\n", 200))
	_ = m.View()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		m.Update(runtimeEventMsg{event: controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: " delta"}}})
		_ = m.View()
	}
}

func TestTaskOverlaySuspendsReplacementMessages(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	_ = m.View()
	// Session history can finish loading after the overlay background was cached.
	sty := styles.DefaultStyles()
	m.Messages = components.NewMessages(80, 12, &sty)
	m.Messages.SetProcessing(true)
	items := m.Messages.Items()
	counter := &taskBackgroundRenderCounter{Item: items[len(items)-1]}
	m.Messages.ReplaceItem(len(items)-1, counter)
	_ = m.View()
	before := counter.renders
	m.Messages.ProcessStreamText("replacement output")
	_ = m.View()
	if counter.renders != before {
		t.Fatal("replacement messages rendered underneath cached overlay")
	}
	m.closeTasks()
	_ = m.View()
	if m.Messages.AccumulatedText() != "replacement output" {
		t.Fatal("replacement stream was lost")
	}
}

type taskFakeRuntime struct {
	statusFakeBot
	page    controlruntime.SubagentPage
	history controlruntime.SubagentHistoryPage
	stream  chan controlruntime.Event
}

func (*taskFakeRuntime) CurrentSessionID() string { return "parent" }
func (r *taskFakeRuntime) Subagents(controlruntime.SubagentFilter) (controlruntime.SubagentPage, error) {
	return r.page, nil
}

func (r *taskFakeRuntime) SubagentHistory(string, string, int, int) (controlruntime.SubagentHistoryPage, error) {
	return r.history, nil
}

func (r *taskFakeRuntime) Events(_ context.Context, filter controlruntime.EventFilter) (<-chan controlruntime.Event, error) {
	if filter.SubAgentID != "" {
		return r.stream, nil
	}
	return make(chan controlruntime.Event), nil
}

func openedTaskModel(t testing.TB) *Model {
	t.Helper()
	rt := &taskFakeRuntime{page: taskTestPage(), history: taskTestHistory(), stream: make(chan controlruntime.Event, 1)}
	m, err := newChineseTestModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	m.Ready = true
	m.resizeMessages()
	m.Input.SetValue("尚未发送的主会话草稿")
	m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: "主 agent 正在处理认证模块。"})
	m.handleTaskMessage(m.toggleTasks()().(tea.BatchMsg)[0]())
	// The pending approval is promoted to the first row. Select the running worker.
	m.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyDown})
	t.Cleanup(m.closeTasks)
	return m
}

func openTestDetail(m *Model) tea.Cmd {
	batch := m.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyEnter})().(tea.BatchMsg)
	_, listen := m.handleTaskMessage(batch[0]())
	m.handleTaskMessage(batch[1]())
	return listen
}

func refreshTestTasks(m *Model, page controlruntime.SubagentPage) {
	rt := m.Runtime.(*taskFakeRuntime)
	rt.page = page
	m.handleTaskMessage(m.handleTaskKey(tea.KeyPressMsg{Code: 'r'})())
}

func taskTestPage() controlruntime.SubagentPage {
	return controlruntime.SubagentPage{SessionID: "parent", Total: 3, Items: []controlruntime.SubagentSummary{
		{ID: "test-agent", SessionID: "parent", Profile: "coder", Prompt: "迁移认证接口，保留旧客户端兼容入口", Status: "running", Phase: "Running go test", Recorded: true, TranscriptSeq: 4},
		{ID: "review-agent", SessionID: "parent", Profile: "reviewer", Prompt: "审查认证模块的安全问题", Status: "completed", Recorded: true},
		{ID: "verify-agent", SessionID: "parent", Profile: "explore", Prompt: "验证数据库配置", Status: "waiting_question", Recorded: true},
	}}
}

func taskTestHistory() controlruntime.SubagentHistoryPage {
	return controlruntime.SubagentHistoryPage{SessionID: "parent", SubagentID: "test-agent", Before: 1, End: 4, Total: 4, Records: []controlruntime.SubagentRecord{
		{Sequence: 1, Role: "user", Content: "迁移认证接口，保留旧客户端兼容入口"},
		{Sequence: 2, Role: "assistant", Content: "已找到三个调用点，正在验证接口兼容性。", ToolCalls: []controlruntime.SubagentToolCall{{ID: "read-1", Name: "read", Arguments: `{"path":"auth/login.go"}`}}},
		{Sequence: 3, Role: "tool", ToolCallID: "read-1", Content: "[auth/login.go#abc]\n1:package auth\n2:func Login() {}"},
		{Sequence: 4, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "shell-1", Name: "shell", Arguments: `{"command":"go test ./auth/..."}`}}},
	}}
}

func streamTestFrame(m *Model, listen tea.Cmd, text string) tea.Cmd {
	rt := m.Runtime.(*taskFakeRuntime)
	rt.stream <- controlruntime.Event{Type: controlruntime.EventSubAgentOutput, Payload: controlruntime.SubAgentOutput{ID: "test-agent", MessageSeq: 5, Kind: "message", Text: text}}
	_, cmd := m.handleTaskMessage(listen())
	batch := cmd().(tea.BatchMsg)
	m.Update(batch[1]())
	return batch[0]
}

func TestTaskPanelSessionResetRejectsPreviousList(t *testing.T) {
	m := openedTaskModel(t)
	rt := m.Runtime.(*taskFakeRuntime)
	rt.page.Items[0].Title = "old session worker"
	late := m.handleTaskKey(tea.KeyPressMsg{Code: 'r'})()
	m.onSessionChanged(controlruntime.Event{Payload: controlruntime.SessionPayload{Reason: "resume", ID: "parent"}})
	if m.tasks.IsOpen() {
		t.Fatal("session change left the task panel open")
	}
	rt.page = taskTestPage()
	rt.page.Items[0].Title = "new session worker"
	batch := m.toggleTasks()().(tea.BatchMsg)
	m.Update(batch[0]())
	m.Update(late)
	got := ansi.Strip(m.tasks.View(120, 24))
	if strings.Contains(got, "old session worker") || !strings.Contains(got, "new session worker") {
		t.Fatalf("late page replaced new session: %s", got)
	}
}

func TestTaskReportReturnPreservesDraftSelectionAndCopy(t *testing.T) {
	m := openedTaskModel(t)
	draft := m.Input.Value()
	before := m.tasks.View(120, 24)
	m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	if m.panel == nil || !strings.Contains(m.panel.Content, "/ 搜索") {
		t.Fatal("shortcut report not shown")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.panel != nil || !m.tasks.IsOpen() || m.tasks.View(120, 24) != before || m.Input.Value() != draft {
		t.Fatal("report changed selection or draft")
	}
	m.showInfo("交接记录", "完整报告\nhttps://example.org/report")
	if m.panel.CopyText != m.panel.Content {
		t.Fatal("report copied only its link")
	}
}
