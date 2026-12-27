package block

import (
	"encoding/json"
	"strings"
	"testing"

	"nekocode/internal/i18n"
	"nekocode/tui/styles"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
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

func TestRenderEditPreviewUsesAccessibleDiffColors(t *testing.T) {
	sty := styles.DefaultStyles()
	got := renderToolContent(ContentBlock{
		Type:     BlockTool,
		ToolName: "edit",
		Content:  "[main.go#abc]\n 1:context line\n-2:old line\n+2:new line",
		Done:     true,
	}, 40, &sty)

	lines := strings.Split(got, "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 diff lines, got %d:\n%s", len(lines), got)
	}

	ctxFg := ansi.NewStyle().ForegroundColor(sty.Muted.GetForeground()).String()
	delFg := ansi.NewStyle().ForegroundColor(lipgloss.Color(styles.DiffDelFg)).String()
	addFg := ansi.NewStyle().ForegroundColor(lipgloss.Color(styles.DiffAddFg)).String()
	numFg := ansi.NewStyle().ForegroundColor(lipgloss.Color(styles.DiffLineNum)).String()
	delBg := ansi.NewStyle().BackgroundColor(lipgloss.Color(styles.DiffDelBg)).String()
	addBg := ansi.NewStyle().BackgroundColor(lipgloss.Color(styles.DiffAddBg)).String()

	if !strings.Contains(lines[0], numFg) || !strings.Contains(lines[0], ctxFg+"context line") {
		t.Fatalf("context line should restore muted foreground after line number:\n%q", lines[0])
	}
	if strings.Contains(lines[0], "\x1b[48;") {
		t.Fatalf("context line should not have diff background:\n%q", lines[0])
	}
	if !strings.Contains(lines[1], numFg) || !strings.Contains(lines[1], delFg+"old line") || !strings.Contains(lines[1], delBg) {
		t.Fatalf("deleted line missing expected diff foreground or subtle background:\n%q", lines[1])
	}
	if !strings.Contains(lines[2], numFg) || !strings.Contains(lines[2], addFg+"new line") || !strings.Contains(lines[2], addBg) {
		t.Fatalf("added line missing expected diff foreground or subtle background:\n%q", lines[2])
	}
}

func TestRenderEditPreviewUsesDistinctANSI256DiffBackgrounds(t *testing.T) {
	prev := styles.ColorProfile()
	t.Cleanup(func() { styles.SetColorProfile(prev) })

	styles.SetColorProfile(colorprofile.ANSI256)
	sty := styles.DefaultStyles()
	got := renderToolContent(ContentBlock{
		Type:     BlockTool,
		ToolName: "edit",
		Content:  "[main.go#abc]\n-2:old line\n+2:new line",
		Done:     true,
	}, 40, &sty)
	lines := strings.Split(got, "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 diff lines, got %d:\n%s", len(lines), got)
	}
	wantDelBg := ansi.NewStyle().BackgroundColor(lipgloss.Color("52")).String()
	wantAddBg := ansi.NewStyle().BackgroundColor(lipgloss.Color("22")).String()
	if !strings.Contains(lines[0], wantDelBg) {
		t.Fatalf("ANSI256 deleted line should use dark red background 52, got:\n%q", lines[0])
	}
	if !strings.Contains(lines[1], wantAddBg) {
		t.Fatalf("ANSI256 added line should use dark green background 22, got:\n%q", lines[1])
	}

	styles.SetColorProfile(colorprofile.ANSI)
	got16 := renderToolContent(ContentBlock{
		Type:     BlockTool,
		ToolName: "edit",
		Content:  "[main.go#abc]\n-2:old line\n+2:new line",
		Done:     true,
	}, 40, &sty)
	if strings.Contains(got16, "\x1b[48;") {
		t.Fatalf("16-color ANSI diff should omit background to avoid red-on-red:\n%q", got16)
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
	if strings.Count(view, "Alt+T view details") != 1 {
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
		if view != "  "+styles.ToolSummary+" "+want+"  Alt+T 查看详情" {
			t.Fatalf("want %q, got %q", want, view)
		}
	}
	check("Shell · 2 次调用", launch, watch, wait, command)
	check("Shell · 1 次调用 · 1 执行中", launch, watch, watch)
	check("Shell · 1 次调用 · 1 非零退出", launch, failed, failed)
	check("Process · 2 次观察", watch, wait)
	check("Process · 1 次观察 · 1 观察失败", missing)
	// process list/stop fold cleanly into the compact tool summary without splitting shell groups,
	// while expanded views still show Listed / Stopped.
	for action, label := range map[string]string{"list": "Listed", "stop": "Stopped"} {
		control := wait
		control.ToolAction = action
		compact := ansi.Strip(RenderConversationTools([]ContentBlock{command, control, command}, 100, &sty, i18n.English, true))
		if !strings.Contains(compact, "Shell · 2 calls") || strings.Contains(compact, label) {
			t.Fatalf("compact should fold process %s into shell summary: %q", action, compact)
		}
		expanded := ansi.Strip(RenderConversationTools([]ContentBlock{command, control, command}, 100, &sty, i18n.English, false))
		if !strings.Contains(expanded, label) {
			t.Fatalf("expanded should show %s: %q", label, expanded)
		}
	}
	detail := ansi.Strip(RenderLocalizedTools([]ContentBlock{launch, watch, wait}, 100, &sty, i18n.English))
	for _, want := range []string{"Ran", "Watched", "Waited", "exit_code: 0"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("missing %q: %q", want, detail)
		}
	}
	// A process finished or stopped after an intervening non-shell tool
	// must not remain marked running in the earlier summary row.
	intervening := ContentBlock{Type: BlockTool, ToolName: "read", ToolArgs: "a.go", Done: true}
	stop := ContentBlock{Type: BlockTool, ToolName: "process", ToolAction: "stop", ToolArgs: "p2", Done: true, Content: "process p2 stopped"}
	launch2 := ContentBlock{ToolName: "shell", Content: "task: p2\nstatus: running", Done: true}
	crossGroup := ansi.Strip(RenderConversationTools(FilterFinalBlocks([]ContentBlock{launch, launch2, intervening, wait, stop}), 100, &sty, i18n.Chinese, true))
	if strings.Contains(crossGroup, "执行中") {
		t.Fatalf("settled processes remained marked running: %q", crossGroup)
	}
	colored := RenderConversationTools(FilterFinalBlocks([]ContentBlock{launch, failed}), 100, &sty, i18n.Chinese, true)
	if !strings.Contains(colored, " · "+sty.Yellow.Render("1 非零退出")) {
		t.Fatalf("nonzero summary should be yellow: %q", colored)
	}
	truncatedDone := wait
	truncatedDone.Content = "[Tool output truncated. Full result: /tmp/result.txt. Search this file with grep or read line ranges before rerunning.]\n" + wait.Content
	check("Shell · 1 次调用", launch, truncatedDone)
}

func TestIncompleteSubtaskCardUsesYellowHeader(t *testing.T) {
	sty := styles.DefaultStyles()
	partial := ContentBlock{Type: BlockTool, ToolName: "子任务未完成", IsError: true, Done: true, Content: "step limit reached"}
	failed := ContentBlock{Type: BlockTool, ToolName: "子任务失败", IsError: true, Done: true, Content: "could not start"}
	partialView := RenderConversationTools([]ContentBlock{partial}, 80, &sty, i18n.Chinese, false)
	if !strings.Contains(partialView, sty.Yellow.Bold(true).Render("子任务未完成")) {
		t.Fatalf("incomplete subtask header should be yellow: %q", partialView)
	}
	failedView := RenderConversationTools([]ContentBlock{failed}, 80, &sty, i18n.Chinese, false)
	if !strings.Contains(failedView, sty.Red.Bold(true).Render("子任务失败")) {
		t.Fatalf("failed subtask header should stay red: %q", failedView)
	}
}

func TestCompactConversationFoldsToolErrorsAndSubtaskDetails(t *testing.T) {
	sty := styles.DefaultStyles()
	blocks := []ContentBlock{
		{Type: BlockTool, ToolName: "子任务未完成", ToolArgs: "修复前端", Content: "partial handoff", IsError: true, Done: true},
		{Type: BlockTool, ToolName: "shell", ToolArgs: "go test ./...", Done: true},
		{Type: BlockTool, ToolName: "worktree_op", Content: "tool not found: worktree_op", IsError: true, Done: true},
		{Type: BlockTool, ToolName: "edit", ToolArgs: "a.go", Content: "oldString not found", IsError: true, Done: true},
		{Type: BlockTool, ToolName: "write", ToolArgs: "b.go", Content: "denied by rule write", IsError: true, ErrorKind: "permission", Done: true},
		{Type: BlockTool, ToolName: "子任务失败", ToolArgs: "第 2 轮", Content: "API error (HTTP 429)", IsError: true, Done: true},
		{Type: BlockSubtaskSummary, Content: "完成 1 · 失败 1 · 未完成 1", Done: true},
	}
	colored := RenderConversationTools(blocks, 100, &sty, i18n.Chinese, true)
	plain := ansi.Strip(colored)
	for _, want := range []string{"工具 · Shell 1 · 1 拒绝 · 2 失败  Alt+T 查看详情", "子任务 完成 1 · 失败 1 · 未完成 1", "Ctrl+G 查看任务记录"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in:\n%s", want, plain)
		}
	}
	for _, unwanted := range []string{"worktree_op", "oldString not found", "HTTP 429", "子任务未完成", "子任务失败"} {
		if strings.Contains(plain, unwanted) {
			t.Fatalf("compact conversation leaked %q:\n%s", unwanted, plain)
		}
	}
	for _, wantColor := range []string{sty.Green.Render("完成 1"), sty.Red.Render("失败 1"), sty.Yellow.Render("未完成 1")} {
		if !strings.Contains(colored, wantColor) {
			t.Fatalf("subtask summary missing colored status %q in:\n%q", wantColor, colored)
		}
	}
	// Delivery failure stays visible even with a subtask summary row.
	delivery := ContentBlock{Type: BlockTool, ToolName: "子任务结果交付失败", Content: "delivery failed", IsError: true, Done: true}
	withDelivery := ansi.Strip(RenderConversationTools([]ContentBlock{delivery, blocks[len(blocks)-1]}, 100, &sty, i18n.Chinese, true))
	if !strings.Contains(withDelivery, "子任务结果交付失败") {
		t.Fatalf("subtask delivery failure was hidden:\n%s", withDelivery)
	}
}

func TestWorktreeApplyHiddenOnSuccessAndFoldedOnFailure(t *testing.T) {
	sty := styles.DefaultStyles()
	okApply := ContentBlock{Type: BlockTool, ToolName: "worktree_apply", ToolArgs: "task-1", Content: "Patch applied to the main working copy.", Done: true}
	failApply := ContentBlock{Type: BlockTool, ToolName: "worktree_apply", ToolArgs: "task-2", Content: "merge conflict", IsError: true, Done: true}
	final := FilterFinalBlocks([]ContentBlock{okApply, failApply})
	if len(final) != 1 || !final[0].IsError {
		t.Fatalf("expected only failed worktree_apply retained for summary, got %+v", final)
	}
	view := ansi.Strip(RenderConversationTools(final, 100, &sty, i18n.Chinese, true))
	if strings.Contains(view, "worktree_apply") || strings.Contains(view, "merge conflict") || !strings.Contains(view, "工具 · 1 失败") {
		t.Fatalf("failed worktree_apply should fold into tool summary:\n%s", view)
	}
}

func TestCompactConversationEnglishLocalization(t *testing.T) {
	sty := styles.DefaultStyles()
	blocks := []ContentBlock{
		{Type: BlockTool, ToolName: "shell", Done: true},
		{Type: BlockTool, ToolName: "worktree_op", IsError: true, Content: "not found", Done: true},
		{Type: BlockTool, ToolName: "write", IsError: true, ErrorKind: "permission", Content: "denied", Done: true},
		{Type: BlockSubtaskSummary, Content: "完成 1 · 失败 1 · 未完成 1", Done: true},
	}
	view := ansi.Strip(RenderConversationTools(blocks, 100, &sty, i18n.English, true))
	for _, want := range []string{"Tools · Shell 1 · 1 denied · 1 failed  Alt+T view details", "Subtasks Done 1 · Failed 1 · Unfinished 1", "Ctrl+G to view task history"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q in:\n%s", want, view)
		}
	}
	obsErr := ansi.Strip(RenderConversationTools([]ContentBlock{{Type: BlockTool, ToolName: "process", IsError: true, Done: true}}, 100, &sty, i18n.English, true))
	if !strings.Contains(obsErr, "1 observation error") || strings.Contains(obsErr, "1 observation errors") {
		t.Fatalf("singular observation error mismatch:\n%s", obsErr)
	}
	fullPartial := ansi.Strip(RenderConversationTools([]ContentBlock{
		{Type: BlockTool, ToolName: "子任务未完成", ToolArgs: "Fix UI · 第 2 轮", Content: "full body", IsError: true, FullOutput: true, Done: true},
	}, 100, &sty, i18n.English, false))
	if !strings.Contains(fullPartial, "Subtask incomplete") || !strings.Contains(fullPartial, "Fix UI · Attempt 2") || strings.Contains(fullPartial, "第 2 轮") {
		t.Fatalf("expanded subtask label not localized:\n%s", fullPartial)
	}
}

func TestCompactConversationSummarizesTaskBatchJSON(t *testing.T) {
	sty := styles.DefaultStyles()
	batch := ContentBlock{
		Type:     BlockTool,
		ToolName: "task_batch",
		ToolArgs: "builtin/explore · 2 items",
		Content:  `[{"id":"go-store","task_id":"t1","status":"completed","summary":"ok"},{"id":"fe-ui","task_id":"t2","status":"failed","summary":"err"}]`,
		Done:     true,
	}
	zh := ansi.Strip(RenderConversationTools([]ContentBlock{batch}, 100, &sty, i18n.Chinese, true))
	if !strings.Contains(zh, "子任务 完成 1 · 失败 1") || !strings.Contains(zh, "Ctrl+G 查看任务记录") || strings.Contains(zh, `"task_id"`) {
		t.Fatalf("task_batch JSON leaked in compact zh view:\n%s", zh)
	}
	en := ansi.Strip(RenderConversationTools([]ContentBlock{batch}, 100, &sty, i18n.English, true))
	if !strings.Contains(en, "Subtasks Done 1 · Failed 1") || !strings.Contains(en, "Ctrl+G to view task history") || strings.Contains(en, `"task_id"`) {
		t.Fatalf("task_batch JSON leaked in compact en view:\n%s", en)
	}
}
