package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/internal/i18n"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/api"
	"nekocode/tui/components/block"
	"nekocode/tui/components/message"
	"nekocode/tui/components/processing"
	"nekocode/tui/internal/transcript"
)

type activityTestRuntime struct {
	tickFakeBot
	session string
}

func (r *activityTestRuntime) CurrentSessionID() string                         { return r.session }
func (r *activityTestRuntime) SessionActivityReader() api.SessionActivityReader { return r }
func (r *activityTestRuntime) SessionTurns(context.Context, string) ([]api.SessionTurn, error) {
	return []api.SessionTurn{{Prompt: "first"}, {Prompt: "second", Calls: []api.SessionCall{{Name: "read", ID: "a", Sequence: 3, ResultSequence: 4}}}}, nil
}

func (r *activityTestRuntime) SessionTurnText(_ string, t api.SessionTurn) (api.TurnText, error) {
	return api.TurnText{Prompt: t.Prompt + " question", Answer: t.Prompt + " answer"}, nil
}

func (r *activityTestRuntime) SessionCallDetail(string, api.SessionCall) (api.CallDetail, error) {
	return api.CallDetail{DisplayBlock: api.DisplayBlock{Args: `{"path":"main.go"}`, Content: "hello from tool"}}, nil
}

func TestSessionActivityNavigation(t *testing.T) {
	rt := &activityTestRuntime{session: "one"}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if !strings.Contains(m.View().Content, "Alt+T") {
		t.Fatal("main screen did not advertise the history shortcut")
	}
	m.Input.SetValue("draft")
	_, load := m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModAlt})
	if load == nil || m.panel == nil {
		t.Fatal("shortcut did not open history")
	}
	m.Update(load())
	if !strings.Contains(m.View().Content, "second") {
		t.Fatal("latest turn missing")
	}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	_, load = m.Update(enter)
	m.Update(load())
	view := ansi.Strip(m.View().Content)
	if n := m.panel.Activity.Overview.Len(); n != 2 {
		t.Fatalf("expected only the question and answer, got %d messages", n)
	}
	q, answer := strings.Index(view, "second question"), strings.Index(view, "second answer")
	if q < 0 || answer <= q || strings.Contains(view, "read") || !strings.Contains(view[q:answer], strings.Repeat("─", 20)) {
		t.Fatalf("wrong overview: %s", view)
	}
	m.Update(tea.KeyPressMsg{Code: 'p'})
	if process := ansi.Strip(m.View().Content); !strings.Contains(process, "read") || strings.Contains(process, "second answer") {
		t.Fatalf("wrong process page: %s", process)
	}
	_, load = m.Update(enter)
	m.Update(load())
	if !strings.Contains(m.View().Content, "hello from tool") || !strings.Contains(m.View().Content, "main.go") {
		t.Fatal("detail missing")
	}
	esc := tea.KeyPressMsg{Code: tea.KeyEscape}
	m.Update(esc)
	m.Update(esc)
	if !strings.Contains(m.View().Content, "second answer") {
		t.Fatal("back lost selected turn")
	}
	m.Update(esc)
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	_, load = m.Update(enter)
	m.Update(load())
	if view := m.View().Content; !strings.Contains(view, "first question") || !strings.Contains(view, "first answer") || strings.Contains(view, "second answer") {
		t.Fatal("turn without tools lost its exchange")
	}
	m.Update(esc)
	m.Update(esc)
	if m.panel != nil || m.Input.Value() != "draft" {
		t.Fatal("draft or focus lost")
	}
	ok, cmd := m.tryLocalCommand("/turns")
	if !ok || cmd == nil {
		t.Fatal("slash command did not open history")
	}
	rt.session = "two"
	m.Update(cmd())
	if m.panel != nil {
		t.Fatal("stale session still visible")
	}
}

func TestNoArgumentRoleLookupFollowsLiveLanguage(t *testing.T) {
	m, err := NewModel(&activityTestRuntime{session: "one"})
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	payload := controlruntime.ToolPayload{ToolName: "agent_profiles", CallID: "roles", Args: "{}"}
	for _, event := range []controlruntime.EventType{controlruntime.EventToolStarted, controlruntime.EventToolCompleted} {
		m.applyRuntimeToolEvent(controlruntime.Event{Type: event, Payload: payload})
	}
	for _, lang := range []i18n.Language{i18n.Chinese, i18n.English} {
		m.setLanguage(lang)
		m.Messages.UpdateProcessing(func(p *processing.ProcessingItem) {
			view := strings.Join(strings.Fields(ansi.Strip(p.Render(80))), " ")
			if !strings.Contains(view, lang.Text("已完成 agent_profiles 列出可用角色", "Done agent_profiles List available roles")) {
				t.Fatalf("%s: %s", lang, view)
			}
		})
	}
}

func TestLiveCardWithHistoryKeepsFocusAsCallsSettle(t *testing.T) {
	m, err := NewModel(&activityTestRuntime{session: "one"})
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.Chinese)
	m.transitionTo(stateProcessing)
	m.Messages.UpdateProcessing(func(p *processing.ProcessingItem) {
		p.SetStatusText("Running (12.3s)")
		p.SetBlocks([]block.ContentBlock{
			{Type: block.BlockTool, ToolName: "read", Content: "old tool output", Done: true},
			{Type: block.BlockTool, ToolName: "shell", CallID: "build", ToolArgs: "go build"},
		})
		p.SetTodos([]controlruntime.TodoItem{
			{Status: "completed", Content: "old todo"},
			{Status: "in_progress", Content: "build app"},
			{Status: "pending", Content: "future todo"},
		}, "")
		p.SetStreamText("line one\nline two\nline three", "hidden reasoning")
		view := strings.Join(strings.Fields(ansi.Strip(p.Render(60))), " ")
		for _, want := range []string{"执行中", "12.3s", "已完成 read", "执行中 shell go build", "待办 1/3", "▸ build app", "line two", "line three"} {
			if !strings.Contains(view, want) {
				t.Fatalf("missing %q:\n%s", want, view)
			}
		}
		for _, hide := range []string{"old tool output", "hidden reasoning", "line one", "old todo", "future todo"} {
			if strings.Contains(view, hide) {
				t.Fatalf("unexpected %q:\n%s", hide, view)
			}
		}
		if p.OutputText() != "line one\nline two\nline three" || len(p.Blocks()) != 2 {
			t.Fatal("preview changed the recorded data")
		}
		p.FinishToolCall("build", "", "missing package\nbuild log", true)
		p.SetTodos([]controlruntime.TodoItem{
			{Status: "completed", Content: "old todo"},
			{Status: "in_progress", Content: "build app"},
			{Status: "blocked", Content: "missing dependency"},
		}, "")
		if v := strings.Join(strings.Fields(ansi.Strip(p.Render(60))), " "); !strings.Contains(v, "失败 shell missing package") || strings.Contains(v, "go build") {
			t.Fatalf("stale tool status:\n%s", v)
		}
		small := ansi.Strip(p.RenderWithin(22, 4))
		if !strings.Contains(small, "1/3 ! missing") || len(strings.Split(small, "\n")) > 4 {
			t.Fatalf("lost blocker in compact viewport:\n%s", small)
		}
		for _, line := range strings.Split(small, "\n") {
			if ansi.StringWidth(line) > 22 {
				t.Fatalf("overflow: %q", line)
			}
		}
	})
	m.applyRuntimeToolEvent(controlruntime.Event{
		Type: controlruntime.EventToolStarted,
		Payload: controlruntime.ToolPayload{
			ToolName: "task_result", CallID: "next-page", Args: "2000",
			Input: []byte(`{"cursor":"page.example","limit":2000}`),
		},
	})
	m.Messages.UpdateProcessing(func(p *processing.ProcessingItem) {
		view := strings.Join(strings.Fields(ansi.Strip(p.Render(80))), " ")
		if !strings.Contains(view, "执行中 task_result 读取下一页") || strings.Contains(view, "2000") {
			t.Fatalf("missing report pagination summary:\n%s", view)
		}
	})
}

func TestLiveTodoProgressWithoutCurrentTask(t *testing.T) {
	m, err := NewModel(&activityTestRuntime{session: "one"})
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.Chinese)
	m.transitionTo(stateProcessing)
	items := []controlruntime.TodoItem{{Content: "first", Status: "pending"}, {Content: "second", Status: "pending"}}
	m.Messages.UpdateProcessing(func(p *processing.ProcessingItem) {
		for _, tc := range []struct {
			status string
			wants  []string
		}{
			{"pending", []string{"待办 0/2", "· first"}},
			{"completed", []string{"待办 ✓ 2/2"}},
		} {
			for i := range items {
				items[i].Status = tc.status
			}
			p.SetTodos(items, "")
			view := strings.Join(strings.Fields(ansi.Strip(p.Render(60))), " ")
			for _, want := range tc.wants {
				if !strings.Contains(view, want) {
					t.Fatalf("%s: missing %q in %q", tc.status, want, view)
				}
			}
		}
		p.SetTodos(nil, "")
		if view := ansi.Strip(p.Render(60)); strings.Contains(view, "待办") {
			t.Fatalf("cleared list still visible: %s", view)
		}
	})
}

func TestLiveTokenCountersFollowTurnUsage(t *testing.T) {
	m, err := NewModel(&activityTestRuntime{session: "one"})
	if err != nil {
		t.Fatal(err)
	}
	start := controlruntime.Event{Type: controlruntime.EventRunStarted}
	m.handleRuntimeEvent(start)
	m.setLanguage(i18n.Chinese)
	m.Messages.SetProcessingStatus("Thinking (8.5s)")
	check := func(width int, suffix string) {
		t.Helper()
		m.Messages.UpdateProcessing(func(p *processing.ProcessingItem) {
			header := ansi.Strip(p.RenderWithin(width, 1))
			if !strings.HasSuffix(header, suffix) || ansi.StringWidth(header) > width {
				t.Fatalf("header at %d columns = %q, want suffix %q", width, header, suffix)
			}
		})
	}
	check(80, "8.5s · 输出约 0 tok")
	usage := controlruntime.MetricsSnapshot{TurnCompletion: 60}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventMetricsUpdated, Payload: usage})
	check(36, "8.5s · 输出约 60 tok")
	usage.TurnInput, usage.TurnOutput, usage.TurnCompletion = 12400, 360, 71
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventMetricsUpdated, Payload: usage})
	check(36, "8.5s · 输出约 71 tok")
	usage.TurnCompletion++
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventMetricsUpdated, Payload: usage})
	check(36, "8.5s · 输出约 72 tok")
	check(24, "8.5s  ≈72")
	check(18, "8.5s")
	m.setLanguage(i18n.English)
	check(80, "8.5s · ~72 tok out")
	m.handleRuntimeEvent(start)
	check(80, "~0 tok out")
}

func TestShellSummaryOnlyInCompletedReplies(t *testing.T) {
	m, err := NewModel(&activityTestRuntime{session: "one"})
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.Chinese)
	m.Messages.SetSize(96, 40)
	m.transitionTo(stateProcessing)

	check := func(want, hidden string) {
		t.Helper()
		text := ansi.Strip(m.Messages.Render())
		if !strings.Contains(text, want) || strings.Contains(text, hidden) {
			t.Fatalf("want %q, hide %q:\n%s", want, hidden, text)
		}
	}
	var history []api.DisplayBlock
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		const args = `{"command":"echo first && echo second | cat"}`
		m.Messages.ProcessToolBlock(block.NewTool("shell", id, args))
		history = append(history, api.DisplayBlock{ToolName: "shell", CallID: id, Args: args, Content: "original result"})
		if id != "a" {
			m.Messages.FinishToolCall(id, "", "original result", false)
		}
	}
	check("echo first", "次调用")
	if text := ansi.Strip(m.Messages.Render()); strings.Count(text, "echo first") < 2 {
		t.Fatalf("live calls merged:\n%s", text)
	}
	check("执行中", "original result")
	m.Messages.FinishToolCall("a", "", "original result", false)
	check("已完成", "次调用")
	check("echo first", "original result")
	blocks := m.Messages.ProcessingBlocks()
	if len(blocks) != 7 || blocks[0].Content != "original result" || !blocks[0].Done {
		t.Fatal("original calls changed")
	}
	m.Messages.SetProcessing(false)
	m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Blocks: block.FilterFinalBlocks(blocks)})
	check("7 次调用", "echo first")
	restored := transcript.Restore([]controlruntime.DisplayMessage{{Role: "assistant", Content: "finished", Blocks: history}})
	m.Messages.ReplaceHistoryWindow(restored, 0, len(restored), len(restored), false, false)
	check("7 次调用", "original result")
	check("7 次调用", "Alt+S")
	m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModAlt})
	check("7 次调用", "echo first")
	check("finished", "original result")
}

func TestCancelledShellSummaryMatchesReopenedTurn(t *testing.T) {
	m, err := NewModel(&activityTestRuntime{session: "one"})
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.Chinese)
	m.Update(tea.WindowSizeMsg{Width: 118, Height: 42})
	m.transitionTo(stateProcessing)
	history := []api.DisplayBlock{
		{ToolName: "image_understand", CallID: "first", IsError: true, Content: "missing image"},
		{ToolName: "shell", CallID: "a", Content: "status: failed\nexit_code: 1"},
		{ToolName: "image_understand", CallID: "second", IsError: true, Content: "HTTP 402"},
		{ToolName: "shell", CallID: "b"},
		{ToolName: "shell", CallID: "c"},
		{ToolName: "shell", CallID: "d"},
	}
	for _, b := range history {
		if b.CallID == "b" || b.CallID == "d" {
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: "intermediate text"}})
		}
		p := controlruntime.ToolPayload{ToolName: b.ToolName, CallID: b.CallID}
		m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventToolStarted, Payload: p})
		p.Output, p.IsError = b.Content, b.IsError
		m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventToolCompleted, Payload: p})
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunCancelled})
	completed := ansi.Strip(m.Messages.Render())
	restoredMsgs := transcript.Restore([]controlruntime.DisplayMessage{{Role: "assistant", Blocks: history}})
	m.Messages.ReplaceHistoryWindow(restoredMsgs, 0, len(restoredMsgs), len(restoredMsgs), false, false)
	reopened := ansi.Strip(m.Messages.Render())
	for _, text := range []string{completed, reopened} {
		if !strings.Contains(text, "工具 · Shell 4 · 1 非零退出 · 2 失败") || strings.Contains(text, "HTTP 402") || strings.Contains(text, "missing image") || strings.Contains(text, "intermediate text") {
			t.Fatalf("inconsistent tool summary after cancellation:\n%s\nreopened:\n%s", completed, reopened)
		}
	}
}

func TestShellSummaryIgnoresDismissedPrompt(t *testing.T) {
	m, err := NewModel(&activityTestRuntime{session: "one"})
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.Chinese)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.transitionTo(stateProcessing)
	m.Messages.ProcessToolBlock(block.ContentBlock{ToolName: "shell", CallID: "first", Done: true})
	m.enqueueRuntimePrompt(runtimePrompt{approval: &controlruntime.ApprovalView{ID: "a", ToolName: "shell"}})
	m.resolveRuntimePrompt("a", true)
	m.Messages.ProcessToolBlock(block.ContentBlock{ToolName: "shell", CallID: "second", Done: true})
	m.handleDone(doneMsg{content: "finished"})
	if text := ansi.Strip(m.Messages.Render()); !strings.Contains(text, "Shell · 2 次调用") || strings.Count(text, "Shell ·") != 1 {
		t.Fatalf("dismissed approval split the final summary: %s", text)
	}
}

func TestShellSummarySeparatesPermissionExitAndToolError(t *testing.T) {
	m, err := NewModel(&activityTestRuntime{session: "one"})
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.Chinese)
	m.transitionTo(stateProcessing)
	calls := []controlruntime.ToolPayload{
		{CallID: "denied", IsError: true, Output: "denied by rule shell()", NonExecution: protocol.ToolNonExecution{Stage: "permission", Outcome: "blocked"}},
		{CallID: "pipe", Output: "status: failed\nexit_code: 141", Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{{Process: protocol.ProcessObservation{ExitCodeKnown: true, ExitCode: 141}}}}},
		{CallID: "error", IsError: true, Output: "unavailable"},
		{CallID: "ok", Output: "denied by rule shell()"},
	}
	var history []api.DisplayBlock
	for _, p := range calls {
		p.ToolName = "shell"
		m.applyRuntimeToolEvent(controlruntime.Event{Type: controlruntime.EventToolStarted, Payload: controlruntime.ToolPayload{ToolName: p.ToolName, CallID: p.CallID}})
		m.applyRuntimeToolEvent(controlruntime.Event{Type: controlruntime.EventToolCompleted, Payload: p})
		history = append(history, api.DisplayBlock{ToolName: p.ToolName, CallID: p.CallID, IsError: p.IsError, Content: p.Output})
	}
	live := block.FilterFinalBlocks(m.Messages.ProcessingBlocks())
	restored := transcript.Restore([]controlruntime.DisplayMessage{{Role: "assistant", Blocks: history}})[0].Blocks
	for _, group := range [][]block.ContentBlock{live, restored} {
		if len(group) != 4 || group[3].IsError {
			t.Fatal("lost a call or misclassified successful output")
		}
		m.Messages.SetProcessing(false)
		m.Messages.SetSize(100, 30)
		m.Messages.ReplaceHistoryWindow([]message.ChatMessage{{Role: "assistant", Blocks: group}}, 0, 1, 1, false, false)
		if view := ansi.Strip(m.Messages.Render()); !strings.Contains(view, "4 次调用 · 1 拒绝 · 1 非零退出 · 1 失败") {
			t.Fatal(view)
		}
	}
}

func TestLiveTodoStatusIgnoresMarkersInContent(t *testing.T) {
	m, err := NewModel(&activityTestRuntime{session: "one"})
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	items := []controlruntime.TodoItem{
		{Content: "first\n! sample blocker\n▸ sample task", Status: "completed"},
		{Content: "verify build", Status: "in_progress"},
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventTodosUpdated, Payload: items})
	// The view must keep the received snapshot if the producer reuses its slice.
	items[1].Status, items[1].Reason = "blocked", "real issue"
	m.Messages.UpdateProcessing(func(p *processing.ProcessingItem) {
		view := ansi.Strip(p.Render(72))
		if !strings.Contains(view, "1/2") || !strings.Contains(view, "▸ verify build") || strings.Contains(view, "sample") {
			t.Fatalf("task text changed the live status:\n%s", view)
		}
	})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventTodosUpdated, Payload: items})
	m.Messages.UpdateProcessing(func(p *processing.ProcessingItem) {
		view := ansi.Strip(p.Render(72))
		if !strings.Contains(view, "1/2") || !strings.Contains(view, "! verify build（real issue）") || strings.Contains(view, "sample") {
			t.Fatalf("a real blocker was lost:\n%s", view)
		}
	})
}

type reasoningActivityTestRuntime struct {
	activityTestRuntime
	turnReasoning string
	callReasoning string
}

func (r *reasoningActivityTestRuntime) SessionActivityReader() api.SessionActivityReader { return r }

func (r *reasoningActivityTestRuntime) SessionTurnText(_ string, t api.SessionTurn) (api.TurnText, error) {
	return api.TurnText{Prompt: t.Prompt + " question", Answer: t.Prompt + " answer", Reasoning: r.turnReasoning}, nil
}

func (r *reasoningActivityTestRuntime) SessionCallDetail(string, api.SessionCall) (api.CallDetail, error) {
	return api.CallDetail{
		DisplayBlock: api.DisplayBlock{Args: `{"path":"main.go"}`, Content: "hello from tool"},
		Reasoning:    r.callReasoning,
	}, nil
}

func TestSessionActivityShowsReasoningBelowAnswerAndToolOutput(t *testing.T) {
	rt := &reasoningActivityTestRuntime{
		activityTestRuntime: activityTestRuntime{session: "one"},
		turnReasoning:       "final reply reasoning",
		callReasoning:       "pre-tool call reasoning",
	}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.Chinese)
	m.Update(tea.WindowSizeMsg{Width: 90, Height: 30})

	_, load := m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModAlt})
	m.Update(load())
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	_, load = m.Update(enter)
	m.Update(load())

	overview := ansi.Strip(m.View().Content)
	if n := m.panel.Activity.Overview.Len(); n != 3 {
		t.Fatalf("expected question, answer, and reasoning items, got %d", n)
	}
	if !strings.Contains(overview, "已回复 · 含思考") {
		t.Fatalf("overview header did not indicate reasoning:\n%s", overview)
	}
	qIdx := strings.Index(overview, "second question")
	aIdx := strings.Index(overview, "second answer")
	rIdx := strings.Index(overview, "final reply reasoning")
	if qIdx < 0 || aIdx <= qIdx || rIdx <= aIdx {
		t.Fatalf("expected order question -> answer -> reasoning:\n%s", overview)
	}

	m.Update(tea.KeyPressMsg{Code: 'p'})
	_, load = m.Update(enter)
	m.Update(load())

	detail := ansi.Strip(m.View().Content)
	if !strings.Contains(detail, "第 2 轮 / read · 含思考") {
		t.Fatalf("call detail header did not indicate reasoning:\n%s", detail)
	}
	argsIdx := strings.Index(detail, "main.go")
	outIdx := strings.Index(detail, "hello from tool")
	callReasonIdx := strings.Index(detail, "pre-tool call reasoning")
	if argsIdx < 0 || outIdx <= argsIdx || callReasonIdx <= outIdx {
		t.Fatalf("expected order args -> output -> reasoning:\n%s", detail)
	}
	if strings.Contains(m.panel.Content, "pre-tool call reasoning") {
		t.Fatalf("clipboard content should keep only args and output, got: %q", m.panel.Content)
	}
}

func TestSessionActivityWheelScrollsThreeLinesAndShowsScrollDirection(t *testing.T) {
	rt := &reasoningActivityTestRuntime{
		activityTestRuntime: activityTestRuntime{session: "one"},
		turnReasoning:       strings.Repeat("思考行\n", 40) + "BOTTOM_LINE",
	}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.Chinese)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 18})

	_, load := m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModAlt})
	m.Update(load())
	_, load = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(load())

	topView := ansi.Strip(m.View().Content)
	if !strings.Contains(topView, "↑↓ 滚动 ↓") {
		t.Fatalf("expected downward scroll indicator at top:\n%s", topView)
	}
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if got := m.panel.Activity.Overview.ScrollY(); got != 3 {
		t.Fatalf("wheel down scrolled %d lines, want 3", got)
	}
	midView := ansi.Strip(m.View().Content)
	if !strings.Contains(midView, "↑↓ 滚动 ↕") {
		t.Fatalf("expected bidirectional scroll indicator mid-page:\n%s", midView)
	}
}
