// message_reasoning.go — 轻量纯文本思考块渲染（无 Markdown 重解析，无截断）。
package message

import (
	"strings"
	"sync"

	"nekocode/internal/i18n"
	"nekocode/tui/styles"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type ReasoningMessageItem struct {
	language i18n.Language
	content  string
	sty      *styles.Styles
	cache    cachedRender
	mu       sync.Mutex
}

func NewReasoningMessageItem(sty *styles.Styles, content string) *ReasoningMessageItem {
	return &ReasoningMessageItem{content: content, sty: sty}
}

func (m *ReasoningMessageItem) SetLanguage(language i18n.Language) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.language == language {
		return
	}
	m.language = language
	m.cache = cachedRender{}
}

func (m *ReasoningMessageItem) Render(width int) string {
	m.mu.Lock()
	defer m.mu.Unlock()

	cw := fullMessageWidth(width)
	if m.cache.width == cw && m.cache.rendered != "" {
		return m.cache.rendered
	}
	text := compactBlankLines(strings.TrimSpace(ansi.Strip(m.content)))
	if text == "" {
		m.cache = cachedRender{width: cw}
		return ""
	}
	header := m.renderHeader(cw)
	body := m.renderBody(text, cw)
	out := lipgloss.NewStyle().
		Width(cw).
		MaxWidth(cw).
		Render(header + "\n" + body)

	m.cache.rendered = out
	m.cache.width = cw
	m.cache.height = strings.Count(out, "\n") + 1
	return out
}

func (m *ReasoningMessageItem) renderHeader(cw int) string {
	label := m.language.Text("思考", "Thinking")
	if cw < 4 {
		return m.sty.Subtle.Render(ansi.Truncate(label, cw, "…"))
	}
	title := ansi.Truncate(label, cw-2, "…")
	line := "  " + m.sty.Subtle.Render(title)
	if ruleW := cw - 2 - ansi.StringWidth(title) - 1; ruleW > 0 {
		line += " " + m.sty.Border.Render(strings.Repeat(styles.Horizontal, ruleW))
	}
	return line
}

func (m *ReasoningMessageItem) renderBody(text string, cw int) string {
	useRail := cw >= 5
	bodyW := cw
	if useRail {
		bodyW = cw - 4
	}
	wrapped := ansi.Hardwrap(text, max(1, bodyW), true)
	lines := strings.Split(wrapped, "\n")
	rail := "  " + m.sty.Border.Render("│")
	for i, line := range lines {
		if !useRail {
			lines[i] = m.sty.Muted.Render(line)
			continue
		}
		if strings.TrimSpace(line) == "" {
			lines[i] = rail
			continue
		}
		lines[i] = rail + " " + m.sty.Muted.Render(line)
	}
	return strings.Join(lines, "\n")
}

// compactBlankLines collapses runs of multiple blank lines into a single blank
// line so long multi-paragraph reasoning stays readable without wasted height.
func compactBlankLines(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	prevBlank := false
	for _, line := range lines {
		blank := strings.TrimSpace(line) == ""
		if blank {
			if prevBlank {
				continue
			}
			out = append(out, "")
			prevBlank = true
			continue
		}
		prevBlank = false
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func (m *ReasoningMessageItem) Height(width int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	cw := fullMessageWidth(width)
	if m.cache.height > 0 && m.cache.width == cw {
		return m.cache.height
	}
	m.mu.Unlock()
	_ = m.Render(width)
	m.mu.Lock()
	return m.cache.height
}
