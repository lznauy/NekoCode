package tui

import (
	"context"
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/internal/attachment"
	controlruntime "nekocode/runtime"
)

type imageCommandFakeBot struct {
	commandFakeBot
	steered []controlruntime.Input
}

func (b *imageCommandFakeBot) SteerRunIfCurrent(_ context.Context, _ string, input controlruntime.Input) error {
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
			if tc.wantMenu && m.picker.Page != tc.command {
				t.Fatalf("opened %q, want %q", m.picker.Page, tc.command)
			}
		}
	}
}

type localMenuFakeBot struct{ localFakeBot }

func (*localMenuFakeBot) CommandMenuIfCurrent(_ context.Context, _ string, input string) (controlruntime.CommandMenu, bool) {
	if input != "/local" {
		return controlruntime.CommandMenu{}, false
	}
	return controlruntime.CommandMenu{Items: []controlruntime.CommandMenuItem{{
		Value: "/local detail", Label: "detail", Submit: true,
	}}}, true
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

	cmd := m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))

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

	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: 'v', Text: "verbose"}))
	if got := m.Input.Value(); got != "/plan verbose" {
		t.Fatalf("input value after typing an argument = %q, want %q", got, "/plan verbose")
	}

	cmd = m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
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

func (b *a2aToggleMenuFakeBot) CommandMenuIfCurrent(_ context.Context, _ string, input string) (controlruntime.CommandMenu, bool) {
	if input != "/a2a" {
		return controlruntime.CommandMenu{}, false
	}
	status, toggle := "已停用", "启用"
	command := "/a2a enable reviewer"
	if b.enabled {
		status, toggle, command = "已启用", "停用", "/a2a disable reviewer"
	}
	return controlruntime.CommandMenu{Title: "A2A", Items: []controlruntime.CommandMenuItem{{
		Key: "reviewer", Label: "reviewer", Tag: status, Value: command, Submit: true,
		Actions: []controlruntime.CommandMenuAction{{Label: toggle, Value: command, RefreshMenu: "/a2a"}},
	}}}, true
}

func (b *a2aToggleMenuFakeBot) ExecuteInteractiveCommandIfCurrent(_ context.Context, _ string, input string) (string, controlruntime.LocalCommandResult, error) {
	if input == "/a2a disable reviewer" {
		b.enabled = false
		return "", controlruntime.LocalCommandExecuted, nil
	}
	if input == "/a2a enable reviewer" {
		b.enabled = true
		return "", controlruntime.LocalCommandExecuted, nil
	}
	return "", controlruntime.LocalCommandNotCommand, nil
}

func TestA2AToggleRefreshesMenuWithoutClosingIt(t *testing.T) {
	bot := &a2aToggleMenuFakeBot{enabled: true}
	m, err := newChineseTestModel(bot)
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("/a2a")
	m.refreshSuggestions()
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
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

	if cmd := m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})); cmd != nil {
		t.Fatal("opening a command menu started a run")
	}
	if !m.Suggestions.IsMenu() || !strings.Contains(m.Suggestions.View(80), "选择模型") {
		t.Fatalf("model menu did not open:\n%s", m.Suggestions.View(80))
	}

	cmd := m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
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
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	path, err := attachment.SaveImage("session_1", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'})
	if err != nil {
		t.Fatal(err)
	}
	if !m.Input.AddImage(path) {
		t.Fatal("AddImage failed")
	}
	draft := m.Input.Value()

	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("suggestion submit deleted draft image: %v", err)
	}
	if m.Input.Value() != draft || len(m.Input.ImageAttachments()) != 1 {
		t.Fatalf("suggestion submit discarded image draft: value=%q images=%#v", m.Input.Value(), m.Input.ImageAttachments())
	}
	if got := bot.submittedInputs(); len(got) != 0 || len(bot.switches) != 1 || bot.switches[0] != "fast" {
		t.Fatalf("submitted inputs = %#v", got)
	}
}

func TestSubmitLocalSuggestionPreservesImageDraft(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m, err := NewModel(&localMenuFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("/local")
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	path, err := attachment.SaveImage("session_1", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'})
	if err != nil {
		t.Fatal(err)
	}
	if !m.Input.AddImage(path) {
		t.Fatal("AddImage failed")
	}
	draft := m.Input.Value()

	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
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
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	path, err := attachment.SaveImage("session_1", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'})
	if err != nil {
		t.Fatal(err)
	}
	if !m.Input.AddImage(path) {
		t.Fatal("AddImage failed")
	}
	draft := m.Input.Value()

	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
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
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))

	if view := m.Suggestions.View(80); !strings.Contains(view, "✓") {
		t.Fatalf("current model row missing check mark:\n%s", view)
	}

	cmd := m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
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
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !strings.Contains(m.Suggestions.View(80), "Choose plugin") {
		t.Fatalf("nested menu did not open:\n%s", m.Suggestions.View(80))
	}
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.Input.Value() != "/plugin" || !strings.Contains(m.Suggestions.View(80), "Plugin action") {
		t.Fatalf("escape did not restore parent: input=%q\n%s", m.Input.Value(), m.Suggestions.View(80))
	}
}

func TestDStillTypesOutsideSessionMenu(t *testing.T) {
	m, err := NewModel(&tickFakeBot{})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: 'd', Text: "d"}))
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
			m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
			if !m.Suggestions.IsMenu() {
				t.Fatal("initial command menu did not open")
			}

			m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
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
	if cmd := m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})); cmd != nil {
		t.Fatal("opening check menu submitted command")
	}
	if !m.Suggestions.IsMenu() {
		t.Fatal("missing check menu")
	}
	if cmd := m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})); cmd == nil {
		t.Fatal("all plugins leaf reopened menu instead of submitting")
	}
	if inputs := bot.submittedInputs(); len(inputs) != 1 || inputs[0] != "/plugin check" {
		t.Fatalf("inputs: %v", inputs)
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
