package message

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestChineseParagraphUsesRemainingColumnsAfterNumber(t *testing.T) {
	const paragraph = "我截了 3 个不同动画时刻的画面逐一核对：两个轮子始终完整、位置固定（后轮在左、前轮在右），辐条居中，鹈鹕和车架也没有任何部件脱离或飞散。刷新页面即可看到正常效果。"
	for _, width := range []int{40, 80, 120, 160, 170} {
		view := ansi.Strip(RenderMarkdown(paragraph, width))
		var joined strings.Builder
		for i, line := range strings.Split(view, "\n") {
			line = strings.TrimSpace(line)
			if cells := ansi.StringWidth(line); cells > width || (i == 0 && cells < width-10) {
				t.Errorf("width %d: row %d uses %d columns: %q", width, i+1, cells, line)
			}
			joined.WriteString(line)
		}
		if joined.String() != paragraph {
			t.Errorf("width %d: rendered text changed: %q", width, joined.String())
		}
	}
}

func TestChineseWrappingPreservesMarkdownLiterals(t *testing.T) {
	const sample = "说明：**中文加粗**，命令是 `显示中文`。\n\n[查看文档][中文索引]\n\n[中文索引]: https://example.com/docs\n\n```text\n保留  中文代码\n```"
	view := ansi.Strip(RenderMarkdown(sample, 100))
	for _, want := range []string{"中文加粗", "显示中文", "查看文档", "https://example.com/docs", "保留  中文代码"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q in rendered Markdown: %q", want, view)
		}
	}
	if strings.ContainsAny(view, cjkWrapHint) {
		t.Fatalf("wrap hint leaked into rendered text: %q", view)
	}
}

func TestReproducePrematureWrap(t *testing.T) {
	problemText := `其余内容（安全分级、Hook 数量、事件点数量、子 Agent 类型、Project Info 查询格式、Go 版本、文档链接、图片路径）均与代码一致，没有问题喵~`

	Warmup()

	for _, width := range []int{50, 60, 70, 80, 100} {
		t.Run(fmt.Sprintf("width_%d", width), func(t *testing.T) {
			out := RenderMarkdown(problemText, width)
			lines := strings.Split(out, "\n")

			for i, line := range lines {
				clean := ansi.Strip(line)
				trimmed := strings.TrimSpace(clean)
				if trimmed == "" {
					continue
				}
				w := ansi.StringWidth(line)
				if w > width {
					t.Errorf("line %d overflows width %d (actual %d): %q",
						i+1, width, w, trimmed)
				}

				isLastLine := i == len(lines)-1 ||
					strings.TrimSpace(ansi.Strip(lines[i+1])) == ""
				if !isLastLine && w < width*50/100 {
					t.Errorf("line %d prematurely wrapped: width=%d, line_width=%d (%.0f%%): %q",
						i+1, width, w, float64(w)/float64(width)*100, trimmed)
				}
			}
		})
	}
}

func TestReproducePrematureWrap_MultipleScenarios(t *testing.T) {
	Warmup()

	cases := []struct {
		name  string
		text  string
		width int
	}{
		{
			"Go_version_wrap",
			"其余内容（安全分级、Hook 数量、事件点数量、子 Agent 类型、Project Info 查询格式、Go 版本、文档链接、图片路径）均与代码一致，没有问题喵~",
			80,
		},
		{
			"Go_version_wrap_narrow",
			"其余内容（安全分级、Hook 数量、事件点数量、子 Agent 类型、Project Info 查询格式、Go 版本、文档链接、图片路径）均与代码一致，没有问题喵~",
			60,
		},
		{
			"short_ascii_before_cjk",
			"Go 版本、文档链接、图片路径",
			30,
		},
		{
			"short_ascii_before_cjk_narrower",
			"Go 版本、文档链接、图片路径",
			20,
		},
		{
			"pure_cjk_no_spaces",
			"版本、文档链接、图片路径均与代码一致没有问题",
			40,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := RenderMarkdown(tc.text, tc.width)
			for _, line := range strings.Split(out, "\n") {
				clean := ansi.Strip(line)
				trimmed := strings.TrimSpace(clean)
				if trimmed == "" {
					continue
				}
				w := ansi.StringWidth(line)
				if w > tc.width {
					t.Errorf("overflow: width=%d, line_width=%d: %q", tc.width, w, trimmed)
				}
			}
		})
	}
}
