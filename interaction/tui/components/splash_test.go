package components

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"nekocode/util/i18n"
)

func TestSplashFitsSplitTerminal(t *testing.T) {
	for _, lang := range []i18n.Language{"en", "zh"} {
		for _, size := range [][2]int{{20, 10}, {40, 14}, {80, 24}, {120, 40}} {
			s := NewSplash(size[0], size[1])
			s.Language = lang
			view := s.View()
			if strings.Count(view, "\n")+1 > size[1]-inputReserved {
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
