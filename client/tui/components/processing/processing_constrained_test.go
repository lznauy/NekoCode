package processing

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"nekocode/client/tui/components/block"
	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"
	"nekocode/protocol"
)

func TestSectionHeadingsFollowLanguageSwitch(t *testing.T) {
	sty := styles.DefaultStyles()
	p := NewProcessingItem(&sty)
	p.SetBlocks([]block.ContentBlock{{Type: block.BlockTool, ToolName: "read", Done: true}, {Type: block.BlockTool, ToolName: "edit", Done: true}})
	p.SetStreamText("hello", "hmm")
	p.SetTodos([]protocol.TodoItem{
		{Status: "in_progress", Content: "test"},
	}, "")
	p.UpdateCompaction(protocol.CompactionEvent{ID: "1", Status: protocol.CompactionCompleted})
	for _, lang := range []i18n.Language{i18n.Chinese, i18n.English, i18n.Chinese} {
		p.SetLanguage(lang)
		for _, view := range []string{p.Render(80), p.RenderWithin(80, 16)} {
			for _, title := range []string{lang.Text("工具调用", "Tool calls"), lang.Text("文件变更", "File changes"), lang.Text("输出", "Output"), lang.Text("思考", "Thinking"), lang.Text("待办", "Tasks"), lang.Text("上下文压缩", "Compaction")} {
				if !strings.Contains(ansi.Strip(view), "── "+title+" ") {
					t.Fatalf("%s view missing %q heading:\n%s", lang, title, ansi.Strip(view))
				}
			}
		}
	}
}

func TestConstrainedCardKeepsMainSections(t *testing.T) {
	sty := styles.DefaultStyles()
	p := NewProcessingItem(&sty)
	p.SetStatusText("Running go test")
	p.SetBlocks([]block.ContentBlock{{Type: block.BlockTool, ToolName: "read", ToolArgs: "main.go", Done: true}, {Type: block.BlockTool, ToolName: "edit", ToolArgs: "main.go", Content: "updated", Done: true}})
	p.SetStreamText("正在验证修改", "核对工具结果")
	p.SetTodos([]protocol.TodoItem{
		{Status: "in_progress", Content: "验证接口"},
	}, "")
	if p.RenderWithin(80, 100) != p.Render(80) {
		t.Fatal("unconstrained detail differs from the main card")
	}
	for _, height := range []int{30, 15, 11, 8, 4, 2} {
		view := p.RenderWithin(80, height)
		if len(strings.Split(view, "\n")) > height {
			t.Fatalf("card exceeds %d rows", height)
		}
		for _, line := range strings.Split(view, "\n") {
			if ansi.StringWidth(line) > 80 {
				t.Fatal("card exceeds width")
			}
		}
		plain := ansi.Strip(view)
		if !strings.Contains(plain, "Running go test") {
			t.Fatal("constrained card lost execution status")
		}
		if height >= 11 {
			for _, section := range []string{"Tool calls", "File changes", "Tasks", "Output", "Thinking"} {
				if !strings.Contains(plain, section) {
					t.Fatalf("lost %s at height %d: %s", section, height, plain)
				}
			}
		}
	}
	p.SetStreamText("new result", "new evidence")
	if view := ansi.Strip(p.RenderWithin(80, 11)); !strings.Contains(view, "new result") || !strings.Contains(view, "new evidence") {
		t.Fatal("bounded render cache retained old text")
	}
}

func TestDisplayTextFiltersOnlyPresentationNoise(t *testing.T) {
	for _, text := range []string{".", "...", ".\n...\n ", "   "} {
		if DisplayText(text) != "" {
			t.Fatalf("noise remained: %q", text)
		}
	}
	for _, text := range []string{"v1.2", "fmt.Println(\".\")", ".NET", "正常进度", "```go\nfmt.Println(\".\")\n```", "first paragraph\n\nsecond paragraph"} {
		if DisplayText(text) != text {
			t.Fatalf("meaningful text removed: %q", text)
		}
	}
}

func TestBlockedTodoKeepsWarningStyleInBothLayouts(t *testing.T) {
	sty := styles.DefaultStyles()
	p := NewProcessingItem(&sty)
	const detail = "切换系统（需要 sudo 密码）"
	p.SetTodos([]protocol.TodoItem{{Status: "completed", Content: "验证配置"}, {Status: "blocked", Content: detail}}, "")
	want := sty.Red.Bold(true).Render("!") + " " + sty.Red.Render(detail)
	for _, view := range []string{p.Render(80), p.RenderWithin(80, 5)} {
		if !strings.Contains(view, want) {
			t.Fatalf("blocked todo lost its warning style: %q", view)
		}
		if !strings.Contains(ansi.Strip(view), "! "+detail) {
			t.Fatalf("blocked todo lost its plain-text marker: %s", view)
		}
	}
}

func TestLongBlockedTodoWrapsUnderTaskText(t *testing.T) {
	sty := styles.DefaultStyles()
	p := NewProcessingItem(&sty)
	p.SetTodos([]protocol.TodoItem{
		{Status: "blocked", Content: "验证配置 missing credentials for deployment\n请检查配置"},
	}, "")
	for _, width := range []int{28, 40} {
		rows := strings.Split(strings.TrimRight(p.renderTodos(width-4, false), "\n"), "\n")
		if len(rows) < 4 || !strings.HasPrefix(ansi.Strip(rows[2]), "  ! ") {
			t.Fatalf("missing wrapped task: %q", rows)
		}
		for _, row := range rows[3:] {
			plain := ansi.Strip(row)
			if !strings.HasPrefix(plain, "    ") || ansi.StringWidth(row) > width-4 || !strings.Contains(row, sty.Red.Render(strings.TrimSpace(plain))) {
				t.Fatalf("bad continuation at width %d: %q", width, row)
			}
		}
		for _, row := range strings.Split(p.RenderWithin(width, 5), "\n") {
			if ansi.StringWidth(row) > width {
				t.Fatalf("compact row overflow: %q", row)
			}
		}
		if view := ansi.Strip(p.RenderWithin(width, 5)); !strings.Contains(view, "! 验证") {
			t.Fatalf("compact view lost the blocked task: %s", view)
		}
	}
}

func TestTodoRowsKeepOneBlockerExplanation(t *testing.T) {
	const title = "切换系统使改动生效（需 sudo 密码，本会话无法完成，需用户交互式执行 nh os switch .#physical）"
	const reason = "nh os switch 内部 sudo 需要密码，非交互会话无 TTY 无法输入；sudo 被沙箱规则阻止。需用户在自己的终端执行。"
	for _, tc := range []struct{ title, reason, want string }{
		{title, reason, title + " — sudo 被沙箱规则阻止"},
		{"Deploy (CI offline)", "CI offline", "Deploy (CI offline)"},
		{"Switch (sudo password required)", "sudo requires a password in this terminal", "Switch (sudo password required)"},
		{"Deploy (staging)", "CI offline", "Deploy (staging)（CI offline）"},
		{"Deploy", "CI offline", "Deploy（CI offline）"},
		{"Deploy (sudo password required)", "sudo requires a password; disk full", "Deploy (sudo password required) — disk full"},
		{"Deploy (sudo password required)", "Disk full", "Deploy (sudo password required)（Disk full）"},
		{"Deploy", "", "Deploy"},
	} {
		item := protocol.TodoItem{Status: "blocked", Content: tc.title, Reason: tc.reason}
		if got := todoRowText(item); got != tc.want {
			t.Errorf("row for %q = %q, want %q", tc.title, got, tc.want)
		}
	}
}

func TestTodoContinuationKeepsTaskStyleAndIndent(t *testing.T) {
	sty := styles.DefaultStyles()
	p := NewProcessingItem(&sty)
	p.SetTodos([]protocol.TodoItem{{Status: "in_progress", Content: "verify build\n! sample\nTasks 9/9\n✓ still text"}}, "")
	for _, lang := range []i18n.Language{i18n.Chinese, i18n.English} {
		p.SetLanguage(lang)
		full := p.renderTodos(40, false)
		if !strings.Contains(ansi.Strip(full), lang.Text("待办 0/1", "Tasks 0/1")) {
			t.Fatal(full)
		}
		for _, literal := range []string{"! sample", "Tasks 9/9", "✓ still text"} {
			if !strings.Contains(full, "\n    "+sty.Teal.Render(literal)+"\n") {
				t.Fatalf("incorrect continuation %q in %q", literal, full)
			}
		}
		if compact := ansi.Strip(p.renderTodos(40, true)); !strings.Contains(compact, "▸ verify build ! sample Tasks 9/9 ✓ still text") {
			t.Fatalf("compact view split one task into multiple rows: %s", compact)
		}
	}
	p.Clear()
	if got := p.renderTodos(40, false); got != "" {
		t.Fatalf("stale plan after reset: %s", got)
	}
}
