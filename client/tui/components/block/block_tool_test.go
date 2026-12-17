package block

import (
	"encoding/json"
	"strings"
	"testing"

	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"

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
	cmd := "git status --short client/tui/components/block/block_render.go client/tui/components/block/block_tool.go client/tui/components/block/block_tool_test.go client/tui/styles/colors.go client/tui/components/processing/processing_test.go"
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
	if !strings.Contains(clean, "\n  │ client/tui/components/block/block_tool.go") {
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

func TestSubmissionErrorsCollapseOnlyIdenticalNeighbors(t *testing.T) {
	sty := styles.DefaultStyles()
	blocks := make([]ContentBlock, 7)
	for i := range blocks {
		blocks[i] = ContentBlock{Type: BlockTool, ToolName: "task_submit", Content: "bad tools", IsError: true, Done: true}
	}
	blocks[0].Content = "unknown resume"
	render := func() string { return ansi.Strip(RenderLocalizedTools(blocks, 80, &sty, i18n.English)) }
	if raw := render(); !strings.Contains(raw, "×6") || strings.Count(raw, "bad tools") != 1 || !strings.Contains(raw, "unknown resume") {
		t.Fatal(raw)
	}
	for i := range blocks {
		blocks[i].FullOutput = true
	}
	if raw := render(); strings.Count(raw, "bad tools") != 6 {
		t.Fatal(raw)
	}
}

func TestSubmissionFailureGutters(t *testing.T) {
	sty := styles.DefaultStyles()
	calls := make([]ContentBlock, 7)
	for i := range calls {
		calls[i] = ContentBlock{Type: BlockTool, ToolName: "task_submit", ToolArgs: "分析工作区", Content: "required_tools must be an array of essential tool names", IsError: true, Done: true}
	}
	calls[0].Content = "open /home/user/.nekocode/subagents/task/session.json: no such file or directory"
	for _, width := range []int{28, 48, 80} {
		raw := ansi.Strip(RenderLocalizedTools(calls, width, &sty, i18n.Chinese))
		if strings.Contains(raw, "session.json") || !strings.Contains(raw, "派发失败 ×6") || strings.Count(raw, "  "+styles.ToolResult) != 2 {
			t.Fatal(raw)
		}
		for _, row := range strings.Split(raw, "\n") {
			if row != "" && (!strings.HasPrefix(row, "  ") || ansi.StringWidth(row) > width) {
				t.Fatal(row)
			}
		}
	}
	calls[0].FullOutput = true
	if !strings.Contains(ansi.Strip(RenderLocalizedTools(calls[:1], 100, &sty, i18n.Chinese)), "session.json") {
		t.Fatal("inspector lost raw error")
	}
}

func TestShellSummaryKeepsFailuresAndBoundaries(t *testing.T) {
	sty := styles.DefaultStyles()
	ok := ContentBlock{ToolName: "shell", ToolArgs: "echo hidden", Content: "private preview", Done: true}
	failed := ContentBlock{ToolName: "shell", ToolArgs: "go test", Content: "exit code 1", Done: true, IsError: true}
	other := ok
	other.SubID = "child"
	note := ok
	note.JevNote = "approval verdict"
	note.ToolArgs = "reviewed"
	note.Content = "approved"
	full := ok
	full.FullOutput = true
	full.ToolArgs = "inspected"
	full.Content = "full result"
	calls := FilterFinalBlocks([]ContentBlock{ok, failed, ok, {Type: BlockThought, Content: "hidden"}, ok, {ToolName: "read"}, ok, other, note, full})
	view := ansi.Strip(RenderConversationTools(calls, 80, &sty, i18n.English, true))
	if strings.Count(view, "Alt+T → Enter → p view activity") != 1 {
		t.Fatal(view)
	}
	if !strings.HasPrefix(view, "  "+styles.ToolSummary+" Shell") || !strings.Contains(view, "  "+styles.SubBullet+" Shell") {
		t.Fatalf("unexpected summary markers: %q", view)
	}
	for _, want := range []string{"5 calls", "1 failed", "approval verdict", "full result"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q:\n%s", want, view)
		}
	}
	if strings.Count(view, "1 call") != 1 || strings.Contains(view, "echo hidden") || strings.Contains(view, "private preview") {
		t.Fatal(view)
	}
	denied := failed
	denied.ShellFailure = ShellDenied
	denied.ToolArgs = "blocked"
	expanded := ansi.Strip(RenderConversationTools([]ContentBlock{failed, denied}, 80, &sty, i18n.English, false))
	if strings.Contains(view, "go test") || strings.Contains(view, "exit code 1") || !strings.Contains(expanded, "Failed go test") || !strings.Contains(expanded, "Denied blocked") || !strings.Contains(expanded, "exit code 1") {
		t.Fatalf("compact %q expanded %q", view, expanded)
	}
	narrow := ansi.Strip(RenderConversationTools(calls[:3], 24, &sty, i18n.Chinese, true))
	stats := ansi.Strip(RenderConversationTools(calls[:3], 36, &sty, i18n.Chinese, true))
	if strings.Contains(stats, "Alt+T") || !strings.Contains(stats, "1 失败") {
		t.Fatal(stats)
	}
	for _, line := range strings.Split(narrow, "\n") {
		if ansi.StringWidth(line) > 24 {
			t.Fatalf("overflow %q", line)
		}
	}
}

func TestCommandSummaryTracksManagedProcesses(t *testing.T) {
	sty := styles.DefaultStyles()
	launch := ContentBlock{ToolName: "shell", Content: "task: p\nstatus: running", Done: true}
	watch := ContentBlock{ToolName: "process", ToolAction: "watch", ToolArgs: "p", Done: true, Content: "task: p\nstatus: running\nreason: wait_timeout\noutput:\nstatus: failed"}
	wait := ContentBlock{ToolName: "process", ToolAction: "wait", ToolArgs: "p", Done: true, Content: "wait_timeout_ms exceeded the observation limit; capped\ntask: p\nstatus: done\nexit_code: 0"}
	failed := wait
	failed.Content = "task: p\nstatus: failed\nexit_code: 1"
	missing := wait
	missing.Content = "process not found"
	missing.IsError = true
	command := ContentBlock{ToolName: "shell", Done: true}
	check := func(want string, calls ...ContentBlock) {
		t.Helper()
		view := ansi.Strip(RenderConversationTools(FilterFinalBlocks(calls), 100, &sty, i18n.Chinese, true))
		if view != "  "+styles.ToolSummary+" "+want+"  Alt+T → Enter → p 查看执行过程" {
			t.Fatalf("want %q, got %q", want, view)
		}
	}
	check("Shell · 2 次调用", launch, watch, wait, command)
	check("Shell · 1 次调用 · 1 执行中", launch, watch, watch)
	check("Shell · 1 次调用 · 1 非零退出", launch, failed, failed)
	check("Process · 2 次观察", watch, wait)
	check("Process · 1 次观察 · 1 观察失败", missing)
	for action, label := range map[string]string{"list": "Listed", "stop": "Stopped"} {
		control := wait
		control.ToolAction = action
		view := ansi.Strip(RenderConversationTools([]ContentBlock{command, control, command}, 100, &sty, i18n.English, true))
		if !strings.Contains(view, label) || strings.Count(view, "1 call") != 2 {
			t.Fatal(view)
		}
	}
	detail := ansi.Strip(RenderLocalizedTools([]ContentBlock{launch, watch, wait}, 100, &sty, i18n.English))
	for _, want := range []string{"Ran", "Watched", "Waited", "exit_code: 0"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("missing %q: %q", want, detail)
		}
	}
}
