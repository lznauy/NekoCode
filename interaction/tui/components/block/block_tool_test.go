package block

import (
	"encoding/json"
	"strings"
	"testing"

	"nekocode/interaction/tui/styles"
	"nekocode/util/i18n"

	"github.com/charmbracelet/x/ansi"
)

func TestRenderWriteDiffSkipsHeader(t *testing.T) {
	sty := styles.DefaultStyles()
	got := renderToolContent(ContentBlock{
		Type:     BlockTool,
		ToolName: "write",
		Content:  "[write /tmp/file.go]\n+1:package main\n",
		Done:     true,
	}, 80, &sty)

	if strings.Contains(got, "[write /tmp/file.go]") {
		t.Fatalf("write diff header should not render:\n%s", got)
	}
	if !strings.Contains(got, "package main") {
		t.Fatalf("write diff content should render:\n%s", got)
	}
}

func TestDiffToolIsPersistent(t *testing.T) {
	if !IsPersistent("diff") {
		t.Fatal("diff should be persistent")
	}
}

func TestRenderToolsSeparatesMultipleToolBlocks(t *testing.T) {
	sty := styles.DefaultStyles()
	got := RenderTools([]ContentBlock{
		{Type: BlockTool, ToolName: "shell", ToolArgs: "go test", Done: true},
		{Type: BlockTool, ToolName: "shell", ToolArgs: "go vet", Done: true},
	}, 80, &sty)

	if !strings.Contains(got, "\n\n") {
		t.Fatalf("tool blocks should be separated by a blank line:\n%s", got)
	}
}

func TestShellDetailWrapsLongCommand(t *testing.T) {
	sty := styles.DefaultStyles()
	cmd := "git status --short interaction/tui/components/block/block_render.go interaction/tui/components/block/block_tool.go interaction/tui/components/block/block_tool_test.go interaction/tui/styles/colors.go interaction/tui/components/processing/processing_test.go"
	got := renderToolLine(ContentBlock{
		Type:       BlockTool,
		ToolName:   "shell",
		ToolArgs:   cmd,
		FullOutput: true,
		Done:       true,
	}, 96, &sty, i18n.English)
	clean := ansi.Strip(got)

	if strings.Contains(clean, "…") {
		t.Fatalf("long command should wrap instead of truncate:\n%s", got)
	}
	if !strings.Contains(clean, "Ran git status --short") {
		t.Fatalf("shell tool should render as Ran with command:\n%s", got)
	}
	if !strings.Contains(clean, "processing_test.go") {
		t.Fatalf("wrapped command should keep the tail:\n%s", got)
	}
	if !strings.Contains(clean, "\n  ") {
		t.Fatalf("long command should render continuation lines:\n%s", got)
	}
	if strings.Contains(clean, "\n  │  ") {
		t.Fatalf("continuation lines should use one space after the rail:\n%s", clean)
	}
	if !strings.Contains(clean, "\n  │ interaction/tui/components/block/block_tool.go") {
		t.Fatalf("continuation line should align with one space after rail:\n%s", clean)
	}
	for _, line := range strings.Split(got, "\n") {
		if w := ansi.StringWidth(line); w > 96 {
			t.Fatalf("rendered line width = %d, want <= 96:\n%s", w, got)
		}
	}
}

func TestShellDetailPrefixesMultilineCommand(t *testing.T) {
	sty := styles.DefaultStyles()
	cmd := "echo one\necho two\necho three"
	got := renderToolLine(ContentBlock{
		Type:       BlockTool,
		ToolName:   "shell",
		ToolArgs:   cmd,
		FullOutput: true,
		Content:    "one\ntwo\nthree",
		Done:       true,
	}, 80, &sty, i18n.English)
	clean := ansi.Strip(got)

	if !strings.HasPrefix(clean, "  ╭ Ran echo one") {
		t.Fatalf("first command line should stay in the header:\n%s", clean)
	}
	if !strings.Contains(clean, "\n  │ echo two") || !strings.Contains(clean, "\n  │ echo three") {
		t.Fatalf("multiline command continuation should use the command rail:\n%s", clean)
	}
	if strings.Contains(clean, "\necho two") || strings.Contains(clean, "\necho three") {
		t.Fatalf("multiline command should not render as raw unindented lines:\n%s", clean)
	}
	if !strings.Contains(clean, "\n  ╰─ one") {
		t.Fatalf("tool output should remain one space deeper than command continuations:\n%s", clean)
	}
}

func TestRenderToolSummaryIsBrighterThanOutput(t *testing.T) {
	sty := styles.DefaultStyles()
	if got, want := renderSummary("go test ./...", &sty), sty.Base.Render("go test ./..."); got != want {
		t.Fatalf("tool summary style = %q, want base text style %q", got, want)
	}
	if got, muted := renderSummary("go test ./...", &sty), sty.Muted.Render("go test ./..."); got == muted {
		t.Fatal("tool summary should not use the muted output style")
	}
}

func TestShellPreviewFitsFourRows(t *testing.T) {
	sty := styles.DefaultStyles()
	call := ContentBlock{Type: BlockTool, ToolName: "shell", Done: true,
		ToolArgs: "git status --short | " + strings.Repeat("界", 80) + "\necho done",
		Content:  " M one.go\r\n M two.go\r\nthree\nfour\nfive\nsix\nseven\n"}
	render := func(width int, language i18n.Language) []string {
		t.Helper()
		view := ansi.Strip(RenderLocalizedTools([]ContentBlock{call}, width, &sty, language))
		lines := strings.Split(view, "\n")
		if len(lines) > 4 {
			t.Fatalf("unbounded preview:\n%s", view)
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > width {
				t.Fatalf("preview exceeds %d columns: %q", width, line)
			}
		}
		return lines
	}
	lines := render(40, i18n.Chinese)
	if len(lines) != 4 || !strings.HasSuffix(lines[0], "…") || !strings.Contains(lines[1], "╰─  M one.go") ||
		!strings.Contains(lines[2], " M two.go") || !strings.Contains(lines[3], "省略 5 行") {
		t.Fatalf("unexpected compact output: %q", lines)
	}
	call.IsError = true
	call.JevNote = "approval\ngiven"
	lines = render(25, i18n.English)
	if len(lines) != 4 || !strings.Contains(lines[1], "approval given") || !strings.Contains(lines[2], "6 lines omitted") || !strings.Contains(lines[3], "seven") {
		t.Fatalf("missing note or final error: %q", lines)
	}
	call.JevNote, call.Content = "", ""
	if lines = render(20, i18n.Chinese); len(lines) != 1 {
		t.Fatalf("empty output added rows: %q", lines)
	}
}

func TestShellCommandPreviewUsesAvailableColumns(t *testing.T) {
	sty := styles.DefaultStyles()
	cmd := "cd /home/lznauy/precode/NekoCode && git status --short && echo '---BRANCH---' && git branch --show-current\r\ngit log --oneline -5 # 中文"
	args, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		t.Fatal(err)
	}
	call := NewTool("shell", "status", string(args))
	want := strings.ReplaceAll(cmd, "\r\n", " ↵ ")
	exact := ansi.StringWidth("  ╭ Ran " + want)
	for _, width := range []int{exact, exact - 1, 48, exact + 20} {
		view := ansi.Strip(RenderTools([]ContentBlock{call}, width, &sty))
		if width >= exact {
			if !strings.HasSuffix(view, want) {
				t.Fatalf("command clipped with %d columns: %q", width, view)
			}
		} else if !strings.HasSuffix(view, "…") || ansi.StringWidth(view) > width || ansi.StringWidth(view) < width-1 {
			t.Fatalf("unexpected clipping at %d columns: %q", width, view)
		}
	}
}

func TestToolRailKeepsAgentColor(t *testing.T) {
	sty := styles.DefaultStyles()
	for _, owner := range []string{"", "child"} {
		call := ContentBlock{SubID: owner, SubColor: 1, ToolName: "shell", ToolArgs: "echo one\necho two", Content: "one\ntwo", Done: true, FullOutput: true}
		view := renderToolLine(call, 60, &sty, i18n.English)
		start, color := styles.BulletForBlock(owner, call.SubColor, sty.Teal)
		for _, glyph := range []string{start, styles.Vertical, styles.ToolResult} {
			if !strings.Contains(view, toolIndent+color.Render(glyph)+" ") {
				t.Fatalf("connector %q has the wrong color for %q: %q", glyph, owner, view)
			}
		}
	}
}

func TestRenderToolOutputUsesCornerConnector(t *testing.T) {
	sty := styles.DefaultStyles()
	got := renderToolLine(ContentBlock{
		Type:     BlockTool,
		ToolName: "shell",
		ToolArgs: `echo "hello" && date`,
		Content:  "hello\nFri Jul  3 00:41:48 CST 2026",
		Done:     true,
	}, 80, &sty, i18n.English)
	clean := ansi.Strip(got)

	if !strings.Contains(clean, "\n  ╰─ hello") {
		t.Fatalf("shell output should start with a corner connector:\n%s", clean)
	}
	if strings.Contains(clean, "\n  │  hello") || strings.Contains(clean, "\n  │  Fri") {
		t.Fatalf("shell output should not use a vertical rail:\n%s", clean)
	}

	got = renderToolLine(ContentBlock{
		Type:     BlockTool,
		ToolName: "write",
		ToolArgs: "/tmp/report.json",
		Content:  "(wrote 1234 bytes)",
		Done:     true,
	}, 80, &sty, i18n.English)
	clean = ansi.Strip(got)
	if !strings.Contains(clean, "\n  ╰─ (wrote 1234 bytes)") {
		t.Fatalf("write output should use the same corner connector:\n%s", clean)
	}
	if strings.Contains(clean, "\n  │  (wrote 1234 bytes)") {
		t.Fatalf("write output should not use a vertical rail:\n%s", clean)
	}
}

func TestRenderToolLineDoesNotShowCollapseToggle(t *testing.T) {
	sty := styles.DefaultStyles()
	got := renderToolLine(ContentBlock{
		Type:     BlockTool,
		ToolName: "shell",
		ToolArgs: "echo hello",
		Content:  "hello",
		Done:     true,
	}, 80, &sty, i18n.English)
	clean := ansi.Strip(got)

	if strings.Contains(clean, "▾") || strings.Contains(clean, "▸") {
		t.Fatalf("tool render should not show collapse toggles:\n%s", clean)
	}
}

func TestRenderProcessListUsesActionWording(t *testing.T) {
	sty := styles.DefaultStyles()
	got := renderToolLine(ContentBlock{
		Type:       BlockTool,
		ToolName:   "process",
		ToolAction: "list",
		ToolArgs:   "managed processes",
		Content:    "(no managed processes)",
		Done:       true,
	}, 80, &sty, i18n.English)
	clean := ansi.Strip(got)

	if strings.Contains(clean, "Ran") {
		t.Fatalf("process list should not render as Ran:\n%s", clean)
	}
	if !strings.Contains(clean, "Listed managed processes") {
		t.Fatalf("process list should describe the action:\n%s", clean)
	}
	if !strings.Contains(clean, "No managed processes") {
		t.Fatalf("empty process list should be user-facing:\n%s", clean)
	}
}

func TestFilterFinalBlocksRetainsShellAndBatchResults(t *testing.T) {
	got := FilterFinalBlocks([]ContentBlock{{Type: BlockTool, ToolName: "shell"}, {Type: BlockTool, ToolName: "task_batch"}, {Type: BlockTool, ToolName: "read"}})
	if len(got) != 2 || got[0].ToolName != "shell" || got[1].ToolName != "task_batch" {
		t.Fatalf("final blocks: %+v", got)
	}
}
