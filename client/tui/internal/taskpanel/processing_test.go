package taskpanel

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components"
	"nekocode/client/tui/components/block"
	"nekocode/client/tui/components/processing"
	"nekocode/client/tui/internal/transcript"
	"nekocode/client/tui/styles"
	controlruntime "nekocode/runtime"
)

func TestTaskStatusShowsOnlyCurrentOutput(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	calls := []controlruntime.SubagentToolCall{{ID: "edit", Name: "edit", Arguments: `{"path":"main.go","old_string":"a","new_string":"b"}`}}
	for i := 0; i < 5; i++ {
		calls = append(calls, controlruntime.SubagentToolCall{ID: fmt.Sprint(i), Name: "read", Arguments: `{"path":"main.go"}`})
	}
	page := controlruntime.SubagentHistoryPage{Before: 1, End: 8, Total: 8}
	page.Records = []controlruntime.SubagentRecord{{Sequence: 1, Role: "user", Content: "inspect"}, {Sequence: 2, Role: "assistant", Content: ".", ToolCalls: calls}}
	for i, call := range calls {
		page.Records = append(page.Records, controlruntime.SubagentRecord{Sequence: i + 3, Role: "tool", ToolCallID: call.ID, Content: "ok"})
	}
	m.Update(taskHistoryMsg{generation: m.overlay.generation, request: d.request, id: d.id, page: page})
	sendTaskOutput(m, 1, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 9, Kind: "message", Text: "正在核对结果", Reasoning: "检查修改证据"})
	m.Update(taskFrameMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id})
	if d.processing == nil || d.processing.OutputText() != "正在核对结果" || d.processing.ThinkingText() != "检查修改证据" {
		t.Fatal("task text and reasoning bypass the shared processing card")
	}
	for _, height := range []int{12, 24} {
		m.View(80, height)
		view := taskScrolledContent(d)
		if !strings.Contains(view, "正在核对结果") || strings.Contains(view, "检查修改证据") || !strings.Contains(view, "main.go") {
			t.Fatalf("unexpected live preview: %s", view)
		}
	}
	if len(d.entries) != 2 {
		t.Fatalf("intermediate text became independent messages: %d", len(d.entries))
	}
}

func TestTaskProcessOmitsDotOnlyAssistantMessages(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.page.Records[1].Content = ".\n...\n   "
	d.page.Records[1].Reasoning = ""
	d.page.Records[2].Content = "."
	m.rebuildTaskDetail()
	if d.processing.OutputText() != "" {
		t.Fatal("dot-only intermediate assistant message was rendered")
	}
	sendTaskOutput(m, 1, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "text_delta", Text: "."})
	m.Update(taskFrameMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id})
	if d.processing.OutputText() != "" {
		t.Fatal("dot-only live assistant message was rendered")
	}
	openProcessTool(t, m, "read-1")
	if d.inspectedEntry.content != "." {
		t.Fatal("real tool output was filtered")
	}
}

func TestTaskStatusShowsOnlySuccessfulTaskListUpdates(t *testing.T) {
	records := []controlruntime.SubagentRecord{{Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "todo", Name: "todo_write", Arguments: `{"todos":[{"content":"验证接口","status":"in_progress"}]}`}}}}
	records = append(records, controlruntime.SubagentRecord{Role: "tool", ToolCallID: "todo"})
	results := transcript.IndexTools(records, 0, nil)
	if items, receipt := taskProcessingTodos(results); len(items) != 1 || items[0].Content != "验证接口" || receipt != "" {
		t.Fatal("missing tasks section data")
	}
	results.ByID["todo"].Result.IsError = true
	if items, receipt := taskProcessingTodos(results); len(items) > 0 || receipt != "" {
		t.Fatal("failed todo update was shown as applied")
	}
	const partial = "Plan plan-1 (sequential=false, 2/5 completed):\n4. ▸ in_progress edit\n! example"
	records = append(records,
		controlruntime.SubagentRecord{Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "patch", Name: "todo_update"}, {ID: "bad", Name: "todo_update"}}},
		controlruntime.SubagentRecord{Role: "tool", ToolCallID: "patch", Content: partial},
		controlruntime.SubagentRecord{Role: "tool", ToolCallID: "bad", IsError: true, Content: "rejected"})
	results = transcript.IndexTools(records, 0, nil)
	if items, receipt := taskProcessingTodos(results); len(items) != 0 || receipt != partial {
		t.Fatalf("partial update shown as a full plan: %v / %q", items, receipt)
	}
	m := openedTaskModel(t)
	openTestDetail(m)
	p := m.overlay.detail.processing
	p.SetTodos(taskProcessingTodos(results))
	view := ansi.Strip(p.Render(80))
	if !strings.Contains(view, "2/5 completed") || strings.Contains(view, "example") || strings.Contains(view, "rejected") {
		t.Fatalf("partial update was misread: %s", view)
	}
}

func TestTaskInspectorPreservesSavedToolArguments(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	call := controlruntime.SubagentToolCall{ID: "process", Name: "process", Arguments: `{"action":"wait","task_id":"job"}`}
	d.page.Records = []controlruntime.SubagentRecord{{Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{call}}}
	d.tools[call.ID] = liveTaskTool{done: true}
	openProcessTool(t, m, call.ID)
	got := d.inspectedEntry.call
	if got.Arguments != call.Arguments {
		t.Fatalf("inspector discarded saved parameters: %q", got.Arguments)
	}
}

func TestTaskStatusFollowsShortPrompt(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.info.Prompt = "SHORT_PROMPT"
	m.rebuildTaskDetail()
	for _, height := range []int{24, 40} {
		m.View(80, height)
		d.follow = false
		d.list.ScrollToTop()
		lines := strings.Split(ansi.Strip(m.View(80, height)), "\n")
		prompt, card := -1, -1
		for i, line := range lines {
			if strings.Contains(line, "SHORT_PROMPT") {
				prompt = i
			}
			if strings.Contains(line, "┌") && card < 0 {
				card = i
			}
		}
		if prompt < 0 || card <= prompt || card-prompt > 3 {
			t.Fatalf("status detached from prompt at height %d: prompt=%d card=%d", height, prompt, card)
		}
	}
}

func TestTaskStatusSpinnerRefreshesCachedListWithoutMovingReader(t *testing.T) {
	for _, follow := range []bool{true, false} {
		t.Run(fmt.Sprintf("follow=%v", follow), func(t *testing.T) {
			m := openedTaskModel(t)
			sp := spinner.New()
			sp.Spinner = spinner.Dot
			m.Spin = func() { sp, _ = sp.Update(spinner.TickMsg{}); m.SetSpinner(sp.View()) }

			openTestDetail(m)
			d := m.overlay.detail
			d.follow = follow
			d.processing.SetSpinnerView(sp.View())
			// Warm the history cache before the animation advances.
			m.View(80, 24)
			// Keep the animated row visible even when automatic following is paused.
			d.list.ScrollToBottom()
			before := d.list.Render()
			index, line := d.list.ViewportAnchor()
			previousSpinner := sp.View()
			m.Spin()
			if sp.View() == previousSpinner {
				t.Fatal("test tick did not advance the spinner")
			}
			after := d.list.Render()
			if after == before || !strings.Contains(after, sp.View()) {
				t.Fatal("status animation stayed frozen in the history render cache")
			}
			gotIndex, gotLine := d.list.ViewportAnchor()
			if gotIndex != index || gotLine != line {
				t.Fatal("status animation moved the reader")
			}
		})
	}
}

func TestTaskStatusKeepsCurrentTodoAndOutputInScrollableContent(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.processing.SetBlocks([]block.ContentBlock{
		{Type: block.BlockTool, ToolName: "read", ToolArgs: "main.go", Done: true},
		{Type: block.BlockTool, ToolName: "edit", ToolArgs: "main.go", Content: "updated", Done: true},
	})
	d.processing.SetTodos([]controlruntime.TodoItem{
		{Status: "in_progress", Content: "检查结果"},
	}, "")
	d.processing.SetStreamText("输出内容", "推理内容")
	d.list.InvalidateItem(d.list.Len() - 1)
	for _, height := range []int{10, 16, 24} {
		m.View(80, height)
		card := taskScrolledContent(d)
		for _, section := range []string{"▸ 检查结果", "输出内容"} {
			if !strings.Contains(card, section) {
				t.Fatalf("scrollable card lost %s at height %d: %s", section, height, card)
			}
		}
	}
}

// Collect content as a reader scrolls, including sections outside the viewport.
func taskScrolledContent(d *taskDetail) string {
	index, line := d.list.ViewportAnchor()
	defer d.list.RestoreViewportAnchor(index, line)
	d.list.ScrollToTop()
	var out strings.Builder
	for i := 0; i <= d.list.TotalContentHeight(); i++ {
		out.WriteString(d.list.Render())
		out.WriteByte('\n')
		if d.list.AtBottom() {
			break
		}
		d.list.ScrollBy(1)
	}
	return ansi.Strip(out.String())
}

func TestTaskStatusRetainsOutputAcrossToolCallsAndEmptyStreamReset(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.page.Records = []controlruntime.SubagentRecord{
		{Sequence: 1, Role: "assistant", Content: "已找到配置入口，继续检查调用链", ToolCalls: []controlruntime.SubagentToolCall{{ID: "read", Name: "read", Arguments: `{"path":"main.go"}`}}},
		{Sequence: 2, Role: "tool", ToolCallID: "read", Content: "file contents"},
		{Sequence: 3, Role: "assistant", Content: ".", ToolCalls: []controlruntime.SubagentToolCall{{ID: "grep", Name: "grep", Arguments: `{"pattern":"config"}`}}},
	}
	d.page.End, d.page.Total = 3, 3
	m.rebuildTaskDetail()
	for _, kind := range []string{"reset", "reasoning_delta", "text_delta"} {
		text := ""
		if kind == "reasoning_delta" {
			text = "检查边界条件"
		}
		if kind == "text_delta" {
			text = "调用链检查完成"
		}
		sendTaskOutput(m, uint64(d.eventSeq+1), controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 4, Kind: kind, Text: text})
		m.Update(taskFrameMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id})
		want := "已找到配置入口，继续检查调用链"
		if kind == "text_delta" {
			want = text
		}
		if got := d.processing.OutputText(); got != want {
			t.Fatalf("output lost at %s: got %q want %q", kind, got, want)
		}
		m.View(80, 24)
		visible := taskScrolledContent(d)
		if !strings.Contains(visible, want) {
			t.Fatalf("compact task hid intermediate output at %s: %s", kind, visible)
		}
	}
}

func TestTaskDetailOwnsAnimationClockWhenForegroundIsIdle(t *testing.T) {
	m := openedTaskModel(t)
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	m.Spin = func() { sp, _ = sp.Update(spinner.TickMsg{}); m.SetSpinner(sp.View()) }

	openTestDetail(m)
	m.Busy = false
	d := m.overlay.detail
	m.Close()
	command := m.Open()
	batch, ok := command().(tea.BatchMsg)
	if !ok {
		t.Fatal("missing task commands")
	}
	var animation tea.Msg
	for _, cmd := range batch {
		msg := cmd()
		if msg != nil && reflect.TypeOf(msg).Name() == "taskAnimationMsg" {
			animation = msg
			break
		}
	}
	if animation == nil {
		t.Fatal("task overlay has no independent animation clock")
	}
	d.processing.SetSpinnerView(sp.View())
	m.View(80, 24)
	before := sp.View()
	_, next := m.Update(animation)
	if next == nil || sp.View() == before {
		t.Fatal("idle foreground froze task animation")
	}
	after := d.list.Render()
	if !strings.Contains(after, sp.View()) {
		t.Fatal("task animation frame stayed in render cache")
	}
	m.Close()
	_, next = m.Update(animation)
	if next != nil {
		t.Fatal("closed overlay kept animation alive")
	}
}

func TestTaskAnimationIgnoresOldGenerationAndAvoidsDoubleForegroundClock(t *testing.T) {
	m := openedTaskModel(t)
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	m.Spin = func() { sp, _ = sp.Update(spinner.TickMsg{}); m.SetSpinner(sp.View()) }

	openTestDetail(m)
	generation := m.overlay.generation
	m.Busy = true
	before := sp.View()
	_, next := m.Update(taskAnimationMsg{generation: generation})
	if next == nil || sp.View() != before {
		t.Fatal("task clock duplicated foreground animation")
	}
	m.Busy = false
	_, next = m.Update(taskAnimationMsg{generation: generation - 1})
	if next != nil || sp.View() != before {
		t.Fatal("stale overlay animated current detail")
	}
}

func TestEnteringTaskDetailRestartsAnimationAfterGenerationChange(t *testing.T) {
	m := openedTaskModel(t)
	generation := m.overlay.generation
	command := m.openSelectedTask()
	if m.overlay.generation == generation {
		t.Fatal("test did not navigate to a new detail generation")
	}
	batch, ok := command().(tea.BatchMsg)
	if !ok {
		t.Fatal("missing detail commands")
	}
	found := false
	for _, cmd := range batch {
		message := cmd()
		if message != nil && reflect.TypeOf(message).Name() == "taskAnimationMsg" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("entering detail invalidated animation without restarting it")
	}
}

func TestTaskAndMainStatusRenderIdentically(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	calls := []controlruntime.SubagentToolCall{
		{ID: "read", Name: "read", Arguments: `{"path":"main.go"}`},
		{ID: "process", Name: "process", Arguments: `{"action":"list"}`},
		{ID: "edit", Name: "edit", Arguments: `{"path":"main.go","old_string":"a","new_string":"b"}`},
	}
	d.page.Records = []controlruntime.SubagentRecord{{Sequence: 1, Role: "assistant", Content: ".", ToolCalls: calls}}
	sty := styles.DefaultStyles()
	main := components.NewMessages(80, 12, &sty)
	main.SetLanguage(m.language)
	main.SetProcessing(true)
	for i, call := range calls {
		payload := controlruntime.ToolPayload{CallID: call.ID, ToolName: call.Name, Args: call.Arguments, Output: "ok"}
		if call.Name == "edit" {
			payload.Output = "[main.go#v2]\n 1:package main\n-2:old value\n+2:new value\n---\n*2:reference copy"
		}
		transcript.ApplyTool(main, m.language, controlruntime.EventToolStarted, payload)
		transcript.ApplyTool(main, m.language, controlruntime.EventToolCompleted, payload)
		d.page.Records = append(d.page.Records, controlruntime.SubagentRecord{Sequence: i + 2, Role: "tool", ToolCallID: call.ID, Content: payload.Output})
	}
	d.page.End, d.page.Total = 4, 4
	sendTaskOutput(m, 1, controlruntime.SubAgentOutput{ID: d.id, MessageSeq: 5, Kind: "message", Text: "核对结果", Reasoning: "检查证据"})
	m.rebuildTaskDetail()
	main.ProcessStreamText("核对结果")
	main.ProcessThinkingText("检查证据")
	main.UpdateProcessing(func(p *processing.ProcessingItem) {
		p.SetStatusText(d.info.Phase)
		p.UseHistorySummary(m.language)
		view := ansi.Strip(d.processing.Render(80))
		if !strings.Contains(view, "- old value") || !strings.Contains(view, "+ new value") || strings.Contains(view, "reference copy") {
			t.Fatalf("missing task diff or duplicated file view:\n%s", view)
		}
		for _, width := range []int{40, 80, 120} {
			if got, want := d.processing.Render(width), p.Render(width); got != want {
				t.Fatalf("status differs at width %d: task=%q main=%q", width, got, want)
			}
			for _, height := range []int{6, 12, 40} {
				if d.processing.RenderWithin(width, height) != p.RenderWithin(width, height) {
					t.Fatalf("bounded status differs at %dx%d", width, height)
				}
			}
		}
	})
}
