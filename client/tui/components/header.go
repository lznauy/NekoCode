// header.go — compact operational status for cache, context and worktree health.
package components

import (
	"fmt"
	"strconv"
	"strings"

	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"
	"nekocode/internal/text"
	"nekocode/protocol"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

var (
	headerAddedStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color(styles.DiffGreen))
	headerDeletedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(styles.Red))
)

type Header struct {
	Language i18n.Language
	Width    int
	Version  string

	cacheHit      int
	cacheMiss     int
	contextTokens int
	contextBudget int
	compactionAt  int
	workspace     protocol.WorkspaceChanges
	topTrack      string
}

type headerStatusProfile struct {
	averageLabel string
	compact      bool
	tight        bool
	workspace    int
}

const (
	workspaceHidden = iota
	workspaceCompact
	workspaceVerbose
)

func NewHeader(width int, version string) *Header {
	return &Header{Width: width, Version: version}
}

func (h *Header) SetWidth(width int) { h.Width = width }
func (h *Header) Height() int {
	if h.Width >= 16 {
		return 3
	}
	return 2
}

func (h *Header) SetContext(used, budget, compactionAt, cacheHit, cacheMiss int) {
	h.contextTokens = used
	h.contextBudget = budget
	h.compactionAt = compactionAt
	h.cacheHit = cacheHit
	h.cacheMiss = cacheMiss
}

func (h *Header) SetWorkspace(changes protocol.WorkspaceChanges) { h.workspace = changes }

// SetTopTrack embeds a pre-rendered horizontal scrollbar track (width-2 cells)
// into the framed header's top border. Pass "" to render a plain top border.
func (h *Header) SetTopTrack(track string) { h.topTrack = track }

func (h *Header) View() string {
	w := max(1, h.Width)
	if w < 16 {
		content := h.fitContent(w)
		inset := 0
		if w >= 3 && lipgloss.Width(content) <= w-2 {
			inset = 1
		}
		innerWidth := w - inset*2
		content = ansi.Truncate(content, innerWidth, "…")
		margin := strings.Repeat(" ", inset)
		line := styles.BorderStyle.Render(strings.Repeat(styles.Horizontal, w))
		return margin + content + strings.Repeat(" ", max(0, innerWidth-lipgloss.Width(content))) + margin +
			"\n" + line + "\n"
	}

	innerWidth := w - 2
	pad := ""
	if innerWidth >= 4 {
		pad = " "
	}
	contentWidth := innerWidth - 2*len(pad)
	content := ansi.Truncate(h.fitContent(contentWidth), contentWidth, "…")
	trail := strings.Repeat(" ", max(0, contentWidth-lipgloss.Width(content)))

	topLeft, topRight, bottomLeft, bottomRight := "╭", "╮", "╰", "╯"
	if styles.Horizontal == "-" {
		topLeft, topRight, bottomLeft, bottomRight = "+", "+", "+", "+"
	}
	top := styles.BorderStyle.Render(topLeft + strings.Repeat(styles.Horizontal, innerWidth) + topRight)
	if h.topTrack != "" && lipgloss.Width(h.topTrack) == innerWidth {
		top = styles.BorderStyle.Render(topLeft) + h.topTrack + styles.BorderStyle.Render(topRight)
	}
	vert := styles.BorderStyle.Render(styles.Vertical)
	mid := vert + pad + content + trail + pad + vert
	bot := styles.BorderStyle.Render(bottomLeft + strings.Repeat(styles.Horizontal, innerWidth) + bottomRight)
	return top + "\n" + mid + "\n" + bot + "\n"
}

func (h *Header) fitContent(width int) string {
	profiles := []headerStatusProfile{
		{averageLabel: h.Language.Text("平均命中 ", "Average hit rate "), workspace: workspaceVerbose},
		{averageLabel: h.Language.Text("平均 ", "Avg "), compact: true, workspace: workspaceCompact},
		{averageLabel: h.Language.Text("均", "Avg"), compact: true, tight: true, workspace: workspaceCompact},
		{averageLabel: h.Language.Text("平均 ", "Avg "), compact: true},
		{averageLabel: h.Language.Text("均", "Avg"), compact: true, tight: true},
		{compact: true},
	}
	for _, profile := range profiles {
		status := separator() + h.status(profile)
		for _, showVersion := range []bool{true, false} {
			content := h.brand(showVersion) + status
			if lipgloss.Width(content) <= width {
				return content
			}
		}
	}
	// In a split pane, keep the context reading as a complete unit.
	cat := headerCat()
	label := h.Language.Text("上下文 ", "Ctx ")
	value := text.FormatTokens(h.contextTokens)
	if h.contextBudget > 0 {
		value = fmt.Sprintf("%d%%", percentOf(h.contextTokens, h.contextBudget))
	}
	context := headerReading(label, value)
	for _, content := range []string{h.brand(false) + separator() + context, cat + separator() + context, context, cat} {
		if lipgloss.Width(content) <= width {
			return content
		}
	}
	return styles.PrimaryStyle.Render(styles.MainBullet)
}

func headerCat() string {
	return styles.CatBodyStyle.Render("(=") + styles.CatEyeStyle.Render("^.^") + styles.CatBodyStyle.Render("=)")
}

func (h *Header) brand(showVersion bool) string {
	brand := headerCat() + " " + styles.PrimaryStyle.Bold(true).Render("NEKOCODE")
	if showVersion && h.Version != "" {
		// Version already carries its tag prefix ("v0.4.8", or "dev" for
		// local builds); prepending another "v" printed "vv0.4.8".
		brand += " " + styles.SubtleStyle.Render(h.Version)
	}
	return brand
}

func (h *Header) status(profile headerStatusProfile) string {
	parts := make([]string, 0, 4)
	if profile.averageLabel != "" {
		parts = append(parts, headerReading(profile.averageLabel, hitRatio(h.cacheHit, h.cacheMiss, h.cacheHit+h.cacheMiss > 0)))
	}
	parts = append(parts, h.contextLabel(profile), h.compactionLabel(profile))
	if h.workspace.Available && profile.workspace != workspaceHidden {
		parts = append(parts, h.workspaceLabel(profile.workspace == workspaceVerbose))
	}
	return strings.Join(parts, separator())
}

func headerReading(label, value string) string {
	return styles.MutedStyle.Render(label) + styles.BaseStyle.Render(value)
}

func (h *Header) contextLabel(profile headerStatusProfile) string {
	percent := percentOf(h.contextTokens, h.contextBudget)
	if profile.compact {
		label := h.Language.Text("上下文 ", "Ctx ")
		if profile.tight {
			label = strings.TrimSpace(label)
		}
		return headerReading(label, fmt.Sprintf("%s/%d%%", text.FormatTokens(h.contextTokens), percent))
	}
	return headerReading(h.Language.Text("上下文 ", "Context "), fmt.Sprintf("%s (%d%%)", text.FormatTokens(h.contextTokens), percent))
}

func (h *Header) compactionLabel(profile headerStatusProfile) string {
	remaining := max(0, h.compactionAt-h.contextTokens)
	if profile.compact {
		label := h.Language.Text("距压 ", "To cmp ")
		if profile.tight {
			label = strings.TrimSpace(label)
		}
		return headerReading(label, fmt.Sprintf("%d%%", percentOf(remaining, h.contextBudget)))
	}
	return headerReading(h.Language.Text("距压缩 ", "To compaction "), fmt.Sprintf("%d%%", percentOf(remaining, h.contextBudget)))
}

func (h *Header) workspaceLabel(verbose bool) string {
	added := headerAddedStyle.Render("+" + formatCount(h.workspace.Added))
	deleted := headerDeletedStyle.Render("−" + formatCount(h.workspace.Deleted))
	if verbose {
		untracked := styles.YellowStyle.Render(formatCount(h.workspace.Untracked))
		return styles.SubtleStyle.Render(h.Language.Text("工作区 ", "Workspace ")) + added + " " + deleted +
			styles.BorderStyle.Render(" · ") + styles.SubtleStyle.Render(h.Language.Text("未跟踪 ", "Untracked ")) + untracked
	}
	untracked := styles.YellowStyle.Render("?" + formatCount(h.workspace.Untracked))
	return styles.SubtleStyle.Render("git ") + strings.Join([]string{added, deleted, untracked}, " ")
}

func formatCount(value int) string {
	digits := strconv.Itoa(max(value, 0))
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

func hitRatio(hit, miss int, reported bool) string {
	if !reported || hit+miss <= 0 {
		return "—"
	}
	return fmt.Sprintf("%.2f%%", float64(hit)*100/float64(hit+miss))
}

func percentOf(value, total int) int {
	if value <= 0 || total <= 0 {
		return 0
	}
	return min(100, int(float64(value)*100/float64(total)+0.5))
}

func separator() string { return styles.BorderStyle.Render(" · ") }
