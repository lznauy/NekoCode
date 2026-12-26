package styles

import (
	"strings"

	"charm.land/lipgloss/v2"
)

var (
	shimmerBase = lipgloss.NewStyle().Foreground(lipgloss.Color(fgText))
	shimmerSoft = lipgloss.NewStyle().Foreground(lipgloss.Color("#6bb8aa"))
	shimmerMid  = lipgloss.NewStyle().Foreground(lipgloss.Color(teal))
	shimmerPeak = lipgloss.NewStyle().Foreground(lipgloss.Color("#d8fff6"))
)

// ShimmerText applies a gentle left-to-right highlight sweep across text
// without changing display width or plain rune content.
func ShimmerText(text string, frame int, bold bool) string {
	runes := []rune(text)
	if len(runes) == 0 {
		return ""
	}
	// Advance at ~5 chars/sec (200ms per step) with a calm pause between sweeps.
	step := frame / 2
	cycle := len(runes) + 12
	pos := step % cycle
	if pos < 0 {
		pos += cycle
	}
	base := shimmerBase
	if bold {
		base = base.Bold(true)
	}
	var b strings.Builder
	b.Grow(len(text) * 2)
	var plain strings.Builder
	flushPlain := func() {
		if plain.Len() > 0 {
			b.WriteString(base.Render(plain.String()))
			plain.Reset()
		}
	}
	for i, r := range runes {
		dist := i - pos
		if dist < 0 {
			dist = -dist
		}
		var st lipgloss.Style
		switch dist {
		case 0:
			st = shimmerPeak
		case 1:
			st = shimmerMid
		case 2:
			st = shimmerSoft
		default:
			plain.WriteRune(r)
			continue
		}
		flushPlain()
		if bold {
			st = st.Bold(true)
		}
		b.WriteString(st.Render(string(r)))
	}
	flushPlain()
	return b.String()
}

// PulseDot returns a constant-width (1-cell) breathing status indicator (~1.6s cycle).
func PulseDot(frame int, active, dim lipgloss.Style) string {
	phase := (frame / 4) % 4
	if phase < 0 {
		phase += 4
	}
	switch phase {
	case 0:
		return active.Render("●")
	case 2:
		return dim.Render("○")
	default:
		return active.Render("◉")
	}
}

// ProgressBar renders a sleek fixed-width thin bar with a gently pulsing active tip (~1.2s cycle).
func ProgressBar(done, total, width, frame int, sty *Styles) string {
	if width <= 0 || total <= 0 {
		return ""
	}
	if done < 0 {
		done = 0
	}
	if done > total {
		done = total
	}
	filled := (done * width) / total
	var b strings.Builder
	if filled > 0 {
		fillStyle := sty.Teal
		if done == total {
			fillStyle = sty.Green
		}
		b.WriteString(fillStyle.Render(strings.Repeat("━", filled)))
	}
	rem := width - filled
	if rem > 0 && done < total {
		tipStyle := sty.Teal
		if (frame/6)%2 == 0 {
			tipStyle = sty.CatEye
		}
		b.WriteString(tipStyle.Render("╸"))
		rem--
	}
	if rem > 0 {
		b.WriteString(sty.Border.Render(strings.Repeat("─", rem)))
	}
	return b.String()
}

// CatFace renders the Neko icon with an occasional subtle blink (~every 5s).
func CatFace(frame int, sty *Styles) string {
	blinking := frame > 0 && frame%50 >= 48
	leftEye, rightEye := CatLEye, CatREye
	if blinking {
		leftEye, rightEye = "-", "-"
	}
	return sty.CatBody.Render(CatLeft) +
		sty.CatEye.Render(leftEye) +
		sty.Muted.Render(CatNose) +
		sty.CatEye.Render(rightEye) +
		sty.CatBody.Render(CatRight)
}
