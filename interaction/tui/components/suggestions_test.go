package components

import (
	"strings"
	"testing"

	"nekocode/interaction/tui/styles"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"

	"github.com/charmbracelet/x/ansi"
)

func TestMenuActionsShareOneLineAndSelectTheIntendedCommand(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	items := []protocol.CommandMenuItem{
		{Label: "reviewer", Tag: "已启用", Actions: []protocol.CommandMenuAction{{Label: "检查", Value: "/a2a check reviewer"}, {Label: "停用", Value: "/a2a disable reviewer"}}},
		{Label: "writer", Tag: "已停用", Actions: []protocol.CommandMenuAction{{Label: "启用", Value: "/a2a enable writer"}}},
	}
	s.OpenMenu("A2A", "", items)
	view := strings.Split(ansi.Strip(s.View(55)), "\n")
	if len(view) != s.Height() || !strings.Contains(view[1], "reviewer") || !strings.Contains(view[1], "已启用") ||
		!strings.Contains(view[1], "[检查]") || !strings.Contains(view[1], "停用") || !strings.Contains(view[2], "writer") {
		t.Fatalf("rows: %q", view)
	}
	if strings.Index(view[1], "[停用]") != strings.Index(view[2], "[启用]") {
		t.Fatalf("toggle actions are not aligned: %q", view)
	}
	s.CycleAction(1)
	for _, width := range []int{17, 24, 30, 32} {
		row := strings.Split(ansi.Strip(s.View(width)), "\n")[1]
		if ansi.StringWidth(row) > width || !strings.Contains(row, "reviewer") || !strings.Contains(row, "[停用]") {
			t.Fatalf("%d columns lost the selected agent or action: %q", width, row)
		}
		if width >= 30 && !strings.Contains(row, "已启用") {
			t.Fatalf("%d columns lost the agent state: %q", width, row)
		}
	}
	if item, ok := s.Accept(); !ok || !item.Submit || item.Value != "/a2a disable reviewer" {
		t.Fatalf("selected action: %+v", item)
	}
	s.OpenMenu("A2A", "", items)
	s.CycleAction(1)
	s.Cycle(1)
	if item, ok := s.Accept(); !ok || item.Value != "/a2a enable writer" {
		t.Fatalf("changed row: %+v", item)
	}
}

func TestSuggestionsSeparateSlashAndDollarCommands(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	commands := menuItems("/help", "/plugin", "$review", "$write")

	s.Refresh("/", commands)
	view := s.View(80)
	if !strings.Contains(view, "/help") || !strings.Contains(view, "/plugin") {
		t.Fatalf("slash suggestions missing slash commands:\n%s", view)
	}
	if strings.Contains(view, "$review") || strings.Contains(view, "$write") {
		t.Fatalf("slash suggestions should not include dynamic commands:\n%s", view)
	}

	s.Refresh("$", commands)
	view = s.View(80)
	if !strings.Contains(view, "$review") || !strings.Contains(view, "$write") {
		t.Fatalf("dollar suggestions missing dynamic commands:\n%s", view)
	}
	if strings.Contains(view, "/help") || strings.Contains(view, "/plugin") {
		t.Fatalf("dollar suggestions should not include slash commands:\n%s", view)
	}
}

func TestSuggestionsAcceptBareCommandNamesAsSlashCommands(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)

	s.Refresh("/h", menuItems("help"))

	if got, ok := s.Accept(); !ok || got.Value != "/help" {
		t.Fatalf("Accept() = %+v, %v, want /help", got, ok)
	}
}

func menuItems(values ...string) []controlruntime.CommandMenuItem {
	items := make([]controlruntime.CommandMenuItem, 0, len(values))
	for _, value := range values {
		items = append(items, controlruntime.CommandMenuItem{Value: value, Label: value})
	}
	return items
}

func TestSuggestionsRenderNestedMenuWithAlignedThemeRail(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	s.OpenMenu("Choose model", "", []controlruntime.CommandMenuItem{
		{Value: "/model fast", Label: "fast", Description: "openai / gpt-fast · current", Submit: true},
		{Value: "/model deep", Label: "deep-reasoner", Description: "anthropic / claude"},
	})

	view := s.View(72)
	for _, want := range []string{"Choose model · 2", styles.HeavyVert, "▸ fast", "gpt-fast", "↑↓ move", "esc close"} {
		if !strings.Contains(view, want) {
			t.Fatalf("menu missing %q:\n%s", want, view)
		}
	}
	if s.Height() != 5 {
		t.Fatalf("menu height = %d, want 5", s.Height())
	}
	if !strings.Contains(view, "\n\n") {
		t.Fatalf("menu lacks spacing before key hints:\n%s", view)
	}
}

func TestSuggestionsCycleWrapsNestedMenu(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	s.OpenMenu("Models", "", []controlruntime.CommandMenuItem{{Label: "one"}, {Label: "two"}})
	s.Cycle(-1)
	got, ok := s.Accept()
	if !ok || got.Label != "two" {
		t.Fatalf("wrapped selection = %+v, %v", got, ok)
	}
}

func TestSuggestionsRenderTagAfterStableLabelAndInlineFooter(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	s.OpenMenu("Sessions", "", []controlruntime.CommandMenuItem{{Key: "20261118T150405-123456789", Label: "20261118T150405-123456789", Tag: "认证修复", Description: "11-18 · 12 messages"}})
	view := ansi.Strip(s.ViewWithFooter(100, "tag › 新标签\nEnter 保存 · Esc 取消"))
	idAt, tagAt, footerAt := strings.Index(view, "20261118T150405-123456789"), strings.Index(view, "[认证修复]"), strings.Index(view, "tag ›")
	if idAt < 0 || tagAt <= idAt || footerAt <= tagAt {
		t.Fatalf("tag or footer not after ID:\n%s", view)
	}
	if strings.Contains(view, "enter select") {
		t.Fatal("editor retained select hints")
	}
	t.Log("\n" + view)
}

func TestSessionSuggestionsKeepActionsAndFitNarrowTerminal(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	s.OpenMenu("Sessions", "", []controlruntime.CommandMenuItem{
		{Key: "first", Label: "first", Current: true},
		{Key: "second", Label: "20261118T150405-123456789", Tag: "认证修复与登录检查"},
	})
	s.SetActionHint("r tag  d delete")
	s.Accept()
	s.Cycle(1)
	view := ansi.Strip(s.View(32))
	for _, want := range []string{"r tag  d delete", "↑↓  enter  esc", "[认证修复与登录…]"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "already current") || strings.Count(view, "✓") != 1 {
		t.Fatalf("stale status or duplicate marker:\n%s", view)
	}
	for _, width := range []int{1, 10, 16, 32, 80} {
		for _, line := range strings.Split(s.View(width), "\n") {
			if ansi.StringWidth(line) > width {
				t.Fatalf("line exceeds %d columns: %q", width, ansi.Strip(line))
			}
		}
	}
	t.Log("\n" + view)
}
