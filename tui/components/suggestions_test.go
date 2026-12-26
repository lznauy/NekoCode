package components

import (
	"strings"
	"testing"

	"nekocode/internal/i18n"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/tui/styles"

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
	s.OpenMenu("A2A", "", items)
	s.CycleAction(1)
	s.SetStatusHint("reviewer status")
	s.SelectValue("writer")
	if item, ok := s.Choice(); !ok || item.Value != "/a2a enable writer" || s.statusHint != "" {
		t.Fatalf("direct selection kept previous action or status: %+v, %q", item, s.statusHint)
	}
}

func TestMenuRefreshPreservesCommandAcrossReorderingAndTranslation(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	s.OpenMenu("Menu", "", []protocol.CommandMenuItem{
		{Value: "/im connect", Label: "Connect"},
		{Value: "/im disconnect", Label: "Disconnect"},
	})
	s.Cycle(1)
	s.RefreshMenu("菜单", "", []protocol.CommandMenuItem{
		{Value: "/im disconnect", Label: "断开"},
		{Value: "/im connect", Label: "连接"},
	})
	if item, ok := s.Choice(); !ok || item.Value != "/im disconnect" {
		t.Fatalf("refresh changed the selected command to %+v", item)
	}
	s.SetStatusHint("disconnect failed")
	s.RefreshMenu("菜单", "", []protocol.CommandMenuItem{{Value: "/im connect", Label: "连接"}})
	if s.statusHint != "" {
		t.Fatalf("new selection retained the removed row's message: %q", s.statusHint)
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
	s.Language = "zh"
	s.OpenMenu("Choose model", "", []controlruntime.CommandMenuItem{
		{Value: "/model fast", Label: "fast", Description: "openai / gpt-fast · current", Submit: true},
		{Value: "/model deep", Label: "deep-reasoner", Description: "anthropic / claude"},
	})

	view := s.View(72)
	for _, want := range []string{"Choose model · 2", styles.HeavyVert, "▸ fast", "gpt-fast", "↑↓ 移动", "Esc 关闭"} {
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
	if strings.Contains(view, "Enter 选择") {
		t.Fatal("editor retained select hints")
	}
	t.Log("\n" + view)
}

func TestSessionSuggestionsKeepActionsAndFitNarrowTerminal(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	s.Language = "zh"
	s.OpenMenu("Sessions", "", []controlruntime.CommandMenuItem{
		{Key: "first", Label: "first", Current: true},
		{Key: "second", Label: "20261118T150405-123456789", Tag: "认证修复与登录检查"},
	})
	s.SetActionHint("r tag  d delete")
	s.Accept()
	s.Cycle(1)
	view := ansi.Strip(s.View(32))
	for _, want := range []string{"r tag  d delete", "↑↓  Enter  Esc", "[认证修复与登录…]"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "已是当前选项") || strings.Count(view, "✓") != 1 {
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

func TestNarrowCommandMenuShowsExitKey(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	s.OpenMenu("Commands", "", menuItems("/help"))
	for _, lang := range []i18n.Language{"en", "zh"} {
		s.Language = lang
		view := strings.Split(ansi.Strip(s.View(24)), "\n")
		if hint := view[len(view)-1]; !strings.Contains(hint, "Esc") || ansi.StringWidth(hint) > 24 {
			t.Fatalf("%s hints: %q", lang, hint)
		}
	}
}

func TestLongSkillDescriptionsStayInTheirColumnWhenSelected(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	s.OpenMenu("技能", "", []controlruntime.CommandMenuItem{
		{Label: "诊断", Description: strings.Repeat("检查代码。", 40)},
		{Label: "open-code-review", Description: strings.Repeat("Review code changes. ", 20)},
	})
	for _, width := range []int{40, 155} {
		for _, name := range []string{"诊断", "open-code-review"} {
			s.SelectValue(name)
			lines := strings.Split(ansi.Strip(s.View(width)), "\n")
			if len(lines) != s.Height() || lines[len(lines)-2] != "" {
				t.Fatalf("%d columns, selected %q: unexpected footer or height: %q", width, name, lines)
			}
			column := -1
			for i, start := range []string{"检查代码", "Review code"} {
				row := lines[i+1]
				prefix, _, ok := strings.Cut(row, start)
				if !ok || !strings.HasSuffix(row, "…") || ansi.StringWidth(row) > width {
					t.Fatalf("%d columns, selected %q: expected inline preview in %q", width, name, row)
				}
				if col := ansi.StringWidth(prefix); column < 0 {
					column = col
				} else if col != column {
					t.Fatalf("description columns differ: %d and %d", column, col)
				}
			}
		}
	}
}

func TestSuggestionDetailAndStatusShareReservedRow(t *testing.T) {
	sty := styles.DefaultStyles()
	for _, lang := range []i18n.Language{"en", "zh"} {
		s := NewSuggestions(&sty)
		s.Language = lang
		items := menuItems("/one", "/two", "/three", "/four", "/five", "/six", "/seven")
		item := &items[6]
		item.Key = "agent"
		item.Description = lang.Text("检查连接并查看任务", "Inspect task history")
		item.Actions = []protocol.CommandMenuAction{{Label: "Check"}, {Label: "Disable"}}
		s.OpenMenu("Agents", "", items)
		s.Cycle(-1)
		for _, width := range []int{24, 32, 80} {
			lines := strings.Split(ansi.Strip(s.View(width)), "\n")
			if len(lines) != s.Height() || !strings.Contains(lines[0], "7/7") {
				t.Fatalf("%d columns: unexpected layout %q", width, lines)
			}
			preview := lines[len(lines)-2]
			if width == 80 {
				if preview != "" || !strings.Contains(lines[len(lines)-3], item.Description) {
					t.Fatalf("wide row lost its inline description: %q", lines)
				}
			} else if preview != item.Description {
				t.Fatalf("%d columns: selected description = %q", width, preview)
			}
		}
		s.SetStatusHint("Check failed\nretry later")
		lines := strings.Split(ansi.Strip(s.View(24)), "\n")
		if len(lines) != s.Height() || lines[len(lines)-2] != "Check failed retry later" ||
			!strings.Contains(lines[len(lines)-1], "←→") || !strings.Contains(lines[len(lines)-1], "Esc") {
			t.Fatalf("status displaced navigation: %q", lines)
		}
		s.Cycle(1)
		if view := ansi.Strip(s.View(24)); !strings.Contains(view, "1/7") || strings.Contains(view, "retry later") {
			t.Fatalf("stale status after moving focus:\n%s", view)
		}
	}
}

func TestPartialSlashHintExplainsLiteralSubmission(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	s.Language = i18n.Chinese
	s.Refresh("/se", menuItems("/sessions"))
	for _, width := range []int{32, 80} {
		view := ansi.Strip(s.View(width))
		if !strings.Contains(view, "补全") || !strings.Contains(view, "原文") {
			t.Fatalf("width %d: %s", width, view)
		}
	}
}

func TestMenuActionsRespectCurrentEffortAndSwitchInOneStep(t *testing.T) {
	sty := styles.DefaultStyles()
	s := NewSuggestions(&sty)
	s.Language = i18n.Chinese
	items := []protocol.CommandMenuItem{
		{
			Value:       "/model claude",
			Label:       "claude",
			Description: "anthropic / claude-sonnet-4-6",
			Submit:      true,
			Current:     true,
			Actions: []protocol.CommandMenuAction{
				{Label: "自动", Value: "/model claude auto"},
				{Label: "低", Value: "/model claude low"},
				{Label: "高", Value: "/model claude high", Current: true},
			},
		},
		{
			Value:       "/model gpt",
			Label:       "gpt",
			Description: "openai / gpt-5.4",
			Submit:      true,
			Actions: []protocol.CommandMenuAction{
				{Label: "自动", Value: "/model gpt auto"},
				{Label: "低", Value: "/model gpt low", Current: true},
				{Label: "高", Value: "/model gpt high"},
			},
		},
	}

	s.OpenMenu("选择模型", "", items)
	view := ansi.Strip(s.View(80))
	if !strings.Contains(view, "✓") || !strings.Contains(view, "[高]") {
		t.Fatalf("expected active model check mark and preselected effort:\n%s", view)
	}
	if _, ok := s.Accept(); ok {
		t.Fatal("Accept() should refuse active model with active effort")
	}
	if !strings.Contains(ansi.Strip(s.View(80)), "已是当前选项") {
		t.Fatalf("missing already current hint:\n%s", ansi.Strip(s.View(80)))
	}

	// Narrow terminal keeps unselected rows showing their current effort.
	narrow := strings.Split(ansi.Strip(s.View(22)), "\n")
	if !strings.Contains(narrow[1], "[高]") || !strings.Contains(narrow[2], "低") {
		t.Fatalf("narrow view lost active efforts: %q", narrow)
	}

	// Switching effort on the active model clears the hint and submits.
	if !s.CycleAction(-1) {
		t.Fatal("CycleAction(-1) failed")
	}
	if strings.Contains(ansi.Strip(s.View(80)), "已是当前选项") {
		t.Fatal("CycleAction did not clear status hint")
	}
	got, ok := s.Accept()
	if !ok || !got.Submit || got.Value != "/model claude low" {
		t.Fatalf("Accept() on active model new effort = %+v, %v", got, ok)
	}

	// Moving to an inactive model preselects its saved effort and allows switching.
	s.OpenMenu("选择模型", "", items)
	s.Cycle(1)
	if !strings.Contains(ansi.Strip(s.View(80)), "[低]") {
		t.Fatalf("inactive model did not preselect its current effort:\n%s", ansi.Strip(s.View(80)))
	}
	got, ok = s.Accept()
	if !ok || !got.Submit || got.Value != "/model gpt low" {
		t.Fatalf("Accept() on inactive model = %+v, %v", got, ok)
	}
}
