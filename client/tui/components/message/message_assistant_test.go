package message

import (
	"strings"
	"testing"

	"nekocode/client/tui/components/block"
	"nekocode/client/tui/styles"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestAssistantMessagePreservesToolBlockIndentation(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewAssistantMessageItem(&sty, "This is a long assistant sentence that should wrap without inheriting tool indentation in the final message body.")
	m.SetBlocks([]block.ContentBlock{{
		Type:     block.BlockTool,
		ToolName: "shell",
		ToolArgs: `echo "hello" && date`,
		Content:  "hello\nFri Jul  3 00:41:48 CST 2026",
		Done:     true,
	}})

	clean := ansi.Strip(m.Render(100))
	if strings.Contains(clean, "Assistant") || strings.Contains(clean, "▐") {
		t.Fatalf("assistant message should not render a label or left rail:\n%s", clean)
	}
	if !strings.Contains(clean, "────────────") {
		t.Fatalf("assistant message should start with a separator:\n%s", clean)
	}
	if !strings.Contains(clean, "\n  ╭ Ran") {
		t.Fatalf("assistant tool header should preserve inner indentation:\n%s", clean)
	}
	if !strings.Contains(clean, "\n  ╰─ hello") {
		t.Fatalf("assistant shell output connector should stay under Ran:\n%s", clean)
	}
	if strings.Contains(clean, "\n╰─ hello") || strings.Contains(clean, "\n│") {
		t.Fatalf("assistant render stripped tool indentation:\n%s", clean)
	}
	if !strings.Contains(clean, "\n  • This is") {
		t.Fatalf("assistant body should use a bullet prefix for the reply text:\n%s", clean)
	}
}

func TestAssistantMessageBodyUsesSeparator(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewAssistantMessageItem(&sty, "First paragraph with enough text to wrap onto another line at a narrow width.\n\nSecond paragraph.")

	clean := ansi.Strip(m.Render(58))
	if strings.Contains(clean, "Assistant") || strings.Contains(clean, "▐") {
		t.Fatalf("assistant body should not render a label or left rail:\n%s", clean)
	}
	if !strings.HasPrefix(clean, "────────────") {
		t.Fatalf("assistant body should start with a separator:\n%s", clean)
	}
	firstLine := strings.Split(clean, "\n")[0]
	if w := lipgloss.Width(firstLine); w != 58 {
		t.Fatalf("assistant separator should span message width, width=%d:\n%s", w, clean)
	}
	if !strings.Contains(clean, "\n  • First paragraph") {
		t.Fatalf("assistant body should render text below separator:\n%s", clean)
	}
	if strings.Contains(clean, "\n  • Second paragraph.") {
		t.Fatalf("assistant body should only render one bullet per reply:\n%s", clean)
	}
	if !strings.Contains(clean, "\n    Second paragraph.") {
		t.Fatalf("later paragraphs should align with reply text:\n%s", clean)
	}
}

func TestAssistantMessageFooterIsIndented(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewAssistantMessageItem(&sty, "Done")
	m.SetFooter("Duration: 16.3s  ↑2.4k ↓126")

	clean := ansi.Strip(m.Render(80))
	if !strings.Contains(clean, "\n  Duration: 16.3s  ↑2.4k ↓126") {
		t.Fatalf("assistant footer should be indented:\n%s", clean)
	}
	if strings.Contains(clean, "\nDuration: 16.3s") {
		t.Fatalf("assistant footer should not start at column zero:\n%s", clean)
	}
}

func TestAssistantMessageRendersRestoredReasoning(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewAssistantMessageItem(&sty, "Done")
	m.SetReasoning("Inspect repository before editing.")

	clean := ansi.Strip(m.Render(80))
	if !strings.Contains(clean, "Thinking") || !strings.Contains(clean, "Inspect repository before editing.") {
		t.Fatalf("assistant reasoning was not rendered:\n%s", clean)
	}
}

func TestAssistantMessagePreservesWrappedTableColumnIndentation(t *testing.T) {
	sty := styles.DefaultStyles()
	content := `| 文件类型 | 主流策略 | 关键点 |
|---|---|---|
| PDF | Docling / MinerU / marker / Adobe Extract（LLM 版）；无文本层时 OCR（PaddleOCR） | 版面分析是关键：多栏、页眉页脚、目录、表格、公式要分别处理；扫描件必须 OCR |`
	m := NewAssistantMessageItem(&sty, content)

	clean := ansi.Strip(m.Render(80))
	headerColumn := -1
	wrappedColumn := -1
	for _, line := range strings.Split(clean, "\n") {
		separator := strings.Index(line, "│")
		if separator < 0 {
			continue
		}
		column := ansi.StringWidth(line[:separator])
		switch {
		case strings.Contains(line, "文件类型"):
			headerColumn = column
		case strings.Contains(line, "PaddleOCR"):
			wrappedColumn = column
		}
	}
	if headerColumn < 0 || wrappedColumn < 0 {
		t.Fatalf("expected table header and wrapped cell in output:\n%s", clean)
	}
	if wrappedColumn != headerColumn {
		t.Fatalf("wrapped table cell shifted from column %d to %d:\n%s", headerColumn, wrappedColumn, clean)
	}
}

func TestRoleHeadingAndToolTablesFitTerminal(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewAssistantMessageItem(&sty, "工具如下。\n\n| 工具 | 用途 |\n|---|---|\n| `read` | 读取文件 │ 带行号 |\n\n外部工具\n\n| 工具 | 用途 |\n|---|---|\n| `git_recent_commits` | 查询近期提交记录 |")
	m.SetRoleLabel("调试助手")
	for _, width := range []int{42, 148} {
		lines := strings.Split(ansi.Strip(m.Render(width)), "\n")
		if !strings.HasPrefix(lines[0], "    调试助手 ─") || ansi.StringWidth(lines[0]) != width || strings.TrimSpace(lines[1]) != "" || !strings.HasPrefix(lines[2], "  • 工具如下。") {
			t.Fatalf("role and reply at width %d: %q", width, lines[:3])
		}
		var columns []int
		for _, line := range lines {
			if ansi.StringWidth(line) > width {
				t.Fatalf("row exceeds %d cells: %q", width, line)
			}
			if left, _, ok := strings.Cut(line, "│"); ok && strings.Contains(left, "工具") {
				columns = append(columns, ansi.StringWidth(left))
			}
		}
		if len(columns) != 2 || width == 148 && (columns[0] != columns[1] || columns[0] > 26) {
			t.Fatalf("table columns at width %d: %v", width, columns)
		}
		if !strings.Contains(strings.Join(lines, "\n"), "│ 带行号") && width == 148 {
			t.Fatal("literal vertical bar lost from the description")
		}
	}
	m.SetRoleLabel(strings.Repeat("调试", 30))
	header, _, _ := strings.Cut(ansi.Strip(m.Render(20)), "\n")
	if ansi.StringWidth(header) != 20 || !strings.Contains(header, "…") {
		t.Fatalf("long role header: %q", header)
	}
}

func TestAssistantReportGutters(t *testing.T) {
	sty := styles.DefaultStyles()
	report := "已拿到完整分析报告。\n\n## 改动主线\n\n1. **只读旁路提问**\n   新增 ACP 方法和多个交互入口，支持当前工作区的改动分析。\n2. **组合工具**\n   新增文件\n\n- 首层\n  - 子项\n\n结束"
	m := NewAssistantMessageItem(&sty, report)
	m.SetRoleLabel("Default")
	for _, w := range []int{38, 80} {
		raw := ansi.Strip(m.Render(w))
		for _, want := range []string{"    Default", "\n  • 已拿到", "\n    改动主线", "\n    1. 只读", "\n       新增 ACP", "\n    2. 组合", "\n       新增文件", "\n      • 子项", "\n    结束"} {
			if !strings.Contains(raw, want) {
				t.Errorf("missing %q at %d", want, w)
			}
		}
		if lipgloss.Width(raw) > w || !strings.Contains(strings.Join(strings.Fields(raw), ""), "新增ACP方法和多个交互入口，支持当前工作区的改动分析。") {
			t.Fatal(raw)
		}
	}
	if !strings.Contains(ansi.Strip(RenderMarkdown("## 改动主线", 80)), "## 改动主线") {
		t.Fatal("assistant styling leaked into other renderers")
	}
}
