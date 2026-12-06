package message

import (
	"strings"
	"testing"

	"nekocode/interaction/tui/styles"

	"github.com/charmbracelet/x/ansi"
)

func TestMarkdownMath(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`中文 **$x^2$** 和 \(\sqrt{y}\)。`, "中文 x² 和 √y。"},
		{`价格 $5 到 $10，公式 $x^2$。`, "价格 $5 到 $10，公式 x²。"},
		{`标价$5，面积$x^2$。`, "标价$5，面积x²。"},
		{`标价$5，面积$x^2`, "标价$5，面积$x^2"},
		{`两种写法：$5，$x^2$。`, "两种写法：$5，x²。"},
		{`单价$12.50元，面积$x^2$。`, "单价$12.50元，面积x²。"},
		{`计算 $5+2$ 和 $5$。`, "计算 5 + 2 和 5。"},
		{`路径 $HOME/$USER 和 $x^2$。`, "路径 $HOME/$USER 和 x²。"},
		{`路径 ${HOME}/${USER}。`, "路径 ${HOME}/${USER}。"},
		{`路径 $HOME/src/$_USER，耗时 $2^3$ms。`, "路径 $HOME/src/$_USER，耗时 2³ms。"},
		{`中文 $$x^2$$ 内容`, "中文 x² 内容"},
		{`混合 $$x^2$$ 与 $y^2$。`, "混合 x² 与 y²。"},
		{`路径 $HOME/$USER，$$x^2$$。`, "路径 $HOME/$USER，x²。"},
		{`相邻 $x^2$$y^2$。`, "相邻 x²y²。"},
		{`未配对 $$x^2$。`, "未配对 $$x^2$。"},
		{"示例 `$x^2$` 和 $x^2$。", "示例 $x^2$ 和 x²。"},
		{"~~~sh\necho '$x^2$'\n~~~", "echo '$x^2$'"},
		{"    $x^2$", "$x^2$"},
		{"价格 $5，示例 `$x^2$`", "价格 $5，示例 $x^2$"},
		{`示例 \$x^2\$`, `示例 \$x^2\$`},
		{"上文\n$$x^2$$\n下文", "x²"},
		{`尚未结束 $x^2`, "尚未结束 $x^2"},
		{`无效 $\frac{$`, `无效 $\frac{$`},
		{"$$\n" + `\frac{a}{b}`, `\frac{a}{b}`},
		{"| 公式 |\n| --- |\n| $x^2$ |", "x²"},
	} {
		got := ansi.Strip(RenderMarkdown(tc.input, 64))
		if !strings.Contains(got, tc.want) {
			t.Errorf("render %q: want %q in %q", tc.input, tc.want, got)
		}
	}
}

func TestAssistantDisplayMathAlignment(t *testing.T) {
	sty := styles.DefaultStyles()
	for _, input := range []string{
		`$$\frac{a}{b+c}$$`,
		"上文\n$$\n" + `\frac{a}{b+c}$$` + "\n**下文**",
		"上文\n\\[\n" + `\frac{a}{b+c}\]` + "\n**下文**",
		"上文\n" + `$$\frac{a}` + "\n{b+c}$$\n**下文**",
		"上文\n$$\n" + `\frac{a}{b+c}` + "\n$$\n下文",
		"上文\n" + `\[\frac{a}{b+c}\]` + "\n下文",
	} {
		out := ansi.Strip(NewAssistantMessageItem(&sty, input).Render(32))
		lines := strings.Split(strings.ReplaceAll(out, "•", " "), "\n")
		found := false
		for i, line := range lines {
			if strings.TrimSpace(line) != "a" || i+2 >= len(lines) {
				continue
			}
			bar, denominator := lines[i+1], lines[i+2]
			left := strings.Index(bar, "─────")
			if left < 0 || strings.Index(line, "a") != left+2 || strings.Index(denominator, "b + c") != left {
				t.Fatalf("misaligned fraction:\n%s", out)
			}
			found = true
		}
		if !found || strings.Contains(out, "$$") || strings.Contains(out, "**") || (strings.Contains(input, "上文") && (!strings.Contains(out, "上文") || !strings.Contains(out, "下文"))) {
			t.Errorf("incomplete display equation or prose:\n%s", out)
		}
	}
}
