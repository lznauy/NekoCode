package components

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"nekocode/internal/i18n"
)

func TestSplashFitsSplitTerminal(t *testing.T) {
	for _, lang := range []i18n.Language{"en", "zh"} {
		for _, size := range [][2]int{{10, 1}, {20, 2}, {40, 6}, {80, 16}, {120, 32}} {
			s := NewSplash(size[0], size[1])
			s.Language = lang
			view := s.View()
			if strings.Count(view, "\n")+1 > size[1] {
				t.Fatalf("%v splash crowds out the composer", size)
			}
			for _, line := range strings.Split(view, "\n") {
				if ansi.StringWidth(line) > size[0] {
					t.Fatalf("%v splash overflows: %q", size, line)
				}
			}
		}
	}
}
