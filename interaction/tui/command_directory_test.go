package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"nekocode/interaction/connect"
	rt "nekocode/runtime"
	"nekocode/util/i18n"
)

func TestIMMenuRoutesSelectedActions(t *testing.T) {
	for _, state := range []chatState{stateReady, stateProcessing} {
		for _, path := range [][]string{
			{"/im connect", "/im connect telegram", "/im connect telegram connect"},
			{"/im disconnect", "/im disconnect telegram"},
		} {
			bot := &busyLocalFakeBot{commandFakeBot: commandFakeBot{
				commands: []string{"/im"},
				menus: map[string]rt.CommandMenu{
					"/im":                  {Title: "Messaging channels", Items: []rt.CommandMenuItem{{Value: "/im connect"}, {Value: "/im disconnect"}}},
					"/im connect":          {Items: []rt.CommandMenuItem{{Value: "/im connect telegram", Label: "Telegram"}}},
					"/im connect telegram": {Items: []rt.CommandMenuItem{{Value: "/im connect telegram connect", Label: "Connect", Submit: true}}},
					"/im disconnect":       {Items: []rt.CommandMenuItem{{Value: "/im disconnect telegram", Label: "Telegram", Submit: true}}},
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
			if m.browsePage != "/im" {
				t.Fatal("did not open IM picker")
			}
			m.Suggestions.SelectValue(path[0])
			enter()
			if m.Input.Value() != path[0] {
				t.Fatalf("composer left IM: %q", m.Input.Value())
			}
			m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
			if m.browsePage != "/im" || m.Input.Value() != "/im" || !m.Suggestions.IsMenu() {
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
	menus := map[string]rt.CommandMenu{
		"/im":                       {Title: "Messaging channels", Items: []rt.CommandMenuItem{{Value: "/im connect"}, {Value: "/im disconnect"}}},
		"/im connect":               {Title: "Choose connector", Empty: "No connectors registered", Items: []rt.CommandMenuItem{{Value: "/im connect feishu", Label: "feishu", Description: "registered"}}},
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
			commands: []string{"/index"}, menus: map[string]rt.CommandMenu{
				"/index": {Items: []rt.CommandMenuItem{{Value: "/index status", Label: "Status", Submit: true}}},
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
		if len(bot.executed) != 1 || bot.executed[0] != "/index status" || m.panel == nil || m.panel.title != path {
			t.Fatalf("typed=%v: executed %v, panel %+v", typed, bot.executed, m.panel)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		if m.Input.Value() != "/index" || m.browsePage != "/index" {
			t.Fatal(m.Input.Value(), m.browsePage)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		if m.Suggestions.Visible() || m.Input.Value() != "" {
			t.Fatal(m.Input.Value(), m.browsePage)
		}
	}
}
