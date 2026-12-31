// scrollbar.go — 垂直滚动条指示器。
package components

import (
	"math"
	"strings"

	"nekocode/tui/styles"

	"charm.land/lipgloss/v2"
)

// Scrollbar renders a vertical scroll indicator as an independent component.
// When content fits in the viewport it returns an empty string.
type Scrollbar struct {
	totalHeight    int
	viewportHeight int
	scrollPercent  float64
	sty            *styles.Styles

	cachedView  string
	cachedDirty bool
}

func NewScrollbar(sty *styles.Styles) *Scrollbar {
	return &Scrollbar{sty: sty, cachedDirty: true}
}

func (s *Scrollbar) Update(totalHeight, viewportHeight int, scrollPercent float64) {
	if s.totalHeight == totalHeight && s.viewportHeight == viewportHeight && s.scrollPercent == scrollPercent {
		return
	}
	s.totalHeight = totalHeight
	s.viewportHeight = viewportHeight
	s.scrollPercent = scrollPercent
	s.cachedDirty = true
}

func (s *Scrollbar) View() string {
	if s.totalHeight <= s.viewportHeight || s.viewportHeight <= 0 {
		return ""
	}

	if !s.cachedDirty {
		return s.cachedView
	}

	thumbSize := max(1, s.viewportHeight*s.viewportHeight/s.totalHeight)
	thumbPos := 0
	trackSpace := s.viewportHeight - thumbSize
	if trackSpace > 0 {
		thumbPos = min(trackSpace, int(float64(trackSpace)*s.scrollPercent))
	}

	var sb strings.Builder
	for i := 0; i < s.viewportHeight; i++ {
		if i > 0 {
			sb.WriteString("\n")
		}
		if i >= thumbPos && i < thumbPos+thumbSize {
			sb.WriteString(s.sty.Scrollbar.Thumb.Render(styles.HeavyVert))
		} else {
			sb.WriteString(s.sty.Scrollbar.Track.Render(styles.Vertical))
		}
	}

	s.cachedView = lipgloss.NewStyle().Width(1).Render(sb.String())
	s.cachedDirty = false
	return s.cachedView
}

// ViewHorizontal renders a single-line horizontal scroll indicator across the
// given width. A thumb segment sized proportionally to viewport/total sits at
// a position proportional to scrollPercent; the rest is track. Returns "" when
// content fits the viewport (no scrolling needed).
func (s *Scrollbar) ViewHorizontal(width int) string {
	if s.totalHeight <= s.viewportHeight || s.viewportHeight <= 0 || width <= 0 {
		return ""
	}
	minThumb := 1
	if width >= 20 {
		minThumb = min(width/4, max(4, width/24))
	}
	thumbSize := max(minThumb, width*s.viewportHeight/s.totalHeight)
	if thumbSize > width {
		thumbSize = width
	}
	trackSpace := width - thumbSize
	pct := max(0, min(1, s.scrollPercent))
	thumbPos := 0
	if trackSpace > 0 {
		thumbPos = min(trackSpace, max(0, int(math.Round(float64(trackSpace)*pct))))
	}

	// Slim thumb on a thin rule. Track color matches the header bottom border
	// so the bar reads as an extension of the header line; thumb uses the
	// primary teal accent from the "深夜书房" palette.
	trackStyle := styles.BorderStyle
	thumbStyle := styles.PrimaryStyle
	if s.sty != nil {
		trackStyle = s.sty.Border
		thumbStyle = s.sty.Primary
	}

	var left, right string
	if thumbPos > 0 {
		left = trackStyle.Render(strings.Repeat(styles.Horizontal, thumbPos))
	}
	thumb := thumbStyle.Render(strings.Repeat(styles.Horizontal, thumbSize))
	if rem := trackSpace - thumbPos; rem > 0 {
		right = trackStyle.Render(strings.Repeat(styles.Horizontal, rem))
	}
	return left + thumb + right
}
