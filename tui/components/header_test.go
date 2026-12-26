package components

import (
	"strings"
	"testing"

	"nekocode/internal/i18n"
	"nekocode/protocol"

	"github.com/charmbracelet/x/ansi"
)

func TestHeaderKeepsContextReadingAcrossSplitPaneWidths(t *testing.T) {
	for _, lang := range []i18n.Language{"zh", "en"} {
		h := NewHeader(0, "v0.4.8")
		h.Language = lang
		h.SetContext(7300, 10000, 8000, 9940, 60)
		h.SetWorkspace(protocol.WorkspaceChanges{Available: true, Added: 32})
		reading := lang.Text("上下文 73%", "Ctx 73%")
		for width := ansi.StringWidth(reading); width <= 160; width++ {
			h.SetWidth(width)
			rows := strings.Split(strings.TrimSuffix(ansi.Strip(h.View()), "\n"), "\n")
			if len(rows) != h.Height() {
				t.Fatalf("%s %d columns: unexpected header height %d, want %d: %q", lang, width, len(rows), h.Height(), rows)
			}
			for i, r := range rows {
				if ansi.StringWidth(r) != width {
					t.Fatalf("%s %d columns: row %d width %d != %d: %q", lang, width, i, ansi.StringWidth(r), width, rows)
				}
			}
			contentRow := rows[len(rows)-2]
			if !strings.Contains(contentRow, "73%") {
				t.Fatalf("%s %d columns: missing context usage: %q", lang, width, contentRow)
			}
			if width == ansi.StringWidth(reading) && contentRow != reading {
				t.Fatalf("%s: smallest context reading = %q, want %q", lang, contentRow, reading)
			}
		}
	}
}

func TestHeaderPrioritizesWorkspaceStatsOverLongVersion(t *testing.T) {
	h := NewHeader(80, strings.Repeat("build-", 5))
	h.Language = "zh"
	h.SetContext(14500, 1_000_000, 800_000, 9940, 60)
	h.SetWorkspace(protocol.WorkspaceChanges{Available: true, Added: 2263, Deleted: 882, Untracked: 5})
	rows := strings.Split(strings.TrimSuffix(ansi.Strip(h.View()), "\n"), "\n")
	row := rows[len(rows)-2]
	if !strings.Contains(row, "git +2,263 −882 ?5") || strings.Contains(row, "build-") {
		t.Fatalf("workspace statistics displaced by version: %q", row)
	}
}

func TestHeaderFitsVeryNarrowTerminal(t *testing.T) {
	for _, width := range []int{1, 6, 10, 20} {
		for _, line := range strings.Split(NewHeader(width, "dev").View(), "\n") {
			if ansi.StringWidth(line) > width {
				t.Fatalf("header exceeds %d columns: %q", width, line)
			}
		}
	}
}

func TestHeaderShowsOperationalStatusWithoutModelOrTotalTokens(t *testing.T) {
	h := NewHeader(180, "dev")
	h.Language = "zh"
	h.SetContext(14500, 1_000_000, 800_000, 9940, 60)
	h.SetWorkspace(protocol.WorkspaceChanges{Added: 2263, Deleted: 882, Untracked: 5, Available: true})
	view := ansi.Strip(h.View())
	for _, want := range []string{"平均命中 99.40%", "上下文 14.5k (1%)", "距压缩 79%", "工作区 +2,263 −882 · 未跟踪 5"} {
		if !strings.Contains(view, want) {
			t.Fatalf("header missing %q:\n%s", want, view)
		}
	}
	for _, unwanted := range []string{"deepseek", "8.2k", "本次命中"} {
		if strings.Contains(view, unwanted) {
			t.Fatalf("header retained %q:\n%s", unwanted, view)
		}
	}
}

func TestHeaderUsesCompactLayoutAtNarrowWidth(t *testing.T) {
	h := NewHeader(80, "dev")
	h.Language = "zh"
	h.SetContext(14500, 1_000_000, 800_000, 9940, 60)
	h.SetWorkspace(protocol.WorkspaceChanges{Added: 2263, Deleted: 882, Untracked: 5, Available: true})
	view := ansi.Strip(h.View())
	for _, line := range strings.Split(strings.TrimSuffix(view, "\n"), "\n") {
		if ansi.StringWidth(line) > 80 {
			t.Fatalf("header width = %d, want <= 80:\n%s", ansi.StringWidth(line), view)
		}
	}
	if !strings.Contains(view, "上下文") || !strings.Contains(view, "距压") {
		t.Fatalf("narrow header lost essential context status:\n%s", view)
	}
	if !strings.Contains(view, "git +2,263 −882 ?5") {
		t.Fatalf("narrow header lost workspace status:\n%s", view)
	}
}

func TestFormatCountUsesThousandsSeparators(t *testing.T) {
	for value, want := range map[int]string{0: "0", 8: "8", 976: "976", 2545: "2,545", 1234567: "1,234,567"} {
		if got := formatCount(value); got != want {
			t.Errorf("formatCount(%d) = %q, want %q", value, got, want)
		}
	}
}

func TestHeaderEmbedsTopScrollbarInRoundedBorder(t *testing.T) {
	h := NewHeader(40, "dev")
	bar := NewScrollbar(nil)
	bar.Update(100, 20, 0.5)
	track := bar.ViewHorizontal(38)
	h.SetTopTrack(track)
	view := h.View()
	lines := strings.Split(strings.TrimSuffix(view, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("framed header height = %d, want 3", len(lines))
	}
	if !strings.Contains(lines[0], track) {
		t.Fatalf("top border did not embed scrollbar track:\n%s", view)
	}
	if w := ansi.StringWidth(lines[0]); w != 40 {
		t.Fatalf("top border width = %d, want 40", w)
	}
}
