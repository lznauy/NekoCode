// message_user.go — UserMessageItem：用户消息渲染。
package message

import (
	"strings"

	"nekocode/interaction/tui/styles"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type UserMessageItem struct {
	content string
	sty     *styles.Styles
	cache   cachedRender
}

func NewUserMessageItem(sty *styles.Styles, content string) *UserMessageItem {
	return &UserMessageItem{content: content, sty: sty}
}

func (m *UserMessageItem) Render(width int) string {
	cw := fullMessageWidth(width)
	if m.cache.width == cw && m.cache.rendered != "" {
		return m.cache.rendered
	}
	padding, marker := 1, " › "
	if cw < 7 {
		padding, marker = 0, "› "
	}
	if cw < 4 {
		marker = ""
	}
	contentW := cw - 2*padding - ansi.StringWidth(marker)
	body := renderUserBody(m.content, contentW)
	indent := strings.Repeat(" ", ansi.StringWidth(marker))
	bg := lipgloss.Color("#242424")
	prompt := m.sty.Yellow.Bold(true).Background(bg).Render(marker)
	// The marker ends with an SGR reset, so restore the row background for the text after it.
	body = prompt + ansi.NewStyle().BackgroundColor(bg).String() + strings.ReplaceAll(body, "\n", "\n"+indent)
	block := lipgloss.NewStyle().
		Width(cw).
		MaxWidth(cw).
		Padding(1, padding).
		Background(bg).
		Render(body)
	out := strings.TrimRight(block, "\n")
	m.cache.rendered = out
	m.cache.width = cw
	m.cache.height = strings.Count(out, "\n") + 1
	return out
}

func (m *UserMessageItem) Height(width int) int {
	if m.cache.width != fullMessageWidth(width) || m.cache.height == 0 {
		m.Render(width)
	}
	return m.cache.height
}

func renderUserBody(content string, width int) string {
	// Replace only Glamour's document margins with the prompt gutter.
	// Code indentation, list nesting and table alignment belong to the body.
	document := renderMarkdownDocument(content, max(10, width+2*defaultMargin))
	lines := strings.Split(ansi.Strip(document), "\n")
	margin := strings.Repeat(" ", defaultMargin)
	for i, line := range lines {
		lines[i] = strings.TrimRight(strings.TrimPrefix(line, margin), " ")
	}
	body := strings.Trim(strings.Join(lines, "\n"), "\n")
	return ansi.Hardwrap(body, width, true)
}
