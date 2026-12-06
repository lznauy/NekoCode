package tui

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"nekocode/interaction/tui/components/message"
	"nekocode/interaction/tui/components/processing"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/util/attachment"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestCompactionStaysInsideStatusFrameWithoutDuplicateResponse(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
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

type sessionDeleteFakeBot struct {
	commandFakeBot
	deleted   []string
	deleteErr error
}

func (b *sessionDeleteFakeBot) DeleteSession(id string) error {
	b.deleted = append(b.deleted, id)
	return b.deleteErr
}

type committedSessionDeleteError struct{ error }

func (committedSessionDeleteError) MutationCommitted() bool { return true }

type imageCommandFakeBot struct {
	commandFakeBot
	inputs  []controlruntime.Input
	steered []controlruntime.Input
}

func (b *imageCommandFakeBot) StartRun(_ context.Context, input controlruntime.Input) (controlruntime.RunID, error) {
	b.inputs = append(b.inputs, input)
	return "", nil
}

func (b *imageCommandFakeBot) SteerRun(_ context.Context, _ controlruntime.RunID, input controlruntime.Input) error {
	b.steered = append(b.steered, input)
	return nil
}

type slashInputBot struct{ imageCommandFakeBot }

func (*slashInputBot) IsSlashCommand(input string) bool { return strings.EqualFold(input, "/model") }

func TestSlashTextUsesNormalIdleAndBusySubmission(t *testing.T) {
	for _, state := range []chatState{stateReady, stateProcessing} {
		for _, input := range []string{"/tmp", "/tmp/example.go 查看", "/未注册", "/se"} {
			bot := &slashInputBot{}
			bot.commands = []string{"/sessions"}
			m, err := NewModel(bot)
			if err != nil {
				t.Fatal(err)
			}
			m.transitionTo(state)
			m.Input.SetValue(input)
			m.refreshSuggestions()
			if input == "/se" {
				if !m.Suggestions.Visible() {
					t.Fatal("expected /sessions completion")
				}
				m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc}))
				if m.Suggestions.Visible() || m.Input.Value() != input {
					t.Fatal("Escape should dismiss suggestions and preserve the draft")
				}
			}
			m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
			got := bot.submittedInputs()
			if state == stateProcessing {
				for _, message := range bot.steered {
					got = append(got, message.Text)
				}
			}
			if len(got) != 1 || got[0] != input || m.panel != nil || m.runPanel != nil {
				t.Fatalf("state %v input %q: submitted %+v, panel %v", state, input, got, m.panel)
			}
		}
	}
}

func TestEnterCompletesPartialSlashAndOpensAvailableMenu(t *testing.T) {
	for _, state := range []chatState{stateReady, stateProcessing} {
		for _, tc := range []struct {
			input, command string
			wantMenu       bool
		}{
			{"/se", "/sessions", true},
			{"/com", "/compact", false},
		} {
			bot := &slashInputBot{}
			bot.commands = []string{"/sessions", "/compact"}
			bot.menus = map[string]controlruntime.CommandMenu{"/sessions": {Title: "Sessions", Items: []controlruntime.CommandMenuItem{{Value: "/sessions example", Label: "Example"}}}}
			m, err := NewModel(bot)
			if err != nil {
				t.Fatal(err)
			}
			m.transitionTo(state)
			m.Input.SetValue(tc.input)
			m.refreshSuggestions()
			m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
			if m.Input.Value() != tc.command || m.Suggestions.Visible() != tc.wantMenu || m.Suggestions.IsMenu() != tc.wantMenu || len(bot.submittedInputs())+len(bot.steered) != 0 {
				t.Fatalf("state %v after Enter on %s: draft %q, menu %v", state, tc.input, m.Input.Value(), m.Suggestions.IsMenu())
			}
			if tc.wantMenu && m.sessionMenu != tc.command {
				t.Fatalf("opened %q, want %q", m.sessionMenu, tc.command)
			}
		}
	}
}

type localMenuFakeBot struct{ localFakeBot }

func (*localMenuFakeBot) CommandMenu(_ context.Context, input string) (controlruntime.CommandMenu, bool) {
	if input != "/local" {
		return controlruntime.CommandMenu{}, false
	}
	return controlruntime.CommandMenu{Items: []controlruntime.CommandMenuItem{{
		Value: "/local detail", Label: "detail", Submit: true,
	}}}, true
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

func TestEnterCompletesSelectedCommandBeforeSubmitting(t *testing.T) {
	bot := &commandFakeBot{commands: []string{"/plan", "/status"}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}

	m.Input.SetValue("/")
	m.refreshSuggestions()
	if !m.Suggestions.Visible() {
		t.Fatal("command suggestions should be visible")
	}

	cmd := m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))

	if got := bot.submittedInputs(); len(got) != 0 {
		t.Fatalf("submitted inputs = %#v, want no submission while accepting a suggestion", got)
	}
	if cmd != nil {
		t.Fatal("accepting a suggestion should not start the processing tick")
	}
	if got := m.Input.Value(); got != "/plan" {
		t.Fatalf("input value = %q, want selected /plan command", got)
	}
	if m.Suggestions.Visible() {
		t.Fatal("suggestions should close after accepting a command")
	}

	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: 'v', Text: "verbose"}))
	if got := m.Input.Value(); got != "/plan verbose" {
		t.Fatalf("input value after typing an argument = %q, want %q", got, "/plan verbose")
	}

	cmd = m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if got := bot.submittedInputs(); len(got) != 1 || got[0] != "/plan verbose" {
		t.Fatalf("submitted inputs = %#v, want completed command with arguments", got)
	}
	if cmd == nil {
		t.Fatal("second enter should start the processing tick")
	}
}

func TestExactCommandSuggestionSubmitsOnFirstEnter(t *testing.T) {
	bot := &commandFakeBot{commands: []string{"/plan-more", "/plan"}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatal(err)
	}

	for _, r := range "/plan" {
		m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: r, Text: string(r)}))
	}
	if !m.Suggestions.MatchesInput("/plan") {
		t.Fatal("typed command should be visible and highlighted ahead of longer matches")
	}
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeySpace, Text: " "}))
	if m.Suggestions.Visible() {
		t.Fatal("typing an argument separator should dismiss command suggestions")
	}
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if got := bot.submittedInputs(); len(got) != 1 || got[0] != "/plan" {
		t.Fatalf("submitted %v, want exactly /plan", got)
	}
}

func TestA2AInlineActionKeysSubmitSelectedCommand(t *testing.T) {
	bot := &commandFakeBot{commands: []string{"/a2a"}, menus: map[string]controlruntime.CommandMenu{
		"/a2a": {Items: []controlruntime.CommandMenuItem{{
			Label: "reviewer", Tag: "已启用", Value: "/a2a check reviewer", Submit: true,
			Actions: []controlruntime.CommandMenuAction{{Label: "检查", Value: "/a2a check reviewer"}, {Label: "停用", Value: "/a2a disable reviewer"}},
		}}},
	}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("/a2a")
	m.refreshSuggestions()
	for _, key := range []rune{tea.KeyEnter, tea.KeyRight, tea.KeyEnter} {
		m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: key}))
	}
	if got := bot.submittedInputs(); len(got) != 1 || got[0] != "/a2a disable reviewer" {
		t.Fatalf("selected commands: %v", got)
	}
}

type a2aToggleMenuFakeBot struct {
	commandFakeBot
	enabled bool
}

func (b *a2aToggleMenuFakeBot) CommandMenu(_ context.Context, input string) (controlruntime.CommandMenu, bool) {
	if input != "/a2a" {
		return controlruntime.CommandMenu{}, false
	}
	status, toggle := "已停用", "启用"
	command := "/a2a enable reviewer"
	if b.enabled {
		status, toggle, command = "已启用", "停用", "/a2a disable reviewer"
	}
	return controlruntime.CommandMenu{Title: "A2A", Items: []controlruntime.CommandMenuItem{{
		Label: "reviewer", Tag: status, Value: command, Submit: true,
		Actions: []controlruntime.CommandMenuAction{{Label: toggle, Value: command, RefreshMenu: "/a2a"}},
	}}}, true
}

func (b *a2aToggleMenuFakeBot) ExecuteLocalCommand(_ context.Context, input string) (string, controlruntime.LocalCommandResult) {
	if input == "/a2a disable reviewer" {
		b.enabled = false
		return "", controlruntime.LocalCommandExecuted
	}
	if input == "/a2a enable reviewer" {
		b.enabled = true
		return "", controlruntime.LocalCommandExecuted
	}
	return "", controlruntime.LocalCommandNotCommand
}

func TestA2AToggleRefreshesMenuWithoutClosingIt(t *testing.T) {
	bot := &a2aToggleMenuFakeBot{enabled: true}
	m, err := newChineseTestModel(bot)
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("/a2a")
	m.refreshSuggestions()
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !m.Suggestions.IsMenu() || bot.enabled || len(bot.submittedInputs()) != 0 {
		t.Fatalf("toggle closed menu or started a run: menu=%v enabled=%v runs=%v", m.Suggestions.IsMenu(), bot.enabled, bot.submittedInputs())
	}
	view := ansi.Strip(m.Suggestions.View(80))
	if !strings.Contains(view, "已停用") || !strings.Contains(view, "启用") {
		t.Fatalf("menu did not refresh its state: %s", view)
	}
}

func TestEnterOpensCommandMenuAndSubmitsLeafChoice(t *testing.T) {
	bot := &commandFakeBot{
		commands: []string{"/model"},
		menus: map[string]controlruntime.CommandMenu{
			"/model": {
				Title: "Choose model",
				Items: []controlruntime.CommandMenuItem{
					{Value: "/model fast", Label: "fast", Description: "openai / gpt-fast", Submit: true},
				},
			},
		},
	}
	m, err := newChineseTestModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.Input.SetValue("/model")
	m.refreshSuggestions()
	if !m.Suggestions.MatchesInput("/model") {
		t.Fatal("fully typed /model lost its suggestion")
	}

	if cmd := m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})); cmd != nil {
		t.Fatal("opening a command menu started a run")
	}
	if !m.Suggestions.IsMenu() || !strings.Contains(m.Suggestions.View(80), "选择模型") {
		t.Fatalf("model menu did not open:\n%s", m.Suggestions.View(80))
	}

	cmd := m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd != nil {
		t.Fatal("model selection started a run")
	}
	if len(bot.switches) != 1 || bot.switches[0] != "fast" || len(bot.submittedInputs()) != 0 {
		t.Fatalf("switches=%v runs=%v", bot.switches, bot.submittedInputs())
	}
}

func TestSubmitSuggestionPreservesImageDraftWithoutSendingAttachment(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	bot := &imageCommandFakeBot{commandFakeBot: commandFakeBot{menus: map[string]controlruntime.CommandMenu{
		"/model": {Items: []controlruntime.CommandMenuItem{{Value: "/model fast", Label: "fast", Submit: true}}},
	}}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("/model")
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	path, err := attachment.SaveImage("session_1", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'})
	if err != nil {
		t.Fatal(err)
	}
	if !m.Input.AddImage(path) {
		t.Fatal("AddImage failed")
	}
	draft := m.Input.Value()

	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("suggestion submit deleted draft image: %v", err)
	}
	if m.Input.Value() != draft || len(m.Input.ImageAttachments()) != 1 {
		t.Fatalf("suggestion submit discarded image draft: value=%q images=%#v", m.Input.Value(), m.Input.ImageAttachments())
	}
	if len(bot.inputs) != 0 || len(bot.switches) != 1 || bot.switches[0] != "fast" {
		t.Fatalf("submitted inputs = %#v", bot.inputs)
	}
}

func TestSubmitLocalSuggestionPreservesImageDraft(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m, err := NewModel(&localMenuFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("/local")
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	path, err := attachment.SaveImage("session_1", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'})
	if err != nil {
		t.Fatal(err)
	}
	if !m.Input.AddImage(path) {
		t.Fatal("AddImage failed")
	}
	draft := m.Input.Value()

	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("local suggestion deleted draft image: %v", err)
	}
	if m.Input.Value() != draft || len(m.Input.ImageAttachments()) != 1 {
		t.Fatalf("local suggestion discarded image draft: value=%q images=%#v", m.Input.Value(), m.Input.ImageAttachments())
	}
}

func TestProcessingSubmitSuggestionPreservesImageDraftWithoutSendingAttachment(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	bot := &imageCommandFakeBot{commandFakeBot: commandFakeBot{menus: map[string]controlruntime.CommandMenu{
		"/model": {Items: []controlruntime.CommandMenuItem{{Value: "/model fast", Label: "fast", Submit: true}}},
	}}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	m.Input.SetValue("/model")
	m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	path, err := attachment.SaveImage("session_1", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'})
	if err != nil {
		t.Fatal(err)
	}
	if !m.Input.AddImage(path) {
		t.Fatal("AddImage failed")
	}
	draft := m.Input.Value()

	m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("processing suggestion deleted draft image: %v", err)
	}
	if m.Input.Value() != draft || len(m.Input.ImageAttachments()) != 1 {
		t.Fatalf("processing suggestion discarded image draft: value=%q images=%#v", m.Input.Value(), m.Input.ImageAttachments())
	}
	if len(bot.steered) != 0 || len(bot.switches) != 0 {
		t.Fatalf("steered inputs = %#v", bot.steered)
	}
}

func TestEnterOnCurrentMenuItemHighlightsWithoutSubmitting(t *testing.T) {
	bot := &commandFakeBot{
		commands: []string{"/model"},
		menus: map[string]controlruntime.CommandMenu{
			"/model": {
				Title: "Choose model",
				Items: []controlruntime.CommandMenuItem{
					{Value: "/model flash", Label: "flash", Description: "zai / glm-flash", Submit: true, Current: true},
					{Value: "/model pro", Label: "pro", Description: "zai / glm-pro", Submit: true},
				},
			},
		},
	}
	m, err := newChineseTestModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.Input.SetValue("/model")
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))

	if view := m.Suggestions.View(80); !strings.Contains(view, "✓") {
		t.Fatalf("current model row missing check mark:\n%s", view)
	}

	cmd := m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd != nil {
		t.Fatal("entering on the current model started a run")
	}
	if got := bot.submittedInputs(); len(got) != 0 {
		t.Fatalf("submitted inputs = %#v, want no submission for the current model", got)
	}
	if !m.Suggestions.IsMenu() {
		t.Fatal("menu should stay open after refusing the current model")
	}
	if view := m.Suggestions.View(80); !strings.Contains(view, "已是当前选项") {
		t.Fatalf("missing 'already current' hint:\n%s", view)
	}

	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	if view := m.Suggestions.View(80); strings.Contains(view, "已是当前选项") {
		t.Fatalf("hint should clear after moving:\n%s", view)
	} else if !strings.Contains(view, "✓") {
		t.Fatalf("current model row should keep its check mark after moving:\n%s", view)
	}
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if len(bot.switches) != 1 || bot.switches[0] != "pro" || len(bot.submittedInputs()) != 0 {
		t.Fatalf("switches=%v runs=%v", bot.switches, bot.submittedInputs())
	}
}

func TestNestedCommandMenuEscReturnsToParent(t *testing.T) {
	bot := &commandFakeBot{menus: map[string]controlruntime.CommandMenu{
		"/plugin": {
			Title: "Plugin action",
			Items: []controlruntime.CommandMenuItem{{Value: "/plugin enable", Label: "Enable"}},
		},
		"/plugin enable": {
			Title: "Choose plugin",
			Items: []controlruntime.CommandMenuItem{{Value: "/plugin enable demo", Label: "demo", Submit: true}},
		},
	}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.Input.SetValue("/plugin")
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !strings.Contains(m.Suggestions.View(80), "Choose plugin") {
		t.Fatalf("nested menu did not open:\n%s", m.Suggestions.View(80))
	}
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.Input.Value() != "/plugin" || !strings.Contains(m.Suggestions.View(80), "Plugin action") {
		t.Fatalf("escape did not restore parent: input=%q\n%s", m.Input.Value(), m.Suggestions.View(80))
	}
}

func TestSessionMenuDeletesHighlightedSessionAfterConfirmation(t *testing.T) {
	bot := &sessionDeleteFakeBot{commandFakeBot: commandFakeBot{menus: map[string]controlruntime.CommandMenu{
		"/sessions": {
			Title: "Resume session",
			Items: []controlruntime.CommandMenuItem{
				{Key: "session_1", Value: "/sessions session_1", Label: "session_1", Submit: true},
				{Key: "session_2", Value: "/sessions session_2", Label: "session_2", Submit: true},
			},
		},
	}}}
	m, err := newChineseTestModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.Input.SetValue("/sessions")
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !strings.Contains(m.Suggestions.View(80), "d 删除") {
		t.Fatalf("session menu does not advertise delete action:\n%s", m.Suggestions.View(80))
	}
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))

	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: 'd', Text: "d"}))
	if m.state != stateConfirming || !strings.Contains(m.ConfirmBar.View(80, 24), "session_2") {
		t.Fatalf("delete confirmation not opened for highlighted session:\n%s", m.ConfirmBar.View(80, 24))
	}
	if len(bot.deleted) != 0 {
		t.Fatalf("deleted before confirmation: %#v", bot.deleted)
	}

	m.handleConfirmKey(tea.KeyPressMsg(tea.Key{Code: 'y', Text: "y"}))
	if len(bot.deleted) != 1 || bot.deleted[0] != "session_2" {
		t.Fatalf("deleted = %#v, want session_2", bot.deleted)
	}
	if m.state != stateReady || !m.Suggestions.IsMenu() {
		t.Fatal("session menu should reopen after deletion")
	}
}

func TestSessionDeleteConfirmationCanBeCancelled(t *testing.T) {
	bot := &sessionDeleteFakeBot{commandFakeBot: commandFakeBot{menus: map[string]controlruntime.CommandMenu{
		"/sessions": {
			Items: []controlruntime.CommandMenuItem{{Key: "session_1", Value: "/sessions session_1", Label: "session_1", Submit: true}},
		},
	}}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.Input.SetValue("/sessions")
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: 'd', Text: "d"}))
	m.handleConfirmKey(tea.KeyPressMsg{Code: tea.KeyRight})
	if m.ConfirmBar.Selected() != 1 || len(bot.deleted) != 0 {
		t.Fatal("right arrow should focus the delete option")
	}
	m.handleConfirmKey(tea.KeyPressMsg{Code: tea.KeyLeft})
	if m.ConfirmBar.Selected() != 0 {
		t.Fatal("left arrow should restore cancel focus")
	}
	m.handleConfirmKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))

	if len(bot.deleted) != 0 {
		t.Fatalf("cancelled deletion called runtime: %#v", bot.deleted)
	}
	if m.state != stateReady || !m.Suggestions.IsMenu() {
		t.Fatal("session menu should reopen after cancellation")
	}
}

func TestSessionDeleteFailureIsShownAndMenuReopens(t *testing.T) {
	bot := &sessionDeleteFakeBot{
		commandFakeBot: commandFakeBot{menus: map[string]controlruntime.CommandMenu{
			"/sessions": {
				Items: []controlruntime.CommandMenuItem{{Key: "session_1", Value: "/sessions session_1", Label: "session_1", Submit: true}},
			},
		}},
		deleteErr: errors.New("session is locked"),
	}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.Input.SetValue("/sessions")
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: 'd', Text: "d"}))
	m.handleConfirmKey(tea.KeyPressMsg(tea.Key{Code: 'y', Text: "y"}))

	if m.Messages.Len() != 0 || m.panel == nil || !strings.Contains(m.panel.content, "session is locked") {
		t.Fatal("missing panel error")
	}
	if !m.Suggestions.IsMenu() {
		t.Fatal("session menu should reopen after deletion failure")
	}
}

func TestCommittedSessionDeleteCleanupFailureIsShownAsWarning(t *testing.T) {
	bot := &sessionDeleteFakeBot{
		commandFakeBot: commandFakeBot{menus: map[string]controlruntime.CommandMenu{
			"/sessions": {
				Items: []controlruntime.CommandMenuItem{{Key: "session_1", Value: "/sessions session_1", Label: "session_1", Submit: true}},
			},
		}},
		deleteErr: committedSessionDeleteError{errors.New("attachment cleanup failed")},
	}
	m, err := newChineseTestModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.Input.SetValue("/sessions")
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: 'd', Text: "d"}))
	m.handleConfirmKey(tea.KeyPressMsg(tea.Key{Code: 'y', Text: "y"}))

	if m.Messages.Len() != 0 || m.panel == nil {
		t.Fatal("missing cleanup warning in panel")
	}
	rendered := m.panel.content
	if !strings.Contains(rendered, "已删除") || !strings.Contains(rendered, "清理") || strings.Contains(rendered, "删除会话 session_1 失败") {
		t.Fatalf("committed deletion rendered as failure: %q", rendered)
	}
	if !m.Suggestions.IsMenu() {
		t.Fatal("session menu should reopen after committed deletion warning")
	}
}

func TestDStillTypesOutsideSessionMenu(t *testing.T) {
	m, err := NewModel(&tickFakeBot{})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: 'd', Text: "d"}))
	if got := m.Input.Value(); got != "d" {
		t.Fatalf("input = %q, want d", got)
	}
}

func TestCtrlCClearsPopulatedInputBeforeQuitting(t *testing.T) {
	bot := &commandFakeBot{commands: []string{"/help", "/status"}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.Input.SetValue("/h")
	m.refreshSuggestions()
	if !m.Suggestions.Visible() {
		t.Fatal("command suggestions should be visible before clear")
	}

	cmd := m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl}))
	if cmd != nil {
		t.Fatal("ctrl+c with input should clear instead of quitting")
	}
	if m.Input.HasContent() || m.Input.Value() != "" {
		t.Fatalf("input after ctrl+c = %q, want empty", m.Input.Value())
	}
	if m.Suggestions.Visible() {
		t.Fatal("ctrl+c should close command suggestions")
	}
}

func TestCtrlCWithEmptyInputQuits(t *testing.T) {
	m, err := NewModel(&tickFakeBot{})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}

	cmd := m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl}))
	if cmd == nil {
		t.Fatal("ctrl+c with empty input should quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("ctrl+c command returned %T, want tea.QuitMsg", cmd())
	}
}

func TestCtrlCClearsSteeringInputWithoutLeavingProcessingState(t *testing.T) {
	m, err := NewModel(&tickFakeBot{})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.transitionTo(stateProcessing)
	m.Input.SetValue("additional direction")

	if cmd := m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl})); cmd != nil {
		t.Fatal("ctrl+c with steering input should not quit")
	}
	if m.Input.HasContent() || m.state != stateProcessing {
		t.Fatalf("after clear: input=%q state=%v, want empty processing state", m.Input.Value(), m.state)
	}
}

func TestEnterSubmitsExpandedLargePaste(t *testing.T) {
	bot := &tickFakeBot{}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	content := strings.Repeat("pasted diagnostic line\n", 12) + "last line"
	model, _ := m.Update(tea.PasteMsg{Content: content})
	m = model.(*Model)

	if cmd := m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})); cmd == nil {
		t.Fatal("enter after a large paste should start a run")
	}
	if got := bot.submittedInputs(); len(got) != 1 || got[0] != content {
		t.Fatalf("submitted input did not preserve pasted content: got %d entries", len(got))
	}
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
		if strings.Contains(ansi.Strip(item.Render(100)), read.Output) {
			return
		}
	}
	t.Fatal("the read failure disappeared when the run finished")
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

func TestProcessingSubmitLeafWithOwnMenuSubmitsInsteadOfReopening(t *testing.T) {
	for _, value := range []string{"/workspace", "/plugin check"} {
		t.Run(value, func(t *testing.T) {
			bot := &imageCommandFakeBot{commandFakeBot: commandFakeBot{menus: map[string]controlruntime.CommandMenu{
				value: {Items: []controlruntime.CommandMenuItem{{Value: value, Label: "submit", Submit: true}}},
			}}}
			m, err := NewModel(bot)
			if err != nil {
				t.Fatal(err)
			}
			m.transitionTo(stateProcessing)
			m.Input.SetValue(value)
			m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
			if !m.Suggestions.IsMenu() {
				t.Fatal("initial command menu did not open")
			}

			m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
			if len(bot.steered) != 1 || bot.steered[0].Text != value {
				t.Fatalf("steered inputs = %#v, want %q", bot.steered, value)
			}
			if m.Suggestions.Visible() {
				t.Fatal("submit leaf reopened its own command menu")
			}
		})
	}
}

func TestCheckAllPluginsMenuSubmitsRootCommand(t *testing.T) {
	bot := &commandFakeBot{commands: []string{"/plugin"}, menus: map[string]controlruntime.CommandMenu{
		"/plugin check": {Title: "Choose plugin", Items: []controlruntime.CommandMenuItem{{Value: "/plugin check", Label: "All plugins", Submit: true}}},
	}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("/plugin check")
	if cmd := m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})); cmd != nil {
		t.Fatal("opening check menu submitted command")
	}
	if !m.Suggestions.IsMenu() {
		t.Fatal("missing check menu")
	}
	if cmd := m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})); cmd == nil {
		t.Fatal("all plugins leaf reopened menu instead of submitting")
	}
	if inputs := bot.submittedInputs(); len(inputs) != 1 || inputs[0] != "/plugin check" {
		t.Fatalf("inputs: %v", inputs)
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
			if !strings.Contains(rendered.String(), "Error:") {
				t.Fatal("terminal event lost the failure notice")
			}
		})
	}
}

func TestWindowReflowKeepsFrameInsideTerminal(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 300, Height: 24})
	m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: strings.Repeat("wrapped answer ", 140)})
	m.resizeMessages()
	for _, width := range []int{40, 300, 60, 160} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		frame := m.View().Content
		if got := strings.Count(frame, "\n") + 1; got > 24 {
			t.Errorf("width %d: frame height %d exceeds terminal height 24", width, got)
		}
		firstHeight := m.Messages.Height()
		m.resizeMessages()
		if m.Messages.Height() != firstHeight {
			t.Errorf("width %d: viewport height needs a second resize: %d -> %d", width, firstHeight, m.Messages.Height())
		}
	}
}

func TestStreamGrowthKeepsFrameInsideTerminal(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: strings.Repeat("streamed answer ", 140)}})
	if got := strings.Count(m.View().Content, "\n") + 1; got > 24 {
		t.Fatalf("stream growth pushed frame beyond terminal: %d lines", got)
	}
}

func TestRepeatedViewPreservesManualScroll(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: strings.Repeat("reading older output ", 140)})
	m.View()
	m.Messages.ScrollBy(-5)
	m.Messages.SetFollow(false)
	wantOffset := m.Messages.ScrollY()
	for i := 0; i < 5; i++ {
		m.View()
		if m.Messages.ScrollY() != wantOffset || m.Messages.Follow {
			t.Fatal("view calibration moved a manually scrolled viewport")
		}
	}
}

func TestTerminalEventPreservesManualReadingPosition(t *testing.T) {
	for _, terminal := range []controlruntime.EventType{controlruntime.EventRunDone, controlruntime.EventRunFailed, controlruntime.EventRunCancelled} {
		t.Run(string(terminal), func(t *testing.T) {
			m, err := NewModel(&statusFakeBot{})
			if err != nil {
				t.Fatal(err)
			}
			m.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
			m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: strings.Repeat("previous answer ", 160)})
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: "new answer"}})
			m.View()
			m.Messages.ScrollBy(-10)
			m.Messages.SetFollow(false)
			wantIndex, wantLine := m.Messages.ViewportAnchor()
			m.handleRuntimeEvent(controlruntime.Event{Type: terminal, Payload: controlruntime.RunResult{Output: "new answer", Error: "interrupted"}})
			index, line := m.Messages.ViewportAnchor()
			if m.Messages.Follow || index != wantIndex || line != wantLine {
				t.Fatalf("terminal event moved reading position: %d,%d -> %d,%d", wantIndex, wantLine, index, line)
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
		m.sessionHistoryPaging = paged
		for i := 0; i < 40; i++ {
			m.handleDone(doneMsg{content: strings.Repeat("x", 40000)})
		}
		if len(m.transientTurns) > 32 {
			t.Fatalf("unbounded temporary turns: %d", len(m.transientTurns))
		}
		bytes := 0
		for _, turn := range m.transientTurns {
			bytes += len(turn.assistant.Content) + len(turn.assistant.RenderedContent)
		}
		if bytes > 2<<20 {
			t.Fatalf("temporary history exceeds byte budget: %d", bytes)
		}
		if !paged && len(m.transientTurns) != 0 {
			t.Fatal("unpaged runtime retained temporary turns")
		}
	}
}

func TestTransientTurnsEvictOldestAndSkipOversizedOutput(t *testing.T) {
	m := &Model{sessionHistoryPaging: true}
	for i := 0; i < 40; i++ {
		m.turnHistoryAfter = i
		m.retainCompletedTurn(message.ChatMessage{Role: "assistant", Content: "short"})
	}
	if len(m.transientTurns) != maxTransientTurns || m.transientTurns[0].after != 8 {
		t.Fatal("oldest temporary turns were not evicted")
	}
	m.retainCompletedTurn(message.ChatMessage{Role: "assistant", Content: strings.Repeat("x", maxTransientBytes)})
	if (m.refreshTurn == nil || !m.refreshTurn.omitted) || len(m.transientTurns) != maxTransientTurns {
		t.Fatal("oversized output retained or erased bounded history")
	}
	m.retainCompletedTurn(message.ChatMessage{Role: "assistant", Content: "latest"})
	if m.transientTurns[len(m.transientTurns)-1].assistant.Content != "latest" {
		t.Fatal("latest temporary output was lost")
	}
}

func TestOversizedUncommittedTurnDoesNotDonateTelemetry(t *testing.T) {
	m := &Model{sessionHistoryPaging: true}
	m.retainCompletedTurn(message.ChatMessage{Role: "assistant", Content: strings.Repeat("x", maxTransientBytes)})
	telemetry := &controlruntime.MetricsSnapshot{TurnTotal: 1234}
	history, _ := withCompletedTurns(controlruntime.SessionHistoryWindow{Before: 1, End: 1, Messages: []controlruntime.DisplayMessage{{Role: "assistant", Content: "old answer", Sequence: 1}}}, m.transientTurns, m.refreshTurn, telemetry)
	if len(history) != 1 || history[0].Telemetry != nil {
		t.Fatal("oversized uncommitted turn donated usage to old answer")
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

func TestIdleEditorHandlesGraphemesAndShortRows(t *testing.T) {
	m, err := NewModel(&tickFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetWidth(40)
	m.Input.SetValue("ab👩‍💻\nx\nabcdef")
	m.Input.SetCursorEnd()
	key := func(code rune) { m.handleKeyPress(tea.KeyPressMsg{Code: code}) }
	key(tea.KeyLeft)
	key(tea.KeyUp)
	key(tea.KeyUp)
	key(tea.KeyBackspace)
	if got := m.Input.Value(); got != "ab\nx\nabcdef" {
		t.Fatalf("edited draft=%q", got)
	}
	key(tea.KeyLeft)
	key(tea.KeyDelete)
	if got := m.Input.Value(); got != "a\nx\nabcdef" {
		t.Fatalf("forward delete removed adjacent newline: %q", got)
	}
}

func TestComposerCtrlJInsertsNewline(t *testing.T) {
	for _, processing := range []bool{false, true} {
		bot := &tickFakeBot{}
		m, err := NewModel(bot)
		if err != nil {
			t.Fatal(err)
		}
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		if processing {
			m.transitionTo(stateProcessing)
		}
		m.Update(tea.PasteMsg{Content: "第一行"})
		m.Update(tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
		m.Update(tea.PasteMsg{Content: "第二行"})
		if got := m.Input.Value(); got != "第一行\n第二行" || len(bot.submitted) != 0 {
			t.Fatalf("processing=%v: draft=%q submitted=%v", processing, got, bot.submitted)
		}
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
