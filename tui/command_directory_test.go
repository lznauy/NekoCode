package tui

import (
	"context"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/adapter/connect"
	"nekocode/internal/i18n"
	controlruntime "nekocode/runtime"
)

func TestSuggestionSelectionSurvivesLanguageRefresh(t *testing.T) {
	m, err := NewModel(&commandFakeBot{commands: []string{"/help", "/history"}})
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("/h")
	m.refreshSuggestions()
	m.Suggestions.Cycle(1)
	m.setLanguage(i18n.Chinese)
	if item, ok := m.Suggestions.Choice(); !ok || item.Value != "/history" {
		t.Fatalf("refresh lost highlighted completion: %+v", item)
	}
}

func TestSubmenuNavigationPreservesImageDraft(t *testing.T) {
	for _, state := range []chatState{stateReady, stateProcessing} {
		bot := &commandFakeBot{commands: []string{"/im"}, menus: map[string]controlruntime.CommandMenu{
			"/im": {Items: []controlruntime.CommandMenuItem{{Value: "/im connect"}}},
		}}
		m, err := NewModel(bot)
		if err != nil {
			t.Fatal(err)
		}
		m.transitionTo(state)
		m.Input.SetValue("draft ")
		if !m.Input.AddImage("/tmp/draft.png") || !m.openCommandMenu("/") {
			t.Fatal("draft or directory unavailable")
		}
		draft := m.Input.Value()
		m.Suggestions.SelectValue("/im")
		m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if selected, ok := m.Suggestions.Selected(); !ok || selected.Value != "/im connect" {
			t.Fatal("submenu did not open")
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		if m.Input.Value() != draft || len(m.Input.ImageAttachments()) != 1 || len(bot.submittedInputs()) != 0 {
			t.Fatal("submenu navigation modified the unsent draft")
		}
	}
}

func TestIMMenuRoutesSelectedActions(t *testing.T) {
	for _, state := range []chatState{stateReady, stateProcessing} {
		for _, path := range [][]string{
			{"/im connect", "/im connect telegram", "/im connect telegram connect"},
			{"/im disconnect", "/im disconnect telegram"},
		} {
			bot := &busyLocalFakeBot{commandFakeBot: commandFakeBot{
				commands: []string{"/im"},
				menus: map[string]controlruntime.CommandMenu{
					"/im":                  {Title: "Messaging channels", Items: []controlruntime.CommandMenuItem{{Value: "/im connect"}, {Value: "/im disconnect"}}},
					"/im connect":          {Items: []controlruntime.CommandMenuItem{{Value: "/im connect telegram", Label: "Telegram"}}},
					"/im connect telegram": {Items: []controlruntime.CommandMenuItem{{Value: "/im connect telegram connect", Label: "Connect", Submit: true}}},
					"/im disconnect":       {Items: []controlruntime.CommandMenuItem{{Value: "/im disconnect telegram", Label: "Telegram", Submit: true}}},
				},
			}}
			m, err := NewModel(bot)
			if err != nil {
				t.Fatal(err)
			}
			m.transitionTo(state)
			m.Input.SetValue("/i")
			m.refreshSuggestions()
			m.Suggestions.SelectValue("/im")
			enter := func() { m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) }
			enter()
			if m.picker.Page != "/im" {
				t.Fatal("did not open IM picker")
			}
			m.Suggestions.SelectValue(path[0])
			enter()
			if m.Input.Value() != path[0] {
				t.Fatalf("composer left IM: %q", m.Input.Value())
			}
			m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
			if m.picker.Page != "/im" || m.Input.Value() != "/im" || !m.Suggestions.IsMenu() {
				t.Fatal("Escape did not return to the IM menu")
			}
			for _, step := range path {
				m.Suggestions.SelectValue(step)
				if selected, ok := m.Suggestions.Selected(); !ok || selected.Value != step {
					t.Fatalf("missing choice %q", step)
				}
				enter()
			}
			if !slices.Equal(bot.executed, path[len(path)-1:]) || len(bot.submittedInputs()) != 0 {
				t.Fatalf("state %v: executed %v, chat %v", state, bot.executed, bot.submittedInputs())
			}
		}
	}
}

func TestCommandPrefixFiltersTheRootDirectory(t *testing.T) {
	commands := []string{"/context", "/mcp", "/mode", "/model", "/skills", "/workspace", "/custom"}
	m, err := NewModel(&commandFakeBot{commands: commands})
	if err != nil {
		t.Fatal(err)
	}
	choices := func() []string {
		var values []string
		for {
			item, ok := m.Suggestions.Choice()
			if !ok || len(values) > 0 && item.Value == values[0] {
				return values
			}
			values = append(values, item.Value)
			m.Suggestions.Cycle(1)
		}
	}
	m.Input.SetValue("/")
	m.refreshSuggestions()
	root := choices()
	wantRoot := append(slices.Clone(commands), "/language")
	if !slices.Equal(root, wantRoot) {
		t.Fatalf("root: %v, want %v", root, wantRoot)
	}
	if !m.openCommandMenu("/help") || !slices.Equal(choices(), root) {
		t.Fatal("/help and / differ")
	}
	for _, prefix := range []string{"/m", "/co", "/s", "/work", "/lang", "/extensions"} {
		m.Input.SetValue(prefix)
		m.refreshSuggestions()
		want := slices.DeleteFunc(slices.Clone(root), func(value string) bool { return !strings.HasPrefix(value, prefix) })
		if got := choices(); !slices.Equal(got, want) {
			t.Fatalf("%s: got %v, want %v", prefix, got, want)
		}
	}
}

func TestSwitchLanguageInIMDirectory(t *testing.T) {
	envMenu, _ := connect.ConnectorCommandMenu("qqbot", []string{"sandbox"}, nil)
	profileMenu, _ := connect.ConnectorCommandMenu("telegram", []string{"use"}, []string{"off", "配对"})
	menus := map[string]controlruntime.CommandMenu{
		"/im":                       {Title: "Messaging channels", Items: []controlruntime.CommandMenuItem{{Value: "/im connect"}, {Value: "/im disconnect"}}},
		"/im connect":               {Title: "Choose connector", Empty: "No connectors registered", Items: []controlruntime.CommandMenuItem{{Value: "/im connect feishu", Label: "feishu", Description: "registered"}}},
		"/im connect qqbot sandbox": envMenu, "/im connect telegram use": profileMenu,
	}
	m, err := NewModel(&commandFakeBot{commands: []string{"/im"}, menus: menus})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ page, value, zhTitle, zhRow, enTitle, enRow string }{
		{"/im", "/im connect", "消息渠道", "连接或配置渠道", "Messaging channels", "Connect or configure"},
		{"/im connect", "/im connect feishu", "选择连接器", "已注册", "Choose connector", "registered"},
		{"/im connect qqbot sandbox", "/im connect qqbot sandbox off", "QQ 机器人运行环境", "生产环境", "QQBot environment", "Production"},
		{"/im connect telegram use", "/im connect telegram use off", "切换 Telegram 配置", "off", "Switch Telegram profile", "off"},
	} {
		m.setLanguage(i18n.Chinese)
		if !m.openCommandMenu(tc.page) {
			t.Fatal(tc.page)
		}
		m.Suggestions.SelectValue(tc.value)
		check := func(title, row string) {
			t.Helper()
			view := ansi.Strip(m.Suggestions.View(100))
			selected, ok := m.Suggestions.Selected()
			if !ok || selected.Value != tc.value || !strings.Contains(view, title) || !strings.Contains(view, row) {
				t.Fatalf("%s in %s: selected %q, rendered %q", tc.page, m.language, selected.Value, view)
			}
		}
		check(tc.zhTitle, tc.zhRow)
		m.setLanguage(i18n.English)
		check(tc.enTitle, tc.enRow)
	}
}

func TestIndexActionUsesSamePathWhenTypedOrSelected(t *testing.T) {
	for _, typed := range []bool{false, true} {
		bot := &busyLocalFakeBot{commandFakeBot: commandFakeBot{
			commands: []string{"/index"}, menus: map[string]controlruntime.CommandMenu{
				"/index": {Items: []controlruntime.CommandMenuItem{{Value: "/index status", Label: "Status", Submit: true}}},
			},
		}}
		m, err := NewModel(bot)
		if err != nil {
			t.Fatal(err)
		}
		const path = "/index status"
		enter := func() { m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) }
		if typed {
			m.Input.SetValue(path)
			m.refreshSuggestions()
		} else {
			m.Input.SetValue("/index")
			m.refreshSuggestions()
			enter()
			if m.Input.Value() != "/index" {
				t.Fatal(m.Input.Value())
			}
		}
		enter()
		if len(bot.executed) != 1 || bot.executed[0] != "/index status" || m.panel == nil || m.panel.Title != path {
			t.Fatalf("typed=%v: executed %v, panel %+v", typed, bot.executed, m.panel)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		if m.Input.Value() != "/index" || m.picker.Page != "/index" {
			t.Fatal(m.Input.Value(), m.picker.Page)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		if m.Suggestions.Visible() || m.Input.Value() != "" {
			t.Fatal(m.Input.Value(), m.picker.Page)
		}
	}
}

type completionRuntime struct {
	tickFakeBot
	session         string
	switchOnRead    bool
	lookups, scoped int
}

func (r *completionRuntime) CurrentSessionID() string { return r.session }
func (r *completionRuntime) CommandMenu(context.Context, string) (controlruntime.CommandMenu, bool) {
	r.lookups++
	if r.switchOnRead {
		r.session = "other"
	}
	return controlruntime.CommandMenu{Items: []controlruntime.CommandMenuItem{{Value: "/status"}}}, true
}

func (r *completionRuntime) CommandMenuIfCurrent(context.Context, string, string) (controlruntime.CommandMenu, bool) {
	r.scoped++
	return controlruntime.CommandMenu{}, true
}

func TestCompletionDoesNotWaitForSessionMutationOrCrossSessions(t *testing.T) {
	r := &completionRuntime{}
	m, err := NewModel(r)
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("/sta")
	m.refreshSuggestions()
	if !m.Suggestions.Visible() || r.lookups != 1 || r.scoped != 0 {
		t.Fatalf("typing did not use the read-only directory: %+v", r)
	}
	r.switchOnRead = true
	m.refreshSuggestions()
	m.refreshSuggestions()
	if m.Suggestions.Visible() || r.lookups != 2 || r.scoped != 0 || m.Input.Value() != "/sta" {
		t.Fatalf("completion followed a session change: %+v", r)
	}
	r.session = ""
	if !m.openCommandMenu("/status") || r.scoped != 1 {
		t.Fatalf("menu did not use the displayed draft: %+v", r)
	}
}

// busyLocalFakeBot offers command menus AND local command execution, so the
// busy-state suggestion flow can be exercised end to end.
type busyLocalFakeBot struct {
	commandFakeBot
	executed     []string
	requiresIdle bool
}

func (b *busyLocalFakeBot) ExecuteInteractiveCommandIfCurrent(_ context.Context, _ string, input string) (string, controlruntime.LocalCommandResult, error) {
	input = strings.TrimSpace(input)
	b.executed = append(b.executed, input)
	if b.requiresIdle {
		return "", controlruntime.LocalCommandRequiresIdle, nil
	}
	return "ok: " + input, controlruntime.LocalCommandExecuted, nil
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
	m, err := newChineseTestModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.transitionTo(stateProcessing)

	m.Input.SetValue("/per")
	m.refreshSuggestions()

	// Enter on the /permission suggestion must expand its submenu, mirroring
	// the idle path, instead of completing and executing it as text.
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !m.Suggestions.IsMenu() || !strings.Contains(m.Suggestions.View(80), "权限模式") {
		t.Fatalf("permission submenu did not open:\n%s", m.Suggestions.View(80))
	}
	if len(bot.executed) != 0 {
		t.Fatalf("local command executed prematurely: %v", bot.executed)
	}

	// Enter on the manual leaf executes it locally without steering the run.
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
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
	m, err := newChineseTestModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.transitionTo(stateProcessing)

	m.Input.SetValue("/permission")
	m.refreshSuggestions()
	if !m.Suggestions.MatchesInput("/permission") {
		t.Fatal("fully typed /permission lost its suggestion during a run")
	}
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !m.Suggestions.IsMenu() || !strings.Contains(m.Suggestions.View(80), "权限模式") {
		t.Fatalf("typed /permission did not open its submenu:\n%s", m.Suggestions.View(80))
	}
	if len(bot.executed) != 0 {
		t.Fatalf("local command executed instead of opening menu: %v", bot.executed)
	}
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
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

	m.Input.SetValue("/per")
	m.refreshSuggestions()
	if !m.Suggestions.Visible() {
		t.Fatal("suggestions should be visible")
	}
	// First Enter accepts the suggestion (completes "/permission " into the
	// input, mirroring the idle path); second Enter submits it.
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if got := strings.TrimSpace(m.Input.Value()); got != "/permission" {
		t.Fatalf("input after accept = %q", got)
	}
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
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
			m, err := newChineseTestModel(bot)
			if err != nil {
				t.Fatal(err)
			}
			m.transitionTo(state)
			m.Input.SetValue(input)
			m.refreshSuggestions()
			count := m.Messages.Len()
			queueKey(m, tea.KeyEnter, 0)
			target, content := input, "read_before_write"
			switch input {
			case "/hooks":
				target = "/hooks PreToolUse"
				queueKey(m, tea.KeyDown, 0)
				queueKey(m, tea.KeyEnter, 0)
			case "/hooks RunEnd":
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
