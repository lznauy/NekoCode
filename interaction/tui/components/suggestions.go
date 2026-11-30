// suggestions.go — compact command and nested-choice picker below the input.
package components

import (
	"fmt"
	"strings"

	"nekocode/interaction/tui/styles"
	controlruntime "nekocode/runtime"

	"github.com/charmbracelet/x/ansi"
)

const maxVisibleSuggestions = 6

type Suggestions struct {
	browseRoot   string
	browseDetail bool
	title        string
	empty        string
	items        []controlruntime.CommandMenuItem
	selectedIdx  int
	actionIdx    int
	scrollOff    int
	visible      bool
	menu         bool
	actionHint   string
	statusHint   string
	sty          *styles.Styles
}

func NewSuggestions(sty *styles.Styles) *Suggestions {
	return &Suggestions{sty: sty}
}

func (s *Suggestions) Refresh(prefix string, commands []controlruntime.CommandMenuItem) {
	s.reset()
	commandPrefix := suggestionPrefix(prefix)
	if commandPrefix == "" {
		return
	}

	p := strings.TrimPrefix(prefix, commandPrefix)
	for _, item := range commands {
		display := commandDisplayName(item.Value)
		if !strings.HasPrefix(display, commandPrefix) {
			continue
		}
		if strings.HasPrefix(strings.TrimPrefix(display, commandPrefix), p) {
			item.Value = display
			if item.Label == "" {
				item.Label = display
			}
			s.items = append(s.items, item)
			if item.Value == prefix {
				s.selectedIdx = len(s.items) - 1
				s.scrollOff = max(0, s.selectedIdx-maxVisibleSuggestions+1)
			}
		}
	}
	if len(s.items) > 0 {
		s.title = "Commands"
		s.visible = true
	}
}

// MatchesInput lets Enter submit the typed command or open its submenu.
func (s *Suggestions) MatchesInput(input string) bool {
	return s.visible && !s.menu && len(s.items) > 0 && s.items[s.selectedIdx].Value == input
}

func (s *Suggestions) OpenMenu(title, empty string, items []controlruntime.CommandMenuItem) {
	s.reset()
	s.title = title
	s.empty = empty
	s.items = append([]controlruntime.CommandMenuItem(nil), items...)
	s.menu = true
	s.visible = true
}

// RefreshMenu replaces an open menu in place and keeps its current row when
// that item still exists. It avoids closing and reopening the picker after a
// state-changing action.
func (s *Suggestions) RefreshMenu(title, empty string, items []controlruntime.CommandMenuItem) {
	selectedKey, selectedLabel, actionValue := "", "", ""
	if item, ok := s.Selected(); ok {
		selectedKey, selectedLabel = item.Key, item.Label
		if len(item.Actions) > 0 {
			actionValue = item.Actions[s.actionIdx].Value
		}
	}
	s.title = title
	s.empty = empty
	s.items = append([]controlruntime.CommandMenuItem(nil), items...)
	s.selectedIdx, s.actionIdx = min(s.selectedIdx, max(0, len(items)-1)), 0
	for i, item := range s.items {
		if (selectedKey != "" && item.Key == selectedKey) || (selectedKey == "" && item.Label == selectedLabel) {
			s.selectedIdx = i
			for j, action := range item.Actions {
				if action.Value == actionValue {
					s.actionIdx = j
					break
				}
			}
			break
		}
	}
	lastPage := max(0, len(items)-maxVisibleSuggestions)
	s.scrollOff = min(s.scrollOff, s.selectedIdx, lastPage)
	s.scrollOff = max(s.scrollOff, s.selectedIdx-maxVisibleSuggestions+1)
	s.visible, s.menu = true, true
}

func suggestionPrefix(value string) string {
	if strings.HasPrefix(value, "/") {
		return "/"
	}
	if strings.HasPrefix(value, "$") {
		return "$"
	}
	return ""
}

func commandDisplayName(name string) string {
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, "$") {
		return name
	}
	return "/" + name
}

func (s *Suggestions) Accept() (controlruntime.CommandMenuItem, bool) {
	item, ok := s.Choice()
	if !ok {
		return item, false
	}
	if item.Current {
		// Already active: keep the picker open and tell the user why nothing
		// happened instead of submitting a redundant switch.
		s.statusHint = "already current"
		return item, false
	}
	if item.RefreshMenu == "" {
		s.Hide()
	}
	return item, true
}

// Choice returns the command Enter would select, without closing the menu.
// The queue uses the same choice when a user defers a command with Tab.
func (s *Suggestions) Choice() (controlruntime.CommandMenuItem, bool) {
	if !s.visible || len(s.items) == 0 {
		return controlruntime.CommandMenuItem{}, false
	}
	item := s.items[s.selectedIdx]
	if !item.Current && len(item.Actions) > 0 {
		return item.Actions[s.actionIdx].Item(), true
	}
	return item, true
}

// Selected returns the currently highlighted menu item without closing the
// picker. It is used by contextual actions such as deleting a saved session.
func (s *Suggestions) Selected() (controlruntime.CommandMenuItem, bool) {
	if !s.visible || !s.menu || len(s.items) == 0 {
		return controlruntime.CommandMenuItem{}, false
	}
	return s.items[s.selectedIdx], true
}

// SetBrowser keeps read-only navigation inside the picker, including detail pages.
func (s *Suggestions) SetBrowser(root string, detail bool) {
	s.browseRoot, s.browseDetail = root, detail
}

func (s *Suggestions) BrowseRoot() string { return s.browseRoot }

func (s *Suggestions) SelectValue(value string) {
	for i, item := range s.items {
		if item.Value == value || value != "" && (item.Key == value || item.Label == value) {
			s.selectedIdx = i
			s.scrollOff = max(0, i-maxVisibleSuggestions+1)
			return
		}
	}
}

// SetSelectedDetail keeps a completed check on the same agent row.
func (s *Suggestions) SetSelectedDetail(label, detail string) bool {
	item, ok := s.Selected()
	if !ok || item.Label != label {
		return false
	}
	first, _, _ := strings.Cut(detail, "\n")
	s.items[s.selectedIdx].Description = first
	s.statusHint = "v 查看完整结果"
	return true
}

func (s *Suggestions) SetStatusHint(hint string) { s.statusHint = hint }

func (s *Suggestions) SetActionHint(hint string) { s.actionHint = hint }

func (s *Suggestions) CycleAction(delta int) bool {
	item, ok := s.Selected()
	if !ok || len(item.Actions) == 0 {
		return false
	}
	s.actionIdx = (s.actionIdx + delta + len(item.Actions)) % len(item.Actions)
	return true
}

func (s *Suggestions) Cycle(delta int) {
	if !s.visible || len(s.items) == 0 {
		return
	}
	s.statusHint = ""
	s.actionIdx = 0
	s.selectedIdx += delta
	if s.selectedIdx < 0 {
		s.selectedIdx = len(s.items) - 1
	}
	if s.selectedIdx >= len(s.items) {
		s.selectedIdx = 0
	}
	if s.selectedIdx < s.scrollOff {
		s.scrollOff = s.selectedIdx
	}
	if s.selectedIdx >= s.scrollOff+maxVisibleSuggestions {
		s.scrollOff = s.selectedIdx - maxVisibleSuggestions + 1
	}
}

func (s *Suggestions) Visible() bool { return s.visible }
func (s *Suggestions) IsMenu() bool  { return s.visible && s.menu }
func (s *Suggestions) Hide()         { s.reset() }

func (s *Suggestions) reset() {
	s.browseRoot, s.browseDetail = "", false
	s.title = ""
	s.empty = ""
	s.items = nil
	s.selectedIdx = 0
	s.actionIdx = 0
	s.scrollOff = 0
	s.visible = false
	s.menu = false
	s.actionHint = ""
	s.statusHint = ""
}

func (s *Suggestions) Height() int {
	if !s.visible {
		return 0
	}
	n := len(s.items)
	if n == 0 {
		n = 1
	}
	if n > maxVisibleSuggestions {
		n = maxVisibleSuggestions
	}
	return n + 3 // title + rows + breathing room + key hints
}

func (s *Suggestions) View(width int) string {
	return s.ViewWithFooter(width, "")
}

// ViewWithFooter replaces the menu hints with a contextual inline editor.
func (s *Suggestions) ViewWithFooter(width int, footer string) string {
	if !s.visible {
		return ""
	}
	width = max(width, 1)
	title := s.title
	if title == "" {
		title = "Choices"
	}
	header := fmt.Sprintf("── %s", title)
	if len(s.items) > 0 && s.browseRoot == "" {
		header += fmt.Sprintf(" · %d", len(s.items))
	}
	header += " " + strings.Repeat(styles.Horizontal, max(0, width-ansi.StringWidth(header)-1))

	var b strings.Builder
	headerStyle := s.sty.Subtle
	if s.browseRoot != "" {
		headerStyle = s.sty.Base.Bold(true)
	}
	b.WriteString(headerStyle.Render(truncateSuggestion(header, width)))
	if len(s.items) == 0 {
		empty := s.empty
		if empty == "" {
			empty = "No choices available"
		}
		row := s.sty.Border.Render(styles.Vertical) + " " + s.sty.Muted.Render(truncateSuggestion(empty, width-2))
		b.WriteString("\n" + ansi.Truncate(row, width, "…"))
	} else {
		end := min(s.scrollOff+maxVisibleSuggestions, len(s.items))
		labelWidth := s.visibleLabelWidth(end, width)
		for i := s.scrollOff; i < end; i++ {
			b.WriteByte('\n')
			b.WriteString(ansi.Truncate(s.renderRow(s.items[i], i == s.selectedIdx, labelWidth, width), width, "…"))
		}
	}

	if footer != "" {
		fmt.Fprintf(&b, "\n\n%s", footer)
		return b.String()
	}
	b.WriteString("\n\n")
	b.WriteString(s.renderHints(width))
	return b.String()
}

func (s *Suggestions) renderHints(width int) string {
	hints := "↑↓ move  enter select  esc close"
	if s.browseRoot != "" {
		hints = "↑↓ 选择  Enter 查看  Esc 关闭"
		if s.browseDetail {
			hints = "Esc 返回"
			if len(s.items) > 1 {
				hints = "↑↓ 浏览  " + hints
			}
		}
	}
	if item, ok := s.Selected(); ok && len(item.Actions) > 1 {
		hints = "↑↓ 选择  ←→ 操作  Enter 确认  Esc 关闭"
		if ansi.StringWidth(hints) > width {
			hints = "↑↓  ←→  Enter  Esc"
		}
	}
	if s.statusHint != "" {
		hints = s.sty.Yellow.Render(s.statusHint) + "  " + hints
	}
	if item, ok := s.Selected(); ok && item.Key != "" && s.actionHint != "" {
		context := s.sty.Primary.Render(s.actionHint) + "  "
		if ansi.StringWidth(context+hints) > width && s.statusHint == "" {
			hints = "↑↓  enter  esc"
		}
		hints = context + hints
	}
	if s.scrollOff > 0 || s.scrollOff+maxVisibleSuggestions < len(s.items) {
		position := fmt.Sprintf("  %d/%d", s.selectedIdx+1, len(s.items))
		if ansi.StringWidth(hints+position) <= width {
			hints += position
		}
	}
	return ansi.Truncate(s.sty.Subtle.Render(hints), width, "…")
}

func (s *Suggestions) visibleLabelWidth(end, width int) int {
	labelWidth := 0
	for i := s.scrollOff; i < end; i++ {
		labelWidth = max(labelWidth, ansi.StringWidth(s.items[i].Label))
	}
	if s.browseRoot != "" {
		return min(labelWidth, max(0, width-6))
	}
	return min(labelWidth, max(0, min(width-6, max(8, width/3))))
}

func (s *Suggestions) renderRow(item controlruntime.CommandMenuItem, selected bool, labelWidth, width int) string {
	if len(item.Actions) == 0 {
		return s.renderRowText(item, selected, labelWidth, width)
	}
	buttons := make([]string, len(item.Actions))
	for i, action := range item.Actions {
		buttons[i] = s.sty.Muted.Render(action.Label)
		if selected && i == s.actionIdx {
			buttons[i] = s.sty.Primary.Bold(true).Render("[" + action.Label + "]")
		}
	}
	actions := strings.Join(buttons, "  ")
	// Keep management controls beside the item name so they are immediately
	// visible. Right-aligning them makes the primary enable/disable action easy
	// to miss, especially on wide terminal rows.
	rail, marker := styles.Vertical, "  "
	railStyle, labelStyle := s.sty.Border, s.sty.Muted
	if item.Current {
		marker, labelStyle = "✓ ", s.sty.Green
	}
	if selected {
		rail, marker = styles.HeavyVert, "▸ "
		railStyle, labelStyle = s.sty.Primary.Bold(true), s.sty.Primary.Bold(true)
	}
	prefix := railStyle.Render(rail) + " "
	prefixWidth := ansi.StringWidth(prefix + marker)
	visibleActions := actions
	fullWidth := prefixWidth + ansi.StringWidth(item.Label) + 1 + ansi.StringWidth(actions)
	if item.Tag != "" {
		fullWidth += ansi.StringWidth(item.Tag) + 2
	}
	if fullWidth > width {
		action := 0
		if selected && s.actionIdx < len(buttons) {
			action = s.actionIdx
		}
		visibleActions = buttons[action]
	}
	if prefixWidth+ansi.StringWidth(item.Label)+1+ansi.StringWidth(visibleActions) > width {
		// Keep the original hierarchy where there is room; on a very narrow
		// terminal drop only the decorative rail so the full name and action fit.
		prefix = ""
		prefixWidth = ansi.StringWidth(marker)
	}
	showTag := item.Tag != "" && prefixWidth+ansi.StringWidth(item.Label)+ansi.StringWidth(item.Tag)+3+ansi.StringWidth(visibleActions) <= width
	availableLabel := max(1, width-prefixWidth-ansi.StringWidth(visibleActions)-1)
	if showTag {
		availableLabel -= ansi.StringWidth(item.Tag) + 3
	}
	label := item.Label
	if ansi.StringWidth(label) > availableLabel {
		label = truncateSuggestion(label, availableLabel)
	}
	identityWidth := min(labelWidth, availableLabel)
	label += strings.Repeat(" ", max(0, identityWidth-ansi.StringWidth(label)))
	row := prefix + labelStyle.Render(marker+label)
	if showTag {
		tagStyle := s.sty.Muted
		if item.Tag == "已启用" || item.Tag == "已就绪" {
			tagStyle = s.sty.Green
		}
		row += " " + tagStyle.Render("["+item.Tag+"]")
	}
	separator := " "
	if ansi.StringWidth(row)+1+ansi.StringWidth(visibleActions) > width {
		separator = ""
	}
	row += separator + visibleActions
	if item.Description != "" && ansi.StringWidth(row)+2 < width {
		row += "  " + s.sty.Subtle.Render(truncateSuggestion(item.Description, width-ansi.StringWidth(row)-2))
	}
	return ansi.Truncate(row, width, "…")
}

func (s *Suggestions) renderRowText(item controlruntime.CommandMenuItem, selected bool, labelWidth, width int) string {
	rail, marker := styles.Vertical, "  "
	railStyle, labelStyle := s.sty.Border, s.sty.Muted
	suffix := ""
	if item.Current {
		marker, labelStyle = "✓ ", s.sty.Green
	}
	if selected {
		rail, marker = styles.HeavyVert, "▸ "
		railStyle, labelStyle = s.sty.Primary.Bold(true), s.sty.Primary.Bold(true)
		if item.Current {
			suffix = " ✓"
		}
	}
	label := truncateSuggestion(item.Label, labelWidth)
	label += strings.Repeat(" ", max(0, labelWidth-ansi.StringWidth(label)))
	prefix := railStyle.Render(rail) + " " + labelStyle.Render(marker+label)
	used := 1 + 1 + 2 + labelWidth
	if suffix != "" {
		prefix += s.sty.Green.Render(suffix)
		used += ansi.StringWidth(suffix)
	}
	if item.Tag != "" && width-used >= 4 {
		tag := "[" + truncateSuggestion(item.Tag, width-used-3) + "]"
		prefix += " " + s.sty.Muted.Render(tag)
		used += 1 + ansi.StringWidth(tag)
	}
	if item.Description == "" || width-used < 8 {
		return prefix
	}
	description := truncateSuggestion(item.Description, width-used-1)
	descriptionStyle := s.sty.Subtle
	if s.browseRoot != "" {
		descriptionStyle = s.sty.Base
	}
	return prefix + " " + descriptionStyle.Render(description)
}

func truncateSuggestion(value string, width int) string {
	return ansi.Truncate(value, max(0, width), "…")
}
