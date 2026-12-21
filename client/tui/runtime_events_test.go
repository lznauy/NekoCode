package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components/message"
	"nekocode/client/tui/components/processing"
	"nekocode/internal/i18n"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func TestCompactionStaysInsideStatusFrameWithoutDuplicateResponse(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.English)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	e := controlruntime.CompactionPayload{ID: "compact", Status: "started", Trigger: "manual", BeforeMessages: 1415, BeforeTokens: 295525}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventCompaction, Payload: e})
	e.Status, e.Delta = "delta", "streamed summary content"
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventCompaction, Payload: e})
	items := m.Messages.Items()
	if len(items) != 1 {
		t.Fatalf("compaction escaped status frame: %d items", len(items))
	}
	if _, ok := items[0].(*processing.ProcessingItem); !ok {
		t.Fatalf("expected processing frame, got %T", items[0])
	}
	view := ansi.Strip(items[0].Render(100))
	if !strings.Contains(view, "streamed summary content") || !strings.Contains(view, "│") {
		t.Fatalf("missing framed stream: %s", view)
	}
	e.Status, e.Summary, e.Delta, e.AfterMessages, e.AfterTokens = "completed", "final summary content", "", 36, 17553
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventCompaction, Payload: e})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSystemMessage, Payload: controlruntime.MessagePayload{Content: "Compacted: 1415 messages, ~295525 → ~17553 tokens"}})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone})
	items = m.Messages.Items()
	if len(items) != 1 {
		t.Fatalf("duplicate completion output: %d items", len(items))
	}
	view = ansi.Strip(items[0].Render(100))
	t.Logf("settled compaction entry:\n%s", view)
	if !strings.Contains(view, "Compacted") || strings.Contains(view, "│") || strings.Contains(view, "final summary content") {
		t.Fatalf("expected flat settled entry: %s", view)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone})
	if len(m.Messages.Items()) != 1 {
		t.Fatal("next run lost compaction history")
	}
}

func TestCompactionNoopStillShowsCommandFeedback(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSystemMessage, Payload: controlruntime.MessagePayload{Content: "Conversation too short, nothing to compact."}})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone})
	items := m.Messages.Items()
	if len(items) != 1 || !strings.Contains(ansi.Strip(items[0].Render(100)), "nothing to compact") {
		t.Fatalf("lost no-op command feedback: %+v", items)
	}
}

func TestQuestionCustomAnswerAcceptsPasteAndMultiRuneText(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	var reply controlruntime.QuestionReply
	m.QuestionBar.SetRequest(&controlruntime.QuestionRequest{Questions: []controlruntime.QuestionItem{{
		Question: "q", Options: []controlruntime.QuestionOption{{Label: "option"}}, Custom: true,
	}}}, func(got controlruntime.QuestionReply) { reply = got })
	m.QuestionBar.Move(1)
	m.state = stateQuestioning

	m.Update(tea.PasteMsg{Content: "粘贴\r\n内容"})
	m.handleQuestionKey(tea.KeyPressMsg(tea.Key{Code: 'e', Text: "enter"}))
	m.handleQuestionKey(tea.KeyPressMsg(tea.Key{Code: '补', Text: "补充"}))
	m.QuestionBar.Submit()

	if len(reply.Answers) != 1 || len(reply.Answers[0]) != 1 || reply.Answers[0][0] != "粘贴 内容enter补充" {
		t.Fatalf("custom answer = %#v", reply.Answers)
	}
	if m.Input.HasContent() {
		t.Fatalf("question paste leaked into main input: %q", m.Input.Value())
	}
}

func TestAutoCompactionCancellationStaysInFrame(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.English)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	e := controlruntime.CompactionPayload{ID: "auto", Status: "delta", Trigger: "auto", Delta: "partial summary"}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventCompaction, Payload: e})
	if !strings.Contains(ansi.Strip(m.Messages.Items()[0].Render(100)), "Compacting context...") {
		t.Fatal("automatic compaction missing active status")
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunCancelled})
	view := ansi.Strip(m.Messages.Items()[0].Render(100))
	if !strings.Contains(view, "partial summary") || !strings.Contains(view, "Compaction interrupted") || strings.Contains(view, "│") {
		t.Fatalf("cancelled summary lost: %s", view)
	}
}

type commandFakeBot struct {
	tickFakeBot
	commands []string
	switches []string
	menus    map[string]controlruntime.CommandMenu
}

func (b *commandFakeBot) SwitchModel(name string) (controlruntime.ModelSelection, error) {
	b.switches = append(b.switches, name)
	return controlruntime.ModelSelection{Provider: "test", Model: name}, nil
}

type statusFakeBot struct {
	tickFakeBot
	selection controlruntime.ModelSelection
}

func (b *statusFakeBot) CurrentModel() controlruntime.ModelSelection { return b.selection }

func TestSystemEventRefreshesInputModelFooter(t *testing.T) {
	bot := &statusFakeBot{selection: controlruntime.ModelSelection{Provider: "openai", Model: "old", ReasoningEffort: "low"}}
	m, err := newChineseTestModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	bot.selection.Model = "new"
	bot.selection.ReasoningEffort = "high"
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSystemMessage})
	footer := ansi.Strip(m.Input.View())
	if !strings.Contains(footer, "openai/new") || (!strings.Contains(footer, "推理：高") && !strings.Contains(footer, "推:高")) || strings.Contains(footer, "openai/old") || strings.Contains(footer, "推理：低") {
		t.Fatalf("model footer was not refreshed:\n%s", footer)
	}
}

func TestRunDoneAttachesCallUsageToAssistantTurn(t *testing.T) {
	bot := &statusFakeBot{}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventMetricsUpdated, Payload: controlruntime.MetricsSnapshot{
		Duration: "2.1s", TurnTotal: 22_597, TurnInput: 21_865, TurnCached: 21_200,
		TurnNew: 665, TurnOutput: 732, TurnReasoning: 283, TurnCacheReported: true,
	}})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone, Payload: controlruntime.RunResult{Output: "Done"}})

	items := m.Messages.Items()
	assistant, ok := items[len(items)-1].(*message.AssistantMessageItem)
	if !ok {
		t.Fatalf("last item = %T, want assistant message", items[len(items)-1])
	}
	clean := ansi.Strip(assistant.Render(180))
	for _, want := range []string{"↳ 2.1s", "总计 22.6k tok", "输入 21.9k", "缓存 21.2k", "未缓存 665", "输出 732", "推理 283", "本次命中 96.96%"} {
		if !strings.Contains(clean, want) {
			t.Fatalf("assistant turn telemetry missing %q:\n%s", want, clean)
		}
	}
}

func TestRunFailureKeepsUsageAsStandaloneMetaLine(t *testing.T) {
	bot := &statusFakeBot{}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventMetricsUpdated, Payload: controlruntime.MetricsSnapshot{
		TurnInput: 1000, TurnOutput: 12,
	}})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunFailed, Payload: controlruntime.RunResult{Error: "provider failed"}})

	items := m.Messages.Items()
	telemetry, ok := items[len(items)-1].(*message.TelemetryMessageItem)
	if !ok {
		t.Fatalf("last item = %T, want telemetry message", items[len(items)-1])
	}
	clean := ansi.Strip(telemetry.Render(140))
	if !strings.Contains(clean, "输入 1.0k") || !strings.Contains(clean, "缓存 —") || !strings.Contains(clean, "输出 12") {
		t.Fatalf("failure telemetry missing usage:\n%s", clean)
	}
}

func (b *commandFakeBot) CommandMenuIfCurrent(ctx context.Context, _ string, input string) (controlruntime.CommandMenu, bool) {
	return b.CommandMenu(ctx, input)
}

func (b *commandFakeBot) CommandMenu(_ context.Context, input string) (controlruntime.CommandMenu, bool) {
	if input == "/" {
		items := make([]controlruntime.CommandMenuItem, 0, len(b.commands))
		for _, value := range b.commands {
			items = append(items, controlruntime.CommandMenuItem{Value: value, Label: value})
		}
		return controlruntime.CommandMenu{Title: "Commands", Items: items}, len(items) > 0
	}
	menu, ok := b.menus[input]
	return menu, ok
}

func TestJevPreviewRoutesByCallIDAndSurvivesCompletion(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	send := func(kind controlruntime.EventType, id, sub, preview, output string, decision protocol.ToolDecision) {
		m.handleRuntimeEvent(controlruntime.Event{Type: kind, Payload: controlruntime.ToolPayload{CallID: id, ToolName: "shell", SubAgentID: sub, Preview: preview, Output: output, Decision: decision}})
	}
	send(controlruntime.EventToolStarted, "first", "", "", "", "")
	send(controlruntime.EventToolStarted, "first", "child", "", "", "")
	send(controlruntime.EventToolPreview, "first", "child", "make all", "", protocol.ToolDecisionJevSafe)
	items := m.Messages.Items()
	p := items[0].(*processing.ProcessingItem)
	blocks := p.Blocks()
	if blocks[0].JevNote != "" || !strings.Contains(blocks[1].JevNote, "Jev") {
		t.Fatalf("preview routed to wrong call: %+v", blocks)
	}
	if view := ansi.Strip(p.Render(100)); !strings.Contains(view, "Jev 判定安全") {
		t.Fatalf("live verdict missing: %s", view)
	}
	send(controlruntime.EventToolCompleted, "first", "child", "", "second result", "")
	send(controlruntime.EventToolCompleted, "first", "", "", "first result", "")
	blocks = p.Blocks()
	if blocks[0].Content != "first result" || blocks[1].Content != "second result" || blocks[1].JevNote == "" {
		t.Fatalf("completion lost identity/verdict: %+v", blocks)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone})
	var view strings.Builder
	for _, item := range m.Messages.Items() {
		view.WriteString(ansi.Strip(item.Render(100)))
	}
	if !strings.Contains(view.String(), "Jev 判定安全") || !strings.Contains(view.String(), "second result") {
		t.Fatalf("settled verdict missing: %s", view.String())
	}
}

func TestChildToolPreviewAndBlockedResultReachConversation(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	send := func(kind controlruntime.EventType, payload controlruntime.ToolPayload) {
		m.handleRuntimeEvent(controlruntime.Event{Type: kind, Payload: payload})
	}
	send(controlruntime.EventToolStarted, controlruntime.ToolPayload{CallID: "call", ToolName: "edit", Preview: "parent preview"})
	child := controlruntime.ToolPayload{CallID: "call", ToolName: "edit", SubAgentID: "child", SubAgentColor: 3, Preview: "child preview"}
	send(controlruntime.EventToolStarted, child)
	blocks := m.Messages.ProcessingBlocks()
	if len(blocks) != 2 || blocks[1].Content != child.Preview {
		t.Errorf("tool previews = %+v", blocks)
	}
	child.CallID, child.Output = "blocked", "This task is read-only."
	send(controlruntime.EventToolBlocked, child)
	blocks = m.Messages.ProcessingBlocks()
	if len(blocks) != 3 || blocks[0].Done || !blocks[2].Done || !blocks[2].IsError ||
		blocks[2].SubID != child.SubAgentID || blocks[2].SubColor != child.SubAgentColor || blocks[2].Content != child.Output {
		t.Fatalf("child tool denial = %+v", blocks)
	}
}

func TestReadFailureStaysVisibleAfterRunDone(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	read := controlruntime.ToolPayload{CallID: "read", ToolName: "read"}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventToolStarted, Payload: read})
	read.IsError, read.Output = true, "Example file was not found."
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventToolCompleted, Payload: read})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone, Payload: controlruntime.RunResult{Output: "Finished"}})
	for _, item := range m.Messages.Items() {
		rendered := ansi.Strip(item.Render(100))
		if strings.Contains(rendered, "1 失败") || strings.Contains(rendered, "1 failed") {
			if strings.Contains(rendered, read.Output) {
				t.Fatalf("routine read failure should fold into tool summary, got:\n%s", rendered)
			}
			return
		}
	}
	t.Fatal("the read failure summary disappeared when the run finished")
}

func TestChildToolDoesNotSplitParentStream(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	text := func(delta string) {
		m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: delta}})
	}
	text("Hello ")
	child := controlruntime.ToolPayload{CallID: "read", ToolName: "read", SubAgentID: "child"}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventToolStarted, Payload: child})
	text("world")
	if got := m.Messages.AccumulatedText(); got != "Hello world" {
		t.Fatalf("parent stream after child activity = %q", got)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventAssistantReset})
	text("replacement")
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunCancelled})
	var view strings.Builder
	for _, item := range m.Messages.Items() {
		view.WriteString(ansi.Strip(item.Render(100)))
	}
	if !strings.Contains(view.String(), "replacement") || strings.Contains(view.String(), "Hello") {
		t.Fatalf("settled retry = %s", view.String())
	}
}

func TestInterruptedRunPreservesPartialAnswer(t *testing.T) {
	for _, terminal := range []controlruntime.EventType{controlruntime.EventRunFailed, controlruntime.EventRunCancelled} {
		t.Run(string(terminal), func(t *testing.T) {
			m, err := NewModel(&statusFakeBot{})
			if err != nil {
				t.Fatal(err)
			}
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: "partial answer must stay visible"}})
			m.handleRuntimeEvent(controlruntime.Event{Type: terminal, Payload: controlruntime.RunResult{Error: "connection interrupted"}})
			var rendered strings.Builder
			for _, item := range m.Messages.Items() {
				rendered.WriteString(ansi.Strip(item.Render(120)))
			}
			if !strings.Contains(rendered.String(), "partial answer must stay visible") {
				t.Fatal("terminal event discarded streamed partial answer")
			}
			if !strings.Contains(rendered.String(), "connection interrupted") || strings.Contains(rendered.String(), "Error:") != (terminal == controlruntime.EventRunFailed) {
				t.Fatalf("wrong terminal notice: %s", rendered.String())
			}
		})
	}
}

func TestCompletedTurnsStayBounded(t *testing.T) {
	for _, paged := range []bool{false, true} {
		m, err := NewModel(&statusFakeBot{})
		if err != nil {
			t.Fatal(err)
		}
		m.history.Paging = paged
		for i := 0; i < 40; i++ {
			m.handleDone(doneMsg{content: strings.Repeat("x", 40000)})
		}
		if m.history.PendingCount() > 32 {
			t.Fatalf("unbounded temporary turns: %d", m.history.PendingCount())
		}
		bytes := m.history.PendingBytes()
		if bytes > 2<<20 {
			t.Fatalf("temporary history exceeds byte budget: %d", bytes)
		}
		if !paged && m.history.PendingCount() != 0 {
			t.Fatal("unpaged runtime retained temporary turns")
		}
	}
}

func TestTerminalRunShowsIncompleteEvidence(t *testing.T) {
	for _, typ := range []controlruntime.EventType{controlruntime.EventRunDone, controlruntime.EventRunCancelled, controlruntime.EventRunFailed} {
		t.Run(string(typ), func(t *testing.T) {
			m, err := NewModel(&statusFakeBot{})
			if err != nil {
				t.Fatal(err)
			}
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
			m.handleRuntimeEvent(controlruntime.Event{Type: typ, Payload: controlruntime.RunResult{EvidenceIncomplete: true}})
			for _, item := range m.Messages.Items() {
				if strings.Contains(ansi.Strip(item.Render(120)), "部分操作无法核验") {
					return
				}
			}
			t.Fatal("evidence warning missing")
		})
	}
}

func TestSteeringKeepsCompletedToolInProcessingFrame(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	tool := controlruntime.ToolPayload{CallID: "1", ToolName: "edit", Output: "saved"}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventToolStarted, Payload: tool})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventToolCompleted, Payload: tool})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: "interrupted draft"}})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Steering: true, Content: "check again"}})
	blocks := m.Messages.ProcessingBlocks()
	if len(blocks) != 1 || !blocks[0].Done || blocks[0].Content != tool.Output {
		t.Fatalf("tool result after steering: %+v", blocks)
	}
	m.Messages.UpdateProcessing(func(item *processing.ProcessingItem) {
		if text := item.OutputText(); text != "" {
			t.Errorf("interrupted draft still visible: %q", text)
		}
	})
}

type labelledRoleRuntime struct {
	statusFakeBot
	id, display string
}

func (r *labelledRoleRuntime) CurrentAssistantRole() (string, string) { return r.id, r.display }

func TestLiveTerminalReplyShowsItsRole(t *testing.T) {
	for _, role := range []struct{ id, display, want string }{
		{"builtin/default", "", "Default"},
		{"user/debugger", "调试助手", "调试助手"},
	} {
		for _, terminal := range []controlruntime.EventType{controlruntime.EventRunDone, controlruntime.EventRunCancelled, controlruntime.EventRunFailed} {
			t.Run(role.id+"/"+string(terminal), func(t *testing.T) {
				m, err := NewModel(&labelledRoleRuntime{id: role.id, display: role.display})
				if err != nil {
					t.Fatal(err)
				}
				m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
				m.handleRuntimeEvent(controlruntime.Event{Type: terminal, Payload: controlruntime.RunResult{Output: "visible reply"}})
				for _, item := range m.Messages.Items() {
					lines := strings.Split(ansi.Strip(item.Render(80)), "\n")
					if strings.Contains(strings.Join(lines, "\n"), "visible reply") {
						if !strings.Contains(lines[0], role.want) {
							t.Fatalf("reply heading = %q, want %q", lines[0], role.want)
						}
						return
					}
				}
				t.Fatal("missing reply")
			})
		}
	}
}

type panickingMouse struct{ tea.MouseMsg }

func (panickingMouse) Mouse() tea.Mouse { panic("mouse handler failed") }

func TestUpdateRecoversWithLiveModel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	next, cmd := m.Update(panickingMouse{})
	if next != m || cmd != nil {
		t.Fatalf("recovered next model = %T, cmd present = %t", next, cmd != nil)
	}
	next.Update(tea.WindowSizeMsg{Width: 94, Height: 31})
	if !m.Ready || m.Width != 94 || m.Height != 31 {
		t.Fatal("recovered model stopped handling updates")
	}
}

type tickFakeBot struct {
	mu        sync.Mutex
	submitted []string
}

func (b *tickFakeBot) StartRun(_ context.Context, input controlruntime.Input) (controlruntime.RunID, error) {
	b.mu.Lock()
	b.submitted = append(b.submitted, input.Text)
	b.mu.Unlock()
	return "", nil
}

func (b *tickFakeBot) StartRunIfCurrent(ctx context.Context, session string, input controlruntime.Input) (controlruntime.RunID, error) {
	if session != b.CurrentSessionID() {
		return "", fmt.Errorf("queued session changed")
	}
	return b.StartRun(ctx, input)
}

func (*tickFakeBot) SteerRunIfCurrent(context.Context, string, controlruntime.Input) error {
	return nil
}

func (*tickFakeBot) ExecuteLocalCommandIfCurrent(context.Context, string, string) (string, controlruntime.LocalCommandResult, error) {
	return "", controlruntime.LocalCommandNotCommand, nil
}

func (*tickFakeBot) ExecuteInteractiveCommandIfCurrent(context.Context, string, string) (string, controlruntime.LocalCommandResult, error) {
	return "", controlruntime.LocalCommandNotCommand, nil
}

func (*tickFakeBot) CancelRun(context.Context, controlruntime.RunID) error { return nil }
func (*tickFakeBot) DecideApproval(context.Context, string, controlruntime.ApprovalDecision) error {
	return nil
}

func (*tickFakeBot) AnswerQuestion(context.Context, string, controlruntime.QuestionReply) error {
	return nil
}

func (*tickFakeBot) Events(context.Context, controlruntime.EventFilter) (<-chan controlruntime.Event, error) {
	return make(chan controlruntime.Event), nil
}

func (*tickFakeBot) IsSlashCommand(input string) bool { return protocol.IsSlashCommandInput(input) }

func (*tickFakeBot) CommandMenu(context.Context, string) (controlruntime.CommandMenu, bool) {
	return controlruntime.CommandMenu{}, false
}

func (*tickFakeBot) CommandMenuIfCurrent(context.Context, string, string) (controlruntime.CommandMenu, bool) {
	return controlruntime.CommandMenu{}, false
}

func (*tickFakeBot) Close() error { return nil }
func (*tickFakeBot) CurrentModel() controlruntime.ModelSelection {
	return controlruntime.ModelSelection{Provider: "test", Model: "test"}
}

func (*tickFakeBot) PermissionMode() string { return "manual" }
func (*tickFakeBot) ContextSnapshot() controlruntime.ContextSnapshot {
	return controlruntime.ContextSnapshot{}
}

func (*tickFakeBot) WorkspaceChanges() controlruntime.WorkspaceChanges {
	return controlruntime.WorkspaceChanges{}
}

func (*tickFakeBot) SwitchModel(string) (controlruntime.ModelSelection, error) {
	return controlruntime.ModelSelection{}, nil
}

func (*tickFakeBot) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	return controlruntime.SessionHistoryWindow{Before: 1}, nil
}

func (*tickFakeBot) CurrentSessionID() string                   { return "" }
func (*tickFakeBot) ResumeSession(string) error                 { return nil }
func (*tickFakeBot) ListSessions() []controlruntime.SessionMeta { return nil }
func (*tickFakeBot) NewSession() (controlruntime.SessionMeta, error) {
	return controlruntime.SessionMeta{}, nil
}

func (*tickFakeBot) DeleteSession(string) error { return nil }

func (b *tickFakeBot) submittedInputs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.submitted...)
}

type blockingMetricsBot struct {
	tickFakeBot
	metricsCalled chan struct{}
}

func (b *blockingMetricsBot) Metrics() controlruntime.MetricsSnapshot {
	close(b.metricsCalled)
	select {}
}

func TestCompactProcessingTickUpdatesView(t *testing.T) {
	bot := &tickFakeBot{}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.setLanguage(i18n.English)
	model, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = model.(*Model)

	cmd := m.startChat("/COMPACT", nil)
	if cmd == nil {
		t.Fatal("startChat should tick while compacting")
	}
	if got := bot.submittedInputs(); len(got) != 1 || got[0] != "/COMPACT" {
		t.Fatalf("submitted inputs = %#v, want /compact", got)
	}

	before := fmt.Sprint(m.View())
	if !strings.Contains(ansi.Strip(before), "Compacting context...") {
		t.Fatalf("compact view missing status: %q", before)
	}

	model, _ = m.Update(spinner.TickMsg{})
	m = model.(*Model)
	afterOne := fmt.Sprint(m.View())
	model, _ = m.Update(spinner.TickMsg{})
	m = model.(*Model)
	afterTwo := fmt.Sprint(m.View())

	if before == afterOne {
		t.Fatalf("first processing tick did not change view")
	}
	if afterOne == afterTwo {
		t.Fatalf("second processing tick did not change view")
	}
}

func TestCompactProcessingTickDoesNotReadMetrics(t *testing.T) {
	bot := &blockingMetricsBot{metricsCalled: make(chan struct{})}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	model, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = model.(*Model)

	m.transitionTo(stateProcessing)
	m.setPhase(phaseCompacting)

	done := make(chan struct{})
	go func() {
		_ = m.handleSpinnerTick(spinner.TickMsg{})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("compact processing tick blocked")
	}

	select {
	case <-bot.metricsCalled:
		t.Fatal("compact processing tick should not call runtime metrics")
	default:
	}
}

type cancelKeyBot struct {
	statusFakeBot
	requests int
}

func (b *cancelKeyBot) CancelRun(context.Context, controlruntime.RunID) error {
	b.requests++
	return nil
}

func TestEscapeCancellationNotice(t *testing.T) {
	b := &cancelKeyBot{}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.English)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.routeKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunCancelled, Payload: controlruntime.RunResult{Error: "cancelled"}})
	var rendered strings.Builder
	for _, item := range m.Messages.Items() {
		rendered.WriteString(ansi.Strip(item.Render(200)))
	}
	got := rendered.String()
	if b.requests != 1 || !strings.Contains(got, "received Esc") || strings.Contains(got, "Error:") {
		t.Fatalf("cancel=%d view=%s", b.requests, got)
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	if m.escapeRequested {
		t.Fatal("stale Esc from previous run")
	}
}
