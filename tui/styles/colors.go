// 色彩体系：深夜书房主题 — teal 点缀（#4ec9b0）、User 暗金（#c9a96e）、
// 正文、操作提示与装饰线使用独立的灰阶。
// Styles struct + DefaultStyles() + 包级便捷变量。
package styles

import (
	"image/color"
	"sync/atomic"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
)

var activeColorProfile atomic.Int32

func init() {
	activeColorProfile.Store(int32(colorprofile.TrueColor))
}

// SetColorProfile records the active terminal color profile reported by Bubble
// Tea so color helpers avoid 256-color quantization into the grayscale ramp.
func SetColorProfile(profile colorprofile.Profile) {
	activeColorProfile.Store(int32(profile))
}

// ColorProfile returns the active terminal color profile (defaults to TrueColor).
func ColorProfile() colorprofile.Profile {
	return colorprofile.Profile(activeColorProfile.Load())
}

// SubColors are reused cyclically when concurrency exceeds the palette size.
var SubColors = [8]string{
	"#e57373", "#81c784", "#64b5f6", "#ffb74d",
	"#ba68c8", "#4dd0e1", "#fff176", "#f06292",
}

// Exported color hex values for direct use by other packages.
const (
	Primary     = "#4ec9b0"
	Yellow      = "#c9a96e"
	Red         = "#e06c75"
	Blue        = "#7a8ba0"
	Green       = "#98c379"
	DiffGreen   = "#98c379"
	DiffDelFg   = Red
	DiffAddFg   = DiffGreen
	DiffDelBg   = "#3d1e22"
	DiffAddBg   = "#1b3123"
	DiffLineNum = "#8a8a8a"
)

// DiffDelBgColor returns the deletion-line background tuned for the active
// terminal color profile. In 256-color terminals (e.g. WSL without
// COLORTERM=truecolor), dark truecolor hexes otherwise quantize to gray.
func DiffDelBgColor() color.Color {
	return lipgloss.Complete(ColorProfile())(lipgloss.NoColor{}, lipgloss.Color("52"), lipgloss.Color(DiffDelBg))
}

// DiffAddBgColor returns the addition-line background tuned for the active
// terminal color profile.
func DiffAddBgColor() color.Color {
	return lipgloss.Complete(ColorProfile())(lipgloss.NoColor{}, lipgloss.Color("22"), lipgloss.Color(DiffAddBg))
}

// MessageWidth returns the unified outer width for every chat message block
// (user / assistant / system / error / processing). It tracks the terminal's
// available width so wide terminals can show long output without forced wraps.
func MessageWidth(available int) int {
	return max(available, 1)
}

const (
	fgText   = "#b5b5b5"
	fgMuted  = "#929292"
	fgSubtle = "#767676"
	fgBorder = "#434343"
	teal     = Primary
	blueInt  = Blue
	redInt   = Red
	greenInt = Green
	yellow   = Yellow
	catBody  = "#4ec9b0"
	catEye   = "#7ec8e3"
)

type Styles struct {
	Base      lipgloss.Style
	Muted     lipgloss.Style
	Subtle    lipgloss.Style
	Primary   lipgloss.Style
	Teal      lipgloss.Style
	Blue      lipgloss.Style
	Red       lipgloss.Style
	Green     lipgloss.Style
	Yellow    lipgloss.Style
	Border    lipgloss.Style
	CatBody   lipgloss.Style
	CatEye    lipgloss.Style
	Scrollbar struct {
		Thumb lipgloss.Style
		Track lipgloss.Style
	}
}

func DefaultStyles() Styles {
	s := Styles{
		Base:    lipgloss.NewStyle().Foreground(lipgloss.Color(fgText)),
		Muted:   lipgloss.NewStyle().Foreground(lipgloss.Color(fgMuted)),
		Subtle:  lipgloss.NewStyle().Foreground(lipgloss.Color(fgSubtle)),
		Primary: lipgloss.NewStyle().Foreground(lipgloss.Color(teal)),
		Teal:    lipgloss.NewStyle().Foreground(lipgloss.Color(teal)),
		Blue:    lipgloss.NewStyle().Foreground(lipgloss.Color(blueInt)),
		Red:     lipgloss.NewStyle().Foreground(lipgloss.Color(redInt)),
		Green:   lipgloss.NewStyle().Foreground(lipgloss.Color(greenInt)),
		Yellow:  lipgloss.NewStyle().Foreground(lipgloss.Color(yellow)),
		Border:  lipgloss.NewStyle().Foreground(lipgloss.Color(fgBorder)),
		CatBody: lipgloss.NewStyle().Foreground(lipgloss.Color(catBody)),
		CatEye:  lipgloss.NewStyle().Foreground(lipgloss.Color(catEye)),
	}

	s.Scrollbar.Thumb = lipgloss.NewStyle().Foreground(lipgloss.Color(fgMuted))
	s.Scrollbar.Track = lipgloss.NewStyle().Foreground(lipgloss.Color(fgBorder))

	return s
}

var defaultStyles = DefaultStyles()

var (
	BaseStyle    = defaultStyles.Base
	MutedStyle   = defaultStyles.Muted
	SubtleStyle  = defaultStyles.Subtle
	PrimaryStyle = defaultStyles.Primary
	TealStyle    = defaultStyles.Teal
	YellowStyle  = defaultStyles.Yellow
	RedStyle     = defaultStyles.Red
	GreenStyle   = defaultStyles.Green
	BorderStyle  = defaultStyles.Border
	CatBodyStyle = defaultStyles.CatBody
	CatEyeStyle  = defaultStyles.CatEye
)

// BulletForBlock returns the bullet character and style for a content block.
// The main tool rail and colored sub-agent markers share one column.
func BulletForBlock(subID string, subColor int, tealStyle lipgloss.Style) (string, lipgloss.Style) {
	if subID == "" || subColor < 0 {
		return ToolStart, tealStyle
	}
	c := lipgloss.Color(SubColors[subColor%len(SubColors)])
	return SubBullet, lipgloss.NewStyle().Foreground(c)
}
