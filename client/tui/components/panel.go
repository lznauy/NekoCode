package components

import (
	"strings"
	"sync"
	"unicode"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/styles"
	"nekocode/internal/text"
)

func OverviewTitle(name, round string, width int) string {
	sty := styles.DefaultStyles()
	title := sty.Teal.Bold(true).Render(ansi.Truncate(name, width, "…"))
	if round != "" && ansi.StringWidth(name)+2+ansi.StringWidth(round) <= width {
		title += "  " + sty.Muted.Render(round)
	}
	return title
}

func OverviewHeader(title, state string, width int) string {
	line := title + "   " + state
	if ansi.StringWidth(line) <= width {
		return line
	}
	return title + "\n" + ansi.Truncate(state, width, "…")
}

func RenderFrame(w, h int, title, status, body, footer string) string {
	inner, bodyHeight := ContentSize(w, h)
	header := PanelHeading(inner, title, status)
	return RenderBody(w, h, bodyHeight, header, body, footer)
}

func PanelHeading(inner int, title, status string) string {
	sty := styles.DefaultStyles()
	row := func(text string) string { return ansi.Truncate(text, inner, "…") }
	return sty.Teal.Bold(true).Render(row(ansi.Strip(title))) + "\n" + sty.Muted.Render(row(ansi.Strip(status)))
}

func RenderBody(w, h, bodyHeight int, header, body, footer string) string {
	inner, _ := ContentSize(w, h)
	sty := styles.DefaultStyles()
	gap := "\n"
	if h >= 16 {
		gap = "\n\n"
	}
	content := header + gap + FitPanelBody(body, inner, bodyHeight) + gap + sty.Muted.Render(ansi.Truncate(footer, inner, "…"))
	style := lipgloss.NewStyle().Background(lipgloss.Color("#1b1e1e")).Width(w).Height(h)
	if w >= 32 && h >= 10 {
		style = style.Border(lipgloss.RoundedBorder()).BorderForeground(sty.Subtle.GetForeground()).Padding(0, 1)
	}
	return FillBackground(style.Render(content), w, h)
}

var panelCanvases sync.Pool

// Nested message styles may reset the background. Fill only cells without
// an explicit background, preserving highlights, code blocks and wide glyphs.
func FillBackground(content string, width, height int) string {
	canvas, _ := panelCanvases.Get().(*lipgloss.Canvas)
	if canvas == nil || canvas.Width() != width || canvas.Height() != height {
		canvas = lipgloss.NewCanvas(width, height)
	}
	canvas.Compose(uv.NewStyledString(content))
	background := lipgloss.Color("#1b1e1e")
	for y := range height {
		for x := range width {
			if cell := canvas.CellAt(x, y); cell.Width > 0 && cell.Style.Bg == nil {
				cell.Style.Bg = background
			}
		}
	}
	rendered := canvas.Render()
	canvas.Clear() // Drop the previous frame's text and links before reuse.
	panelCanvases.Put(canvas)
	return rendered
}

func ContentSize(w, h int) (int, int) {
	spacing := 0
	if h >= 16 {
		spacing = 2
	}
	if w < 32 || h < 10 {
		return max(1, w), max(1, h-3-spacing)
	}
	return max(1, w-4), max(1, h-5-spacing)
}

func FitPanelBody(body string, width, height int) string {
	lines := strings.Split(body, "\n")
	if len(lines) > height {
		lines = lines[:height]
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "…")
	}
	return strings.Join(lines, "\n")
}

func CleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, text.NormalizeTerminalOutput(s))
}

// Each hint starts with its key. Keep the keys visible first, then use spare
// columns for descriptions, starting with the primary action on this page.
func FitHints(hints string, width int) string {
	if ansi.StringWidth(hints) <= width {
		return hints
	}
	actions := strings.Split(hints, " · ")
	keys := make([]string, len(actions))
	for i, action := range actions {
		keys[i], _, _ = strings.Cut(action, " ")
	}
	const gap = "  "
	for len(keys) > 1 && ansi.StringWidth(strings.Join(keys, gap)) > width {
		// Preserve the final Escape action while dropping secondary shortcuts.
		i := len(keys) - 2
		keys = append(keys[:i], keys[i+1:]...)
		actions = append(actions[:i], actions[i+1:]...)
	}
	room := width - ansi.StringWidth(strings.Join(keys, gap))
	for i, key := range keys {
		extra := ansi.StringWidth(actions[i]) - ansi.StringWidth(key)
		if extra <= room {
			keys[i] = actions[i]
			room -= extra
		}
	}
	return strings.Join(keys, gap)
}

func SingleLine(s string) string {
	return strings.Join(strings.Fields(CleanText(ansi.Strip(s))), " ")
}
