// Splash 启动页：ASCII 猫 + 猫眼闪烁动画（blinkCount 驱动）和标题。
// 按 Enter 进入聊天界面。
package components

import (
	"fmt"
	"strings"
	"time"

	"nekocode/interaction/tui/styles"
	"nekocode/util/i18n"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// TickMsg 驱动 Splash 猫眼闪烁的定时消息。
type TickMsg struct{}

// BlinkTick 每 500ms 产生一个 TickMsg。
func BlinkTick() tea.Cmd {
	return tea.Every(time.Millisecond*500, func(t time.Time) tea.Msg { return TickMsg{} })
}

const inputReserved = 8 // One-line composer with shortcut hints, plus two separator lines.

type Splash struct {
	Language i18n.Language
	width    int
	height   int
	blink    bool
}

func NewSplash(width, height int) *Splash {
	return &Splash{width: width, height: height}
}

func (s *Splash) SetSize(width, height int) {
	s.width = width
	s.height = height
}

func (s *Splash) Blink() {
	s.blink = !s.blink
}

func (s *Splash) View() string {
	w := max(1, s.width)
	available := max(1, s.height-inputReserved)

	center := lipgloss.NewStyle().Width(w).Align(lipgloss.Center)
	if available < 6 || w < 27 {
		title := ansi.Truncate(styles.PrimaryStyle.Bold(true).Render("NEKOCODE"), w, "")
		return strings.Repeat("\n", (available-1)/2) + center.Render(title)
	}
	cat := s.renderCat()
	title := s.renderTitle()
	sep := s.renderSeparator()
	subtitle := s.renderSubtitle()

	var lines []string

	// Cat: block-center to preserve internal structure.
	catLines := strings.Split(cat, "\n")
	maxCatW := 0
	for _, l := range catLines {
		if cw := lipgloss.Width(l); cw > maxCatW {
			maxCatW = cw
		}
	}
	catPad := max(0, (w-maxCatW)/2)
	for _, l := range catLines {
		lines = append(lines, strings.Repeat(" ", catPad)+l)
	}

	for line := range strings.SplitSeq(title, "\n") {
		lines = append(lines, center.Render(line))
	}
	lines = append(lines, center.Render(sep))
	lines = append(lines, center.Render(subtitle))

	contentBlock := strings.Join(lines, "\n")
	topPad := max(0, (available-len(lines))/2)

	var b strings.Builder
	for range topPad {
		b.WriteString("\n")
	}
	b.WriteString(contentBlock)
	return b.String()
}

func (s *Splash) renderCat() string {
	// Black cat with glowing teal eyes
	//
	//      /\___/\
	//     ( o   o )

	body := styles.CatBodyStyle
	eyeStyle := styles.CatEyeStyle
	if s.blink {
		eyeStyle = styles.SubtleStyle // dim eyes on blink, keeps width constant
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", body.Render(" /\\___/\\"))
	fmt.Fprintf(&b, "%s%s%s%s%s\n", body.Render("( "), eyeStyle.Render("o"), body.Render(" . "), eyeStyle.Render("o"), body.Render(" )"))

	return b.String()
}

func (s *Splash) renderTitle() string {
	return styles.PrimaryStyle.Bold(true).Render("N E K O C O D E")
}

func (s *Splash) renderSeparator() string {
	seg := strings.Repeat(styles.Horizontal, 12)
	return styles.MutedStyle.Render(seg) + styles.PrimaryStyle.Render(" ◆ ") + styles.MutedStyle.Render(seg)
}

func (s *Splash) renderSubtitle() string {
	return styles.MutedStyle.Render(s.Language.Text("可以开始聊天了  >^.^<", "Ready to chat  >^.^<"))
}
