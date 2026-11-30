package tui

import (
	"context"
	"strings"
	"testing"

	controlruntime "nekocode/runtime"

	tea "charm.land/bubbletea/v2"
)

// busyLocalFakeBot offers command menus AND local command execution, so the
// busy-state suggestion flow can be exercised end to end.
type busyLocalFakeBot struct {
	commandFakeBot
	executed     []string
	requiresIdle bool
}

func (b *busyLocalFakeBot) ExecuteLocalCommand(_ context.Context, input string) (string, controlruntime.LocalCommandResult) {
	input = strings.TrimSpace(input)
	b.executed = append(b.executed, input)
	if b.requiresIdle {
		return "", controlruntime.LocalCommandRequiresIdle
	}
	return "ok: " + input, controlruntime.LocalCommandExecuted
}

func TestBusyInlineActionKeepsTheSelectedCommand(t *testing.T) {
	for _, tc := range []struct {
		name  string
		key   rune
		image bool
	}{
		{"retry after Enter", tea.KeyEnter, false},
		{"queue with Tab", tea.KeyTab, false},
		{"queue without the draft image", tea.KeyTab, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			const selected = "/a2a disable writer"
			bot := &busyLocalFakeBot{requiresIdle: true}
			m, err := NewModel(bot)
			if err != nil {
				t.Fatal(err)
			}
			m.transitionTo(stateProcessing)
			m.Input.SetValue("/a2a")
			if tc.image {
				addQueueTestImage(t, m)
			}
			draft := m.Input.Value()
			m.Suggestions.OpenMenu("A2A", "", []controlruntime.CommandMenuItem{{
				Label: "writer", Value: "/a2a check writer", Submit: true,
				Actions: []controlruntime.CommandMenuAction{{Label: "检查", Value: "/a2a check writer"}, {Label: "停用", Value: selected}},
			}})
			queueKey(m, tea.KeyRight, 0)
			queueKey(m, tc.key, 0)
			if tc.key == tea.KeyEnter {
				if len(bot.executed) != 1 || bot.executed[0] != selected || m.Input.Value() != selected {
					t.Fatalf("attempted %v, retry draft %q", bot.executed, m.Input.Value())
				}
				return
			}
			if len(bot.executed) != 0 || len(m.queue.items) != 1 {
				t.Fatalf("executed %v, queue size %d", bot.executed, len(m.queue.items))
			}
			if queued := m.queue.items[0]; queued.Value() != selected || len(queued.Images()) != 0 {
				t.Fatalf("queued %q with %d images", queued.Value(), len(queued.Images()))
			}
			if tc.image && (m.Input.Value() != draft || len(m.Input.ImageAttachments()) != 1) {
				t.Fatalf("image draft changed to %q", m.Input.Value())
			}
		})
	}
}

func TestBusyEnterOpensCommandSubMenu(t *testing.T) {
	bot := &busyLocalFakeBot{commandFakeBot: commandFakeBot{
		commands: []string{"/permission"},
		menus: map[string]controlruntime.CommandMenu{
			"/permission": {
				Title: "Permission mode",
				Items: []controlruntime.CommandMenuItem{
					{Value: "/permission manual", Label: "manual", Description: "Prompt for approval", Submit: true},
					{Value: "/permission full", Label: "full", Description: "Run everything", Submit: true},
				},
			},
		},
	}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.transitionTo(stateProcessing)

	input, _ := m.Input.Update(tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}))
	m.Input = input
	m.refreshSuggestions()

	// Enter on the /permission suggestion must expand its submenu, mirroring
	// the idle path, instead of completing and executing it as text.
	m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !m.Suggestions.IsMenu() || !strings.Contains(m.Suggestions.View(80), "Permission mode") {
		t.Fatalf("permission submenu did not open:\n%s", m.Suggestions.View(80))
	}
	if len(bot.executed) != 0 {
		t.Fatalf("local command executed prematurely: %v", bot.executed)
	}

	// Enter on the manual leaf executes it locally without steering the run.
	m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if len(bot.executed) != 1 || bot.executed[0] != "/permission manual" {
		t.Fatalf("executed = %v, want [/permission manual]", bot.executed)
	}
	if bot.submittedInputs() != nil {
		t.Fatalf("menu choice must not steer a run: %v", bot.submittedInputs())
	}
}

func TestBusyTypedCommandOpensSubMenu(t *testing.T) {
	bot := &busyLocalFakeBot{commandFakeBot: commandFakeBot{
		commands: []string{"/permission"},
		menus: map[string]controlruntime.CommandMenu{
			"/permission": {
				Title: "Permission mode",
				Items: []controlruntime.CommandMenuItem{
					{Value: "/permission full", Label: "full", Submit: true},
				},
			},
		},
	}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.transitionTo(stateProcessing)

	m.Input.SetValue("/permission")
	m.refreshSuggestions()
	if !m.Suggestions.MatchesInput("/permission") {
		t.Fatal("fully typed /permission lost its suggestion during a run")
	}
	m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !m.Suggestions.IsMenu() || !strings.Contains(m.Suggestions.View(80), "Permission mode") {
		t.Fatalf("typed /permission did not open its submenu:\n%s", m.Suggestions.View(80))
	}
	if len(bot.executed) != 0 {
		t.Fatalf("local command executed instead of opening menu: %v", bot.executed)
	}
	m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.Suggestions.Visible() {
		t.Fatal("Esc should close the root command's submenu in one keystroke")
	}
}

func TestSuggestionsVisibleWhileBusy(t *testing.T) {
	bot := &busyLocalFakeBot{commandFakeBot: commandFakeBot{commands: []string{"/help", "/permission"}}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.transitionTo(stateProcessing)

	input, _ := m.Input.Update(tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}))
	m.Input = input
	m.refreshSuggestions()
	if !m.Suggestions.Visible() {
		t.Fatal("typing / during a task must show the suggestion popup")
	}
}

func TestBusyEnterAcceptsSuggestionAndRunsLocal(t *testing.T) {
	bot := &busyLocalFakeBot{commandFakeBot: commandFakeBot{commands: []string{"/permission"}}}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.transitionTo(stateProcessing)

	input, _ := m.Input.Update(tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}))
	m.Input = input
	m.refreshSuggestions()
	if !m.Suggestions.Visible() {
		t.Fatal("suggestions should be visible")
	}
	// First Enter accepts the suggestion (completes "/permission " into the
	// input, mirroring the idle path); second Enter submits it.
	m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if got := strings.TrimSpace(m.Input.Value()); got != "/permission" {
		t.Fatalf("input after accept = %q", got)
	}
	m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if len(bot.executed) != 1 || bot.executed[0] != "/permission" {
		t.Fatalf("executed = %v, want [/permission]", bot.executed)
	}
	if bot.submittedInputs() != nil {
		t.Fatalf("local command must not steer/start a run: %v", bot.submittedInputs())
	}
}

func TestHooksBrowserKeepsDetailsOutOfChat(t *testing.T) {
	for _, state := range []chatState{stateReady, stateProcessing} {
		for _, input := range []string{"/hooks", "/hooks PreToolUse", "/hooks RunEnd"} {
			bot := &busyLocalFakeBot{commandFakeBot: commandFakeBot{
				commands: []string{"/hooks"},
				menus: map[string]controlruntime.CommandMenu{
					"/hooks": {BrowseRoot: "/hooks", Title: "Hooks", Items: []controlruntime.CommandMenuItem{
						{Value: "/hooks RunEnd", Label: "RunEnd"}, {Value: "/hooks PreToolUse", Label: "PreToolUse"},
					}},
					"/hooks PreToolUse": {BrowseRoot: "/hooks", Title: "PreToolUse", Items: []controlruntime.CommandMenuItem{{Label: "read_before_write"}}},
					"/hooks RunEnd":     {BrowseRoot: "/hooks", Title: "RunEnd", Empty: "此事件尚未注册 Hook。"},
				},
			}}
			m, err := NewModel(bot)
			if err != nil {
				t.Fatal(err)
			}
			m.transitionTo(state)
			m.Input.SetValue(input)
			m.refreshSuggestions()
			count := m.Messages.Len()
			queueKey(m, tea.KeyEnter, 0)
			target, content := input, "read_before_write"
			if input == "/hooks" {
				target = "/hooks PreToolUse"
				queueKey(m, tea.KeyDown, 0)
				queueKey(m, tea.KeyEnter, 0)
			} else if input == "/hooks RunEnd" {
				content = "尚未注册"
			}
			for _, width := range []int{42, 105} {
				if view := m.Suggestions.View(width); !strings.Contains(view, content) || !strings.Contains(view, "Esc 返回") {
					t.Fatalf("missing detail at width %d: %s", width, view)
				}
			}
			queueKey(m, tea.KeyEnter, 0)
			queueKey(m, tea.KeyTab, 0)
			queueKey(m, tea.KeyEscape, 0)
			if selected, ok := m.Suggestions.Selected(); !ok || selected.Value != target {
				t.Fatalf("%s: back selected %+v", input, selected)
			}
			queueKey(m, tea.KeyEscape, 0)
			if m.Suggestions.Visible() || m.Input.Value() != "" || len(bot.executed) != 0 || len(bot.submittedInputs()) != 0 || m.Messages.Len() != count || len(m.queue.items) != 0 {
				t.Fatalf("browser leaked into chat, queue or input: %q %v", m.Input.Value(), bot.executed)
			}
		}
	}
}
