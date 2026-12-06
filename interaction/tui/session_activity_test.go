package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/interaction/tui/components/block"
	"nekocode/interaction/tui/components/processing"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/api"
	"nekocode/util/i18n"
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
func (r *activityTestRuntime) SessionCallDetail(string, api.SessionCall) (api.DisplayBlock, error) {
	return api.DisplayBlock{Args: `{"path":"main.go"}`, Content: "hello from tool"}, nil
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
	if n := m.panel.activity.overview.Len(); n != 2 {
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

func TestActivityTurnColumns(t *testing.T) {
	for _, language := range []i18n.Language{i18n.Chinese, i18n.English} {
		for _, width := range []int{36, 88} {
			turns := make([]api.SessionTurn, 100)
			for i := range turns {
				turns[i].Prompt = "Git\t检查  当前改动 " + strings.Repeat("模块", 30)
			}
			m := &Model{language: language, panel: &commandPanel{title: language.Text("主 Agent 执行记录", "Main agent history"), activity: &activityBrowser{turns: turns}}}
			for _, selection := range []int{8, 9, 99} {
				m.panel.activity.turn = selection
				view := ansi.Strip(m.activityTurnListPanel(width, 16))
				col, labelCenter, selected, visible := -1, 0, 0, 0
				for _, line := range strings.Split(view, "\n") {
					if ansi.StringWidth(line) > width {
						t.Fatalf("row exceeds %d cells: %q", width, line)
					}
					if left, _, ok := strings.Cut(line, language.Text("提问", "Question")); ok {
						col = ansi.StringWidth(left)
						label := language.Text("轮次", "Turn")
						before, _, found := strings.Cut(left, label)
						if !found {
							t.Fatalf("missing turn column: %q", line)
						}
						labelCenter = 2*ansi.StringWidth(before) + ansi.StringWidth(label)
					}
					if left, _, ok := strings.Cut(line, "Git 检查 当前改动"); ok {
						if ansi.StringWidth(left) != col {
							t.Fatalf("question column misaligned:\n%s", view)
						}
						digits := strings.Trim(left, "│ ›")
						beforeNumber, _, found := strings.Cut(left, digits)
						if !found || digits == "" {
							t.Fatalf("missing turn number: %q", line)
						}
						numberCenter := 2*ansi.StringWidth(beforeNumber) + len(digits)
						if delta := numberCenter - labelCenter; delta < -1 || delta > 1 {
							t.Fatalf("turn number %q is off center: %q", digits, line)
						}
						visible++
						if strings.Contains(left, "›") {
							selected++
						}
						if width == 36 && !strings.Contains(line, "…") {
							t.Fatalf("missing truncation: %q", line)
						}
					}
				}
				if selected != 1 || visible < 2 {
					t.Fatalf("selected=%d rows=%d:\n%s", selected, visible, view)
				}
			}
		}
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
		p.SetTodos("Tasks 1/3\n✓ old todo\n▸ build app\n· future todo")
		p.SetStreamText("line one\nline two\nline three", "hidden reasoning")
		view := strings.Join(strings.Fields(ansi.Strip(p.Render(60))), " ")
		for _, want := range []string{"执行中", "12.3s", "已完成 read", "执行中 shell go build", "待办 1/3 ▸ build app", "line two", "line three"} {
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
		p.SetTodos("Tasks 1/3\n▸ build app\n! missing dependency")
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
		for _, tc := range []struct{ status, want string }{
			{"pending", "待办 0/2 · first"},
			{"completed", "待办 ✓ 2/2"},
		} {
			for i := range items {
				items[i].Status = tc.status
			}
			p.SetTodos(todoItemsText(items))
			view := strings.Join(strings.Fields(ansi.Strip(p.Render(60))), " ")
			if !strings.Contains(view, tc.want) {
				t.Fatalf("%s: missing %q in %q", tc.status, tc.want, view)
			}
		}
		p.SetTodos(todoItemsText(nil))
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
