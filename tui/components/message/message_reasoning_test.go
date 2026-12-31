package message

import (
	"strings"
	"testing"

	"nekocode/internal/i18n"
	"nekocode/tui/styles"

	"github.com/charmbracelet/x/ansi"
)

func TestReasoningMessageItemPlainWrapNoTruncation(t *testing.T) {
	sty := styles.DefaultStyles()
	longText := "**raw** # keep\n\n\n\n" + strings.Repeat("思考段落内容", 6000) + "\nEND_SENTINEL"
	item := NewReasoningMessageItem(&sty, longText)
	item.SetLanguage(i18n.Chinese)

	rendered := ansi.Strip(item.Render(60))
	lines := strings.Split(rendered, "\n")
	if len(lines) < 4 || !strings.HasPrefix(lines[0], "  思考 ─") {
		t.Fatalf("expected inline Chinese heading rule, got: %q", lines[:min(len(lines), 3)])
	}
	if !strings.Contains(lines[1], "│ **raw** # keep") {
		t.Fatalf("plain reasoning should keep literal markdown behind rail:\n%s", strings.Join(lines[:min(len(lines), 5)], "\n"))
	}
	// Multiple consecutive blank lines should collapse to a single blank rail row.
	if strings.TrimSpace(lines[2]) != "│" || strings.TrimSpace(lines[3]) == "│" {
		t.Fatalf("expected single collapsed blank rail row between paragraphs:\n%s", strings.Join(lines[:min(len(lines), 6)], "\n"))
	}
	if !strings.Contains(rendered, "END_SENTINEL") {
		t.Fatal("long reasoning was unexpectedly truncated")
	}
	if got := item.Height(60); got != len(lines) {
		t.Fatalf("Height(60) = %d, want %d", got, len(lines))
	}
	for i, line := range lines {
		if ansi.StringWidth(line) > 60 {
			t.Fatalf("line %d exceeds width 60: %q", i, line)
		}
	}

	// Narrow widths must still fit without overflow.
	for _, narrow := range []int{3, 8, 12} {
		for _, line := range strings.Split(ansi.Strip(item.Render(narrow)), "\n") {
			if ansi.StringWidth(line) > narrow {
				t.Fatalf("width %d overflow: %q", narrow, line)
			}
		}
	}

	item.SetLanguage(i18n.English)
	enLines := strings.Split(ansi.Strip(item.Render(60)), "\n")
	if len(enLines) < 2 || !strings.HasPrefix(enLines[0], "  Thinking ─") {
		t.Fatalf("language switch did not invalidate cache: %q", enLines[:min(len(enLines), 3)])
	}

	empty := NewReasoningMessageItem(&sty, "   \n\t ")
	if empty.Render(60) != "" || empty.Height(60) != 0 {
		t.Fatalf("blank reasoning should render empty: %q height=%d", empty.Render(60), empty.Height(60))
	}
}
