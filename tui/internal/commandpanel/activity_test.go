package commandpanel

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"nekocode/internal/i18n"
	"nekocode/runtime/api"
)

func TestActivityTurnColumns(t *testing.T) {
	for _, language := range []i18n.Language{i18n.Chinese, i18n.English} {
		for _, width := range []int{36, 88} {
			turns := make([]api.SessionTurn, 100)
			for i := range turns {
				turns[i].Prompt = "Git\t检查  当前改动 " + strings.Repeat("模块", 30)
			}
			m := &Model{Title: language.Text("主 Agent 执行记录", "Main agent history"), Activity: &activityBrowser{Language: language, turns: turns}}
			for _, selection := range []int{8, 9, 99} {
				m.Activity.turn = selection
				view := ansi.Strip(m.activityTurnListPanel(width, 16))
				col, labelCenter, selected, visible := -1, 0, 0, 0
				for _, line := range strings.Split(view, "\n") {
					if ansi.StringWidth(line) > width {
						t.Fatalf("row exceeds %d cells: %q", width, line)
					}
					if left, _, ok := strings.Cut(line, language.Text("提问", "Question")); ok {
						col = ansi.StringWidth(left)
						label := language.Text("轮次", "Turn")
						before, _, found := strings.Cut(left, label)
						if !found {
							t.Fatalf("missing turn column: %q", line)
						}
						labelCenter = 2*ansi.StringWidth(before) + ansi.StringWidth(label)
					}
					if left, _, ok := strings.Cut(line, "Git 检查 当前改动"); ok {
						if ansi.StringWidth(left) != col {
							t.Fatalf("question column misaligned:\n%s", view)
						}
						digits := strings.Trim(left, "│ ›")
						beforeNumber, _, found := strings.Cut(left, digits)
						if !found || digits == "" {
							t.Fatalf("missing turn number: %q", line)
						}
						numberCenter := 2*ansi.StringWidth(beforeNumber) + len(digits)
						if delta := numberCenter - labelCenter; delta < -1 || delta > 1 {
							t.Fatalf("turn number %q is off center: %q", digits, line)
						}
						visible++
						if strings.Contains(left, "›") {
							selected++
						}
						if width == 36 && !strings.Contains(line, "…") {
							t.Fatalf("missing truncation: %q", line)
						}
					}
				}
				if selected != 1 || visible < 2 {
					t.Fatalf("selected=%d rows=%d:\n%s", selected, visible, view)
				}
			}
		}
	}
}
