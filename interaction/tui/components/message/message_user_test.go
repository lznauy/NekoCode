package message

import (
	"image/color"
	"strings"
	"testing"

	"nekocode/interaction/tui/styles"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

func TestUserMessageUsesPromptStyle(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewUserMessageItem(&sty, "Please update the README.")

	clean := ansi.Strip(m.Render(80))
	if strings.Contains(clean, "You") || strings.Contains(clean, "▐") {
		t.Fatalf("user message should not render a label or left rail:\n%s", clean)
	}
	if !strings.Contains(clean, "› Please update the README.") {
		t.Fatalf("user message should render with prompt marker:\n%s", clean)
	}
	if w := lipgloss.Width(clean); w != 80 {
		t.Fatalf("user message should span the full viewport, width=%d:\n%s", w, clean)
	}
}

func TestUserMessageBackgroundIsUniform(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewUserMessageItem(&sty, "不用了\n\n你现在的角色是什么")
	want := color.RGBA{R: 0x24, G: 0x24, B: 0x24, A: 0xff}
	for _, width := range []int{80, 12, 2} {
		for y, line := range uv.NewStyledString(m.Render(width)).Lines(ansi.GraphemeWidth) {
			for _, cell := range line {
				bg := cell.Style.Bg
				if bg == nil || color.RGBAModel.Convert(bg) != want {
					t.Fatalf("width %d, row %d, cell %q: background %v, want %v", width, y, cell.Content, bg, want)
				}
			}
		}
	}
}

func TestUserMessageContinuationAlignsWithPromptText(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewUserMessageItem(&sty, "first line\n\nsecond line")

	clean := ansi.Strip(m.Render(80))
	if !strings.Contains(clean, "\n  › first line") || !strings.Contains(clean, "\n    second line") {
		t.Fatalf("user continuation line should align after the prompt marker:\n%s", clean)
	}
}

func TestUserMessagePreservesMarkdownIndentation(t *testing.T) {
	sty := styles.DefaultStyles()
	content := "```go\nif ok {\n    work()\n}\n```\n\n- outer\n  - inner"
	m := NewUserMessageItem(&sty, content)
	for _, width := range []int{60, 24} {
		var rows []string
		for _, line := range strings.Split(ansi.Strip(m.Render(width)), "\n") {
			if strings.TrimSpace(line) != "" {
				rows = append(rows, strings.TrimRight(line, " "))
			}
		}
		want := "  ›   if ok {\n          work()\n      }\n    • outer\n      • inner"
		if got := strings.Join(rows, "\n"); got != want {
			t.Fatalf("%d columns: indentation changed:\n%s", width, got)
		}
	}
}

func TestUserMessageWrapsAtBodyWidthOnResize(t *testing.T) {
	sty := styles.DefaultStyles()
	content := strings.Repeat("中文abc", 14)
	m := NewUserMessageItem(&sty, content)
	for _, width := range []int{60, 24, 6, 4, 2, 24} {
		height := m.Height(width)
		lines := strings.Split(ansi.Strip(m.Render(width)), "\n")
		if len(lines) != height {
			t.Fatalf("width %d: measured %d rows, rendered %d", width, height, len(lines))
		}
		var recovered strings.Builder
		for _, line := range lines {
			if ansi.StringWidth(line) != width {
				t.Fatalf("width %d: unexpected row width %d: %q", width, ansi.StringWidth(line), line)
			}
			body := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "›"))
			before, _, _ := strings.Cut(line, body)
			if width >= 7 && body != "" && ansi.StringWidth(before) != 4 {
				t.Fatalf("unexpected gutter: %q", line)
			}
			recovered.WriteString(body)
		}
		if recovered.String() != content {
			t.Fatalf("width %d: incomplete message: %q", width, recovered.String())
		}
	}
}
