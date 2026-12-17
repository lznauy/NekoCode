package components

import (
	"fmt"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestTaskBackgroundPreservesExplicitColorsAndWideText(t *testing.T) {
	selected := lipgloss.Color("#303a3a")
	content := lipgloss.NewStyle().Background(selected).Render("代码") + "\x1b[0m tail"
	filled := FillBackground(content, 20, 3)
	canvas := lipgloss.NewCanvas(20, 3).Compose(lipgloss.NewLayer(filled))
	if !strings.Contains(ansi.Strip(filled), "代码 tail") {
		t.Fatal("background fill changed wide text")
	}
	r, g, b, a := canvas.CellAt(0, 0).Style.Bg.RGBA()
	wantR, wantG, wantB, wantA := selected.RGBA()
	if r != wantR || g != wantG || b != wantB || a != wantA {
		t.Fatal("background fill replaced an explicit background")
	}
	for y := 0; y < 3; y++ {
		for x := 0; x < 20; x++ {
			cell := canvas.CellAt(x, y)
			if cell.Width > 0 && cell.Style.Bg == nil {
				t.Fatalf("unfilled background at %d,%d", x, y)
			}
		}
	}
}

func TestPanelRenderingIsolatesConcurrentFrames(t *testing.T) {
	for i := range 4 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			for _, width := range []int{40, 40, 27, 40} {
				text := fmt.Sprintf("任务 %d", i)
				frame := FillBackground(text+"\n\x1b[42mselected\x1b[0m", width, 3)
				empty := FillBackground("", width, 3)
				if got := strings.TrimSpace(ansi.Strip(empty)); got != "" {
					t.Fatalf("empty frame retained %q", got)
				}
				lines := strings.Split(ansi.Strip(frame), "\n")
				if len(lines) != 3 || strings.TrimSpace(lines[0]) != text || strings.TrimSpace(lines[1]) != "selected" || ansi.StringWidth(lines[0]) != width {
					t.Fatalf("unexpected frame at width %d: %q", width, lines)
				}
			}
		})
	}
}
