// suggestions.go — compact command and nested-choice picker below the input.
package components

import (
	"fmt"
	"slices"
	"strings"

	"nekocode/internal/i18n"
	controlruntime "nekocode/runtime"
	"nekocode/tui/styles"

	"github.com/charmbracelet/x/ansi"
)

const maxVisibleSuggestions = 6

type Suggestions struct {
	Language     i18n.Language
	browseRoot   string
	browseDetail bool
	title        string
	empty        string
	items        []controlruntime.CommandMenuItem
	selectedIdx  int
	actionIdx    int
	scrollOff    int
	visible      bool
	partialSlash bool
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
		s.title = s.Language.Text("命令", "Commands")
		if commandPrefix == "$" {
			s.title = s.Language.Text("技能", "Skills")
		}
		s.visible = true
		s.partialSlash = commandPrefix == "/" && prefix != "/" && !s.MatchesInput(prefix)
	}
}

// MatchesInput lets Enter submit the typed command or open its submenu.
func (s *Suggestions) MatchesInput(input string) bool {
	return s.visible && !s.menu && len(s.items) > 0 && s.items[s.selectedIdx].Value == input
}

// PartialSlash reports whether the picker is completing an unfinished command name.
func (s *Suggestions) PartialSlash() bool { return s.visible && s.partialSlash }

func (s *Suggestions) OpenMenu(title, empty string, items []controlruntime.CommandMenuItem) {
	s.reset()
	s.title = title
	s.empty = empty
	s.items = slices.Clone(items)
	s.menu = true
	s.visible = true
	if len(s.items) > 0 {
		s.actionIdx = initialActionIndex(s.items[0])
	}
}

// RefreshMenu replaces an open menu in place and keeps its current row when
// that item still exists. It avoids closing and reopening the picker after a
// state-changing action.
func (s *Suggestions) RefreshMenu(title, empty string, items []controlruntime.CommandMenuItem) {
	selected, ok := s.Selected()
	var actionValue string
	if ok && len(selected.Actions) > 0 {
		actionValue = selected.Actions[s.actionIdx].Value
	}
	s.title, s.empty = title, empty
	s.items = slices.Clone(items)
	s.actionIdx = 0
	// Labels can change with the language. A row with a stable key may
	// also change its command when toggled or when its revision changes.
	index := slices.IndexFunc(items, func(item controlruntime.CommandMenuItem) bool {
		switch {
		case selected.Key != "":
			return item.Key == selected.Key
		case selected.Value != "":
			return item.Value == selected.Value
		default:
			return selected.Label != "" && item.Label == selected.Label
		}
	})
	if index < 0 {
		s.selectedIdx = min(s.selectedIdx, max(0, len(items)-1))
		s.statusHint = ""
		if len(items) > 0 {
			s.actionIdx = initialActionIndex(items[s.selectedIdx])
		}
	} else {
		s.selectedIdx = index
		s.actionIdx = initialActionIndex(items[index])
		for j, action := range items[index].Actions {
			if action.Value == actionValue {
				s.actionIdx = j
				break
			}
		}
	}
	lastPage := max(0, len(items)-maxVisibleSuggestions)
	s.scrollOff = min(s.scrollOff, s.selectedIdx, lastPage)
	s.scrollOff = max(s.scrollOff, s.selectedIdx-maxVisibleSuggestions+1)
	s.visible, s.menu = true, true
}

func initialActionIndex(item controlruntime.CommandMenuItem) int {
	for i, action := range item.Actions {
		if action.Current {
			return i
		}
	}
	return 0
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
		s.statusHint = s.Language.Text("已是当前选项", "already current")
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
	if s.PartialSlash() {
		// Complete through the normal submenu path, even for a root shortcut
		// that would submit immediately when picked from the full directory.
		item.Value = strings.TrimSpace(item.Value)
		item.Submit = false
	}
	if len(item.Actions) > 0 {
		chosen := item.Actions[s.actionIdx].Item()
		chosen.Current = item.Current && item.Actions[s.actionIdx].Current
		return chosen, true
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
			if s.selectedIdx != i {
				s.actionIdx, s.statusHint = initialActionIndex(item), ""
			}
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
	s.statusHint = s.Language.Text("v 查看完整结果", "v View full result")
	return true
}

func (s *Suggestions) SetStatusHint(hint string) { s.statusHint = hint }

func (s *Suggestions) SetActionHint(hint string) { s.actionHint = hint }

func (s *Suggestions) CycleAction(delta int) bool {
	item, ok := s.Selected()
	if !ok || len(item.Actions) == 0 {
		return false
	}
	s.statusHint = ""
	s.actionIdx = (s.actionIdx + delta + len(item.Actions)) % len(item.Actions)
	return true
}

func (s *Suggestions) Cycle(delta int) {
	if !s.visible || len(s.items) == 0 {
		return
	}
	s.statusHint = ""
	s.selectedIdx += delta
	if s.selectedIdx < 0 {
		s.selectedIdx = len(s.items) - 1
	}
	if s.selectedIdx >= len(s.items) {
		s.selectedIdx = 0
	}
	s.actionIdx = initialActionIndex(s.items[s.selectedIdx])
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
	s.partialSlash = false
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
		title = s.Language.Text("选项", "Choices")
	}
	count := ""
	if len(s.items) > maxVisibleSuggestions {
		count = fmt.Sprintf(" · %d/%d", s.selectedIdx+1, len(s.items))
	} else if len(s.items) > 0 && s.browseRoot == "" {
		count = fmt.Sprintf(" · %d", len(s.items))
	}
	header := truncateSuggestion("── "+title, width-ansi.StringWidth(count)) + count
	rule := strings.Repeat(styles.Horizontal, max(0, width-ansi.StringWidth(header)-1))

	var b strings.Builder
	var detail string
	b.WriteString(s.sty.Base.Bold(true).Render(truncateSuggestion(header, width)))
	if rule != "" {
		b.WriteByte(' ')
		b.WriteString(s.sty.Border.Render(rule))
	}
	if len(s.items) == 0 {
		empty := s.empty
		if empty == "" {
			empty = s.Language.Text("暂无可选项", "No choices available")
		}
		row := s.sty.Border.Render(styles.Vertical) + " " + s.sty.Muted.Render(truncateSuggestion(empty, width-2))
		b.WriteString("\n" + ansi.Truncate(row, width, "…"))
	} else {
		end := min(s.scrollOff+maxVisibleSuggestions, len(s.items))
		labelWidth := s.visibleLabelWidth(end, width)
		for i := s.scrollOff; i < end; i++ {
			b.WriteByte('\n')
			item := s.items[i]
			selected := i == s.selectedIdx
			row := s.renderRow(item, selected, labelWidth, width)
			description := strings.Join(strings.Fields(item.Description), " ")
			gap := " "
			if len(item.Actions) > 0 {
				gap = "  "
			}
			room := width - ansi.StringWidth(row) - len(gap)
			// Action buttons can crowd out the description. Plain list rows
			// keep it in the same column when the selection moves.
			if selected && len(item.Actions) > 0 && footer == "" && s.statusHint == "" && ansi.StringWidth(description) > room {
				detail = s.sty.Muted.Render(truncateSuggestion(description, width))
			} else if description != "" && room > 0 {
				style := s.sty.Muted
				if s.browseRoot != "" {
					style = s.sty.Base
				}
				row += gap + style.Render(truncateSuggestion(description, room))
			}
			b.WriteString(ansi.Truncate(row, width, "…"))
		}
	}

	if footer != "" {
		fmt.Fprintf(&b, "\n\n%s", footer)
		return b.String()
	}
	if s.statusHint != "" {
		status := strings.Join(strings.Fields(s.statusHint), " ")
		detail = s.sty.Yellow.Render(truncateSuggestion(status, width))
	}
	fmt.Fprintf(&b, "\n%s\n%s", detail, s.renderHints(width))
	return b.String()
}

func (s *Suggestions) renderHints(width int) string {
	item, selected := s.Selected()
	hints := s.Language.Text("↑↓ 移动  Enter 选择  Esc 关闭", "↑↓ move  Enter select  Esc close")
	keys := "↑↓  Enter  Esc"
	switch {
	case s.PartialSlash():
		hints = s.Language.Text("↑↓ 选择  Enter 补全  Esc 后 Enter 发送原文", "↑↓ select  Enter complete  Esc then Enter sends text")
		keys = s.Language.Text("Enter 补全  Esc→Enter 原文", "Enter complete  Esc→Enter text")
	case s.browseDetail:
		hints, keys = s.Language.Text("Esc 返回", "Esc back"), "Esc"
		if len(s.items) > 1 {
			hints = s.Language.Text("↑↓ 浏览  ", "↑↓ browse  ") + hints
			keys = "↑↓  Esc"
		}
	case len(s.items) == 0:
		hints, keys = s.Language.Text("Esc 关闭", "Esc close"), "Esc"
	case s.browseRoot != "":
		hints = s.Language.Text("↑↓ 选择  Enter 查看  Esc 关闭", "↑↓ select  Enter view  Esc close")
	case selected && len(item.Actions) > 1:
		hints = s.Language.Text("↑↓ 选择  ←→ 操作  Enter 确认  Esc 关闭", "↑↓ select  ←→ action  Enter confirm  Esc close")
		keys = "↑↓  ←→  Enter  Esc"
	}

	context := ""
	if selected && item.Key != "" {
		context = s.actionHint
	}
	if ansi.StringWidth(strings.TrimSpace(context+"  "+hints)) > width {
		hints = keys
	}
	if ansi.StringWidth(hints) > width {
		hints = strings.ReplaceAll(keys, "  ", " ")
	}
	if ansi.StringWidth(hints) > width {
		hints = "Esc"
	}
	if context != "" {
		if ansi.StringWidth(context+"  "+hints) > width {
			actions := strings.Split(context, "  ")
			for i, action := range actions {
				actions[i], _, _ = strings.Cut(action, " ")
			}
			context = strings.Join(actions, " ")
		}
		if ansi.StringWidth(context+"  "+hints) <= width {
			return s.sty.Primary.Render(context) + "  " + s.sty.Muted.Render(hints)
		}
	}
	return s.sty.Muted.Render(truncateSuggestion(hints, width))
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
		switch {
		case selected && i == s.actionIdx:
			buttons[i] = s.sty.Primary.Bold(true).Render("[" + action.Label + "]")
		case action.Current:
			buttons[i] = s.sty.Green.Render(action.Label)
		default:
			buttons[i] = s.sty.Muted.Render(action.Label)
		}
	}
	actions := strings.Join(buttons, "  ")
	// Keep management controls beside the item name so they are immediately
	// visible. Right-aligning them makes the primary enable/disable action easy
	// to miss, especially on wide terminal rows.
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
	prefix := railStyle.Render(rail) + " "
	prefixWidth := ansi.StringWidth(prefix + marker)
	suffixWidth := ansi.StringWidth(suffix)
	visibleActions := actions
	fullWidth := prefixWidth + ansi.StringWidth(item.Label) + suffixWidth + 1 + ansi.StringWidth(actions)
	if item.Tag != "" {
		fullWidth += ansi.StringWidth(item.Tag) + 2
	}
	if fullWidth > width {
		action := initialActionIndex(item)
		if selected && s.actionIdx < len(buttons) {
			action = s.actionIdx
		}
		visibleActions = buttons[action]
	}
	if prefixWidth+ansi.StringWidth(item.Label)+suffixWidth+1+ansi.StringWidth(visibleActions) > width {
		// Keep the original hierarchy where there is room; on a very narrow
		// terminal drop only the decorative rail so the full name and action fit.
		prefix = ""
		prefixWidth = ansi.StringWidth(marker)
	}
	showTag := item.Tag != "" && prefixWidth+ansi.StringWidth(item.Label)+suffixWidth+ansi.StringWidth(item.Tag)+3+ansi.StringWidth(visibleActions) <= width
	availableLabel := max(1, width-prefixWidth-suffixWidth-ansi.StringWidth(visibleActions)-1)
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
	if suffix != "" {
		row += s.sty.Green.Render(suffix)
	}
	if showTag {
		tagStyle := s.sty.Muted
		if item.Tag == s.Language.Text("已启用", "Enabled") || item.Tag == s.Language.Text("已就绪", "Ready") {
			tagStyle = s.sty.Green
		}
		row += " " + tagStyle.Render("["+item.Tag+"]")
	}
	separator := " "
	if ansi.StringWidth(row)+1+ansi.StringWidth(visibleActions) > width {
		separator = ""
	}
	row += separator + visibleActions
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
	}
	return ansi.Truncate(prefix, width, "…")
}

func truncateSuggestion(value string, width int) string {
	return ansi.Truncate(value, max(0, width), "…")
}
