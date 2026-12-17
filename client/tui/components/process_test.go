package components

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestToolActivityRowsFitAndAlign(t *testing.T) {
	rows := []ProcessRow{
		{Number: 1, Name: "task_submit", Args: "检查 Git 改动", Status: "已返回", Selected: true},
		{Number: 102, Name: "read", Args: "README.md", Status: "错误", Failed: true},
	}
	for _, width := range []int{24, 53, 54, 90} {
		argCol := -1
		for _, row := range rows {
			view := ansi.Strip(row.Render(width))
			lines := strings.Split(view, "\n")
			if len(lines) != rowHeight(width) {
				t.Fatalf("wrong height: %q", view)
			}
			for _, line := range lines {
				if ansi.StringWidth(line) != width {
					t.Fatalf("width %d: %q", width, view)
				}
			}
			if !strings.HasSuffix(lines[0], row.Status) {
				t.Fatalf("missing status: %q", view)
			}
			left, _, found := strings.Cut(lines[len(lines)-1], row.Args)
			if !found || argCol >= 0 && ansi.StringWidth(left) != argCol {
				t.Fatalf("unaligned arguments at width %d: %q", width, view)
			}
			argCol = ansi.StringWidth(left)
		}
	}
}
