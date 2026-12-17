// message_assistant.go — 助手消息渲染。
package message

import (
	"strings"
	"sync"

	"nekocode/client/tui/components/block"
	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"
	"nekocode/protocol"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type AssistantMessageItem struct {
	conversation    bool
	language        i18n.Language
	roleLabel       string
	content         string
	renderedContent string
	reasoning       string
	footer          string
	telemetry       *protocol.Metrics
	blocks          []block.ContentBlock
	sty             *styles.Styles
	cache           cachedRender
	mu              sync.Mutex
}

// NewConversationReply summarizes commands only in the main transcript.
// Task panels retain individual tool cards.
func NewConversationReply(sty *styles.Styles, content string) *AssistantMessageItem {
	return &AssistantMessageItem{content: content, sty: sty, conversation: true}
}

func (m *AssistantMessageItem) SetLanguage(language i18n.Language) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.language == language {
		return
	}
	m.language = language
	m.cache = cachedRender{}
}

func (m *AssistantMessageItem) SetRoleLabel(label string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.roleLabel = label
	m.cache = cachedRender{}
}

func NewAssistantMessageItem(sty *styles.Styles, content string) *AssistantMessageItem {
	return &AssistantMessageItem{content: content, sty: sty}
}

func (m *AssistantMessageItem) SetRenderedContent(content string) {
	m.mu.Lock()
	m.renderedContent = content
	m.cache = cachedRender{}
	m.mu.Unlock()
}

func (m *AssistantMessageItem) SetReasoning(reasoning string) {
	m.mu.Lock()
	m.reasoning = reasoning
	m.cache = cachedRender{}
	m.mu.Unlock()
}

func (m *AssistantMessageItem) SetBlocks(blocks []block.ContentBlock) {
	m.mu.Lock()
	m.blocks = blocks
	m.cache = cachedRender{}
	m.mu.Unlock()
}

func (m *AssistantMessageItem) Blocks() []block.ContentBlock {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.blocks
}

func (m *AssistantMessageItem) SetFooter(footer string) {
	m.mu.Lock()
	m.footer = footer
	m.cache = cachedRender{}
	m.mu.Unlock()
}

func (m *AssistantMessageItem) SetTelemetry(telemetry protocol.Metrics) {
	m.mu.Lock()
	m.telemetry = &telemetry
	m.cache = cachedRender{}
	m.mu.Unlock()
}

func (m *AssistantMessageItem) Render(width int) string {
	m.mu.Lock()
	defer m.mu.Unlock()

	cw := fullMessageWidth(width)
	contentW := cw

	heading := ""
	if label := strings.Join(strings.Fields(ansi.Strip(m.roleLabel)), " "); label != "" {
		indent := min(4, cw-1)
		label = ansi.Truncate(label, cw-indent, "…")
		heading = strings.Repeat(" ", indent) + m.sty.Base.Bold(true).Render(label)
		if lipgloss.Width(heading) < cw {
			heading += " "
		}
	}
	msgParts := []string{heading + m.sty.Border.Render(strings.Repeat(styles.Horizontal, cw-lipgloss.Width(heading)))}

	if len(m.blocks) > 0 {
		cards := block.RenderConversationTools(m.blocks, contentW, m.sty, m.language, m.conversation)
		if cards != "" {
			msgParts = append(msgParts, cards)
		}
	}
	if reasoning := strings.TrimSpace(m.reasoning); reasoning != "" {
		thinking := strings.TrimSpace(RenderMarkdown(reasoning, max(contentW-4, 10)))
		if thinking != "" {
			msgParts = append(msgParts,
				"  "+m.sty.Muted.Render(m.language.Text("思考", "Thinking")),
				m.sty.Muted.Render(indentLines(thinking, "    ")),
			)
		}
	}

	raw := m.content
	if m.renderedContent != "" {
		raw = m.renderedContent
	}
	bodyW := max(contentW-4, 10)
	body := strings.Trim(renderDocument(raw, bodyW, true), "\n")
	if body != "" {
		if len(m.blocks) > 0 {
			msgParts = append(msgParts, "")
		}
		msgParts = append(msgParts, renderAssistantBody(body, bodyW, m.sty))
	}
	if m.footer != "" {
		msgParts = append(msgParts, "", "  "+styles.SubtleStyle.Render(m.footer))
	}
	if m.telemetry != nil {
		msgParts = append(msgParts, "", renderTelemetryFooter(*m.telemetry, contentW, m.sty))
	}
	if heading != "" && len(msgParts) > 1 && msgParts[1] != "" {
		msgParts[0] += "\n"
	}

	msgBlock := lipgloss.NewStyle().
		Width(cw).
		MaxWidth(cw).
		Render(lipgloss.JoinVertical(lipgloss.Left, msgParts...))

	m.cache.rendered = msgBlock
	m.cache.width = cw
	m.cache.height = len(strings.Split(msgBlock, "\n"))
	return msgBlock
}

func indentLines(text, prefix string) string {
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n")
}

func (m *AssistantMessageItem) Height(width int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	cw := fullMessageWidth(width)
	if m.cache.height > 0 && m.cache.width == cw {
		return m.cache.height
	}
	// 缓存无效时执行一次渲染来计算真实高度。
	m.mu.Unlock()
	_ = m.Render(width)
	m.mu.Lock()
	return m.cache.height
}

// List markers are already rendered by Glamour. Keep their nesting and
// align wrapped text under the first word rather than under the marker.
func listMarkerWidth(text string) int {
	if strings.HasPrefix(text, "• ") {
		return 2
	}
	digits, _, ok := strings.Cut(text, ". ")
	if ok && len(digits) > 0 && len(digits) <= 9 && strings.Trim(digits, "0123456789") == "" {
		return len(digits) + 2
	}
	return 0
}

func renderAssistantBody(body string, width int, sty *styles.Styles) string {
	margin := strings.Repeat(" ", defaultMargin)
	var lines []string
	hanging := 0
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimPrefix(line, margin)
		plain := ansi.Strip(line)
		text := strings.TrimLeft(plain, " ")
		if strings.TrimSpace(text) == "" {
			hanging = 0
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			continue
		}
		prefix := "    "
		marker := listMarkerWidth(text)
		if len(lines) == 0 && marker == 0 {
			prefix = "  " + sty.Teal.Render("•") + " "
		}
		indent := len(plain) - len(text)
		if marker > 0 {
			hanging = indent + marker
		} else if hanging > indent {
			// Only take space from right padding, never clip a word or split a glyph.
			used := ansi.StringWidth(strings.TrimRight(plain, " "))
			pad := min(hanging-indent, max(0, width-used))
			if pad > 0 {
				line = strings.Repeat(" ", pad) + ansi.Truncate(line, width-pad, "")
			}
		}
		lines = append(lines, prefix+line)
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}
