package components

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestToolActivityRowsFitAndAlign(t *testing.T) {
	rows := []ProcessRow{
		{Header: true, Name: "工具", Args: "摘要", Status: "状态"},
		{Number: 1, Name: "task_submit", Args: "检查 Git 改动", Status: "已返回", Selected: true},
		{Number: 102, Name: "read", Args: "README.md", Status: "错误", Failed: true, Parallel: true},
		{Number: 0, Name: "shell", Args: "live", Status: "执行中"},
	}
	for _, width := range []int{24, 53, 54, 90} {
		argCol, ordEnd := -1, -1
		for i, row := range rows {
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
			token := "#"
			switch i {
			case 1:
				token = "1"
			case 2:
				token = "102"
			case 3:
				token = "·"
			}
			sep := " "
			if row.Parallel && !row.Header {
				sep = "│"
			}
			before, _, found := strings.Cut(lines[0], token+sep)
			if !found {
				t.Fatalf("missing ordinal %q: %q", token, lines[0])
			}
			end := ansi.StringWidth(before) + ansi.StringWidth(token)
			if ordEnd >= 0 && end != ordEnd {
				t.Fatalf("ordinal right edge misaligned at width %d: got %d want %d (%q)", width, end, ordEnd, lines[0])
			}
			ordEnd = end
			left, _, found := strings.Cut(lines[len(lines)-1], row.Args)
			if !found || argCol >= 0 && ansi.StringWidth(left) != argCol {
				t.Fatalf("unaligned arguments at width %d: %q", width, view)
			}
			argCol = ansi.StringWidth(left)
		}
	}
}
