// render_text.go — text utilities: fixed-height rendering, word wrapping, noise filtering.
package processing

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func RenderFixed(text string, maxLines int, skipEmpty bool, lineSty lipgloss.Style) string {
	text = strings.TrimRight(text, "\n")
	lines := strings.Split(text, "\n")
	start := 0
	if len(lines) > maxLines {
		start = len(lines) - maxLines
	}
	var out strings.Builder
	for i := start; i < len(lines); i++ {
		if skipEmpty && isEmptyOrNoise(lines[i]) {
			continue
		}
		if out.Len() > 0 {
			out.WriteString("\n")
		}
		out.WriteString("  ")
		out.WriteString(lineSty.Render(lines[i]))
	}
	if out.Len() == 0 {
		return ""
	}
	out.WriteString("\n")
	return out.String()
}

func WrapPlain(text string, width int) string {
	if width <= 0 {
		return text
	}
	var lines []string
	walkWrappedLines(text, width, func(line string) { lines = append(lines, line) })
	return strings.Join(lines, "\n")
}

// Emit slices of the input so the preview can keep only its visible lines.
func walkWrappedLines(text string, width int, emit func(string)) {
	for paragraph := range strings.SplitSeq(text, "\n") {
		if width <= 0 {
			emit(paragraph)
			continue
		}
		start, columns := 0, 0
		lastSpace := -1
		for i := 0; i < len(paragraph); {
			size, cells := 1, 1
			// Ordinary ASCII followed by ASCII cannot start a combined character.
			if paragraph[i] < ' ' || paragraph[i] >= 0x7f || (i+1 < len(paragraph) && paragraph[i+1] >= 0x80) {
				cluster, clusterWidth := ansi.FirstGraphemeCluster(paragraph[i:], ansi.GraphemeWidth)
				size, cells = len(cluster), clusterWidth
			}
			if columns > 0 && columns+cells > width {
				if lastSpace > start && strings.Trim(paragraph[lastSpace:], " \t") != "" {
					emit(strings.TrimRight(paragraph[start:lastSpace], " \t"))
					start = lastSpace + 1
					for start < len(paragraph) && (paragraph[start] == ' ' || paragraph[start] == '\t') {
						start++
					}
					i = start
					columns = 0
					lastSpace = -1
					continue
				}
				emit(paragraph[start:i])
				start, columns = i, 0
				lastSpace = -1
			}
			if size == 1 && (paragraph[i] == ' ' || paragraph[i] == '\t') {
				lastSpace = i
			}
			columns += cells
			i += size
		}
		emit(paragraph[start:])
	}
}

// isEmptyOrNoise returns true if a line contains only non-content characters
// (dots, dashes, etc.). Empty lines (paragraph breaks) are NOT noise.
func isEmptyOrNoise(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false // paragraph break, keep it
	}
	for _, r := range trimmed {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r > 127 {
			return false
		}
	}
	return true
}

// DisplayText suppresses intermediate messages containing only display noise.
// Meaningful messages retain their markup; transcripts and tool output are untouched.
func DisplayText(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) != "" && !isEmptyOrNoise(line) {
			return text
		}
	}
	return ""
}

// Earlier paragraphs cannot contribute to the final maxLines terminal rows.
// A long final paragraph is scanned once, retaining only its visible suffix.
func wrapTail(text string, width, maxLines int) string {
	if maxLines <= 0 {
		return ""
	}
	text = strings.TrimRight(text, "\n")
	start, end := 0, len(text)
	for range maxLines {
		newline := strings.LastIndexByte(text[:end], '\n')
		if newline < 0 {
			start = 0
			break
		}
		start, end = newline+1, newline
	}
	var lines []string
	next := 0
	walkWrappedLines(text[start:], width, func(line string) {
		if len(lines) < maxLines {
			lines = append(lines, line)
			return
		}
		lines[next] = line
		next = (next + 1) % maxLines
	})
	if next == 0 {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[next:], "\n") + "\n" + strings.Join(lines[:next], "\n")
}

// Keep a short final sentence intact. Mark a wrapped fragment when the latest
// sentence is itself too wide for the inline preview.
func thinkingPreview(line string, width int) string {
	line = strings.Join(strings.Fields(ansi.Strip(line)), " ")
	if ansi.StringWidth(line) <= width {
		return line
	}
	end := strings.TrimRight(line, ".!?。！？")
	if i := strings.LastIndexAny(end, ".!?。！？"); i >= 0 {
		_, size := utf8.DecodeRuneInString(line[i:])
		next := line[i+size:]
		if (size > 1 || strings.HasPrefix(next, " ")) && ansi.StringWidth(strings.TrimSpace(next)) <= width {
			return strings.TrimSpace(next)
		}
	}
	return ansi.Truncate("… "+wrapTail(line, max(1, width-2), 1), width, "…")
}
