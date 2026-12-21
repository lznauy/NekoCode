package components

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"
	controlruntime "nekocode/runtime"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	charLimit               = 32768
	maxInputLines           = 8
	promptCols              = 2
	largePasteCharThreshold = 1000
	largePasteLineThreshold = maxInputLines
)

type pastedBlock struct {
	marker    string
	content   string
	start     int
	imagePath string
}

type InputImageAttachment struct {
	Label string
	Path  string
}

// InputDraft preserves text, paste markers, image bindings and cursor position.
type InputDraft struct {
	displayText  string
	pastedBlocks []pastedBlock
	nextPasteID  int
	nextImageID  int
	cursorOffset int
}

func NewTextDraft(text string) *InputDraft {
	return &InputDraft{displayText: text, cursorOffset: utf8.RuneCountInString(text)}
}

type Input struct {
	Language        i18n.Language
	demandInput     bool
	modeLabel       string
	modeOneShot     bool
	taskObserver    bool
	activityHistory bool
	notice          string
	textarea        textarea.Model
	width           int
	cachedLayout    *inputLayout
	visibleRows     int
	preferredColumn int
	permissionMode  string
	model           string
	reasoningEffort string
	sending         bool
	history         []string
	historyIdx      int
	savedDraft      *InputDraft
	historyActive   bool
	pastedBlocks    []pastedBlock
	nextPasteID     int
	nextImageID     int
	onImageRemoved  func(string)
	draftGeneration uint64
}

func NewInput(width int) *Input {
	ta := textarea.New()
	ta.Placeholder = "Type a message..."
	ta.SetVirtualCursor(false)
	ta.Focus()
	ta.CharLimit = charLimit
	ta.MaxHeight = maxInputLines
	ta.MinHeight = 1
	ta.DynamicHeight = true
	ta.ShowLineNumbers = false
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"))

	s := ta.Styles()
	s.Focused.CursorLine = lipgloss.NewStyle()
	s.Focused.Placeholder = styles.MutedStyle
	s.Blurred.Placeholder = styles.MutedStyle
	ta.SetStyles(s)

	prompt := styles.CatEyeStyle.Bold(true).Render("┃ ")
	ta.SetPromptFunc(promptCols, func(info textarea.PromptInfo) string { return prompt })
	ta.SetWidth(max(1, width))

	return &Input{textarea: ta, width: width, preferredColumn: -1}
}

// NewInlineEditor is a multiline field for a panel that draws its own footer.
func NewInlineEditor(width int) *Input {
	i := NewInput(width)
	i.textarea.Placeholder = ""
	i.textarea.MaxHeight = 0
	i.textarea.DynamicHeight = false
	i.textarea.SetVirtualCursor(true)
	s := i.textarea.Styles()
	s.Cursor.Blink = false
	i.textarea.SetStyles(s)
	return i
}

func (i *Input) InlineEditorView(width, height int) string {
	i.SetWidth(width)
	i.textarea.SetHeight(max(1, min(height, maxInputLines)))
	return i.textarea.View()
}

// NewDraftEditor binds Enter to a newline while its parent handles saving.
func NewDraftEditor(width int) *Input {
	i := NewInput(width)
	binding := &i.textarea.KeyMap.InsertNewline
	binding.SetKeys(append(binding.Keys(), "enter")...)
	return i
}

func (i *Input) SetTaskObserver(enabled bool) { i.taskObserver = enabled }

func (i *Input) SetActivityHistory(enabled bool) { i.activityHistory = enabled }

func (i *Input) SetWidth(width int) {
	if i.width != width {
		i.width = width
		i.cachedLayout = nil
		i.preferredColumn = -1
		i.textarea.SetWidth(max(1, width))
	}
}
func (i *Input) Width() int { return i.width }

func (i *Input) Value() string { return strings.TrimRight(i.UntrimmedValue(), "\n\t\r ") }

// DraftGeneration changes when a draft is replaced, cleared or submitted.
// Ordinary edits and additional attachments retain its identity.
func (i *Input) DraftGeneration() uint64 { return i.draftGeneration }

func (i *Input) SetValue(v string) {
	i.releaseDraftImages()
	i.releaseSavedDraftImages()
	i.historyIdx = len(i.history)
	i.historyActive = false
	i.savedDraft = nil
	i.setValue(v)
}

func (i *Input) setValue(v string) {
	i.cachedLayout = nil
	i.preferredColumn = -1
	i.draftGeneration++
	i.pastedBlocks = nil
	i.nextPasteID = 0
	i.nextImageID = 0
	i.textarea.CharLimit = charLimit
	i.setValueCollapsingLargeContent(v)
	i.syncDisplayCharLimit()
}

func (i *Input) SetCursorEnd() {
	i.preferredColumn = -1
	i.textarea.MoveToEnd()
}
func (i *Input) HasContent() bool { return i.textarea.Value() != "" }

func (i *Input) Clear() {
	i.clear(true)
}

func (i *Input) clear(deleteImages bool) {
	i.cachedLayout = nil
	i.preferredColumn = -1
	i.draftGeneration++
	if deleteImages {
		i.releaseDraftImages()
	}
	i.releaseSavedDraftImages()
	i.textarea.Reset()
	i.pastedBlocks = nil
	i.nextPasteID = 0
	i.nextImageID = 0
	i.textarea.CharLimit = charLimit
	i.historyIdx = len(i.history)
	i.savedDraft = nil
	i.historyActive = false
}

func (i *Input) Reset() {
	i.clear(false)
}

func (i *Input) SetImageCleanup(cleanup func(string)) { i.onImageRemoved = cleanup }

func (i *Input) AddImage(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" || i.historyActive || len(i.ImageAttachments()) >= controlruntime.MaxImageAttachments {
		return false
	}
	var marker string
	for {
		i.nextImageID++
		marker = fmt.Sprintf("[Image #%d]", i.nextImageID)
		if !strings.Contains(i.UntrimmedValue(), marker) {
			break
		}
	}
	start := i.cursorRuneOffset()
	cmd, accepted := i.applyTextareaUpdate(tea.PasteMsg{Content: marker})
	_ = cmd
	if !accepted {
		i.nextImageID--
		return false
	}
	i.pastedBlocks = append(i.pastedBlocks, pastedBlock{
		marker: marker, content: marker, start: start, imagePath: path,
	})
	i.syncDisplayCharLimit()
	return true
}

func (i *Input) ImageAttachments() []InputImageAttachment {
	return draftImages(i.pastedBlocks)
}

func draftImages(blocks []pastedBlock) []InputImageAttachment {
	var images []InputImageAttachment
	for _, block := range blocksInDisplayOrder(blocks) {
		if block.imagePath != "" {
			images = append(images, InputImageAttachment{Label: block.marker, Path: block.imagePath})
		}
	}
	return images
}

func (i *Input) SetHistory(entries []string) {
	if i.historyActive {
		i.history = append(i.history[:0], entries...)
		if len(i.history) == 0 {
			i.RestoreDraft(i.savedDraft)
			i.savedDraft = nil
			i.historyIdx = 0
			i.historyActive = false
			return
		}
		// rememberInput appends the currently submitted recalled entry. Keep the
		// saved draft alive until submission succeeds and Reset explicitly
		// transfers or discards it; one Down still returns to that draft.
		i.historyIdx = len(i.history) - 1
		return
	}
	i.releaseSavedDraftImages()
	i.history = append(i.history[:0], entries...)
	i.historyIdx = len(i.history)
	i.historyActive = false
	i.savedDraft = nil
}

func (i *Input) History() []string {
	out := make([]string, len(i.history))
	copy(out, i.history)
	return out
}

func (i *Input) BrowsingHistory() bool { return i.historyActive }

func (i *Input) HistoryUp() {
	if len(i.history) == 0 {
		return
	}
	capturedDraft := false
	if i.historyIdx == len(i.history) {
		i.savedDraft = i.CaptureDraft()
		capturedDraft = true
	}
	if i.historyIdx > 0 {
		if !capturedDraft {
			i.releaseDraftImages()
		}
		i.historyIdx--
		i.setValue(i.history[i.historyIdx])
	}
	i.historyActive = true
}

func (i *Input) HistoryDown() {
	if i.historyIdx >= len(i.history) {
		return
	}
	i.historyIdx++
	if i.historyIdx == len(i.history) {
		i.RestoreDraft(i.savedDraft)
		i.savedDraft = nil
		i.historyActive = false
	} else {
		i.releaseDraftImages()
		i.setValue(i.history[i.historyIdx])
	}
}

func (i *Input) SetSending(sending bool) {
	i.sending = sending
	var text string
	if sending {
		text = styles.MutedStyle.Render("⋯ ")
	} else {
		text = styles.CatEyeStyle.Bold(true).Render("┃ ")
	}
	i.textarea.SetPromptFunc(promptCols, func(info textarea.PromptInfo) string { return text })
}

func (i *Input) SetLanguage(language i18n.Language) {
	i.Language = language
	i.SetDemandInput(i.demandInput)
}

func (i *Input) SetDemandInput(enabled bool) {
	i.demandInput = enabled
	i.textarea.Placeholder = i.Language.Text("输入消息…", "Type a message...")
	if enabled {
		i.textarea.Placeholder = i.Language.Text("输入新需求…", "New request…")
	}
}

func (i *Input) SetInteractionMode(label string, oneShot bool) {
	i.modeLabel, i.modeOneShot = label, oneShot
}

func (i *Input) modeValue() string {
	label := i.modeLabel
	if label == "" {
		label = "Standard"
	}
	if i.modeOneShot {
		label = i.Language.Option(label) + "*"
	}
	style := styles.TealStyle
	if label != "Standard" {
		style = styles.YellowStyle.Bold(true)
	}
	return style.Render(i.Language.Option(label))
}

func (i *Input) modeControl(compact bool) string {
	prefix := i.Language.Text("模式：", "Mode: ")
	if compact {
		prefix = i.Language.Text("模:", "M:")
	}
	return styles.SubtleStyle.Render(prefix) + i.modeValue()
}

// SetPermissionMode sets the permission mode shown in the footer.
func (i *Input) SetPermissionMode(mode string) { i.permissionMode = mode }

// SetModel sets the current model shown in the footer after Perm.
// Empty hides the field.
func (i *Input) SetModel(model string) { i.model = model }

// SetReasoningEffort sets the configured model effort shown after Model.
// Empty means the provider/model default and is rendered as Auto.
func (i *Input) SetReasoningEffort(effort string) { i.reasoningEffort = strings.TrimSpace(effort) }

func (i *Input) Update(msg tea.Msg) (*Input, tea.Cmd) {
	switch m := msg.(type) {
	case tea.PasteMsg:
		return i.updatePaste(m.Content)
	case tea.KeyPressMsg:
		if key.Matches(m, i.textarea.KeyMap.LinePrevious) || key.Matches(m, i.textarea.KeyMap.LineNext) {
			step := 1
			if key.Matches(m, i.textarea.KeyMap.LinePrevious) {
				step = -1
			}
			i.moveVisualRow(step)
			return i, nil
		}
		i.preferredColumn = -1
		if m.String() == "enter" && !key.Matches(m, i.textarea.KeyMap.InsertNewline) {
			return i, nil
		}
		if (key.Matches(m, i.textarea.KeyMap.DeleteCharacterBackward) || key.Matches(m, i.textarea.KeyMap.DeleteWordBackward)) && i.deletePastedBlockAtCursor(true) {
			return i, nil
		}
		if (key.Matches(m, i.textarea.KeyMap.DeleteCharacterForward) || key.Matches(m, i.textarea.KeyMap.DeleteWordForward)) && i.deletePastedBlockAtCursor(false) {
			return i, nil
		}
		backward := key.Matches(m, i.textarea.KeyMap.CharacterBackward) || key.Matches(m, i.textarea.KeyMap.DeleteCharacterBackward)
		deleting := key.Matches(m, i.textarea.KeyMap.DeleteCharacterBackward) || key.Matches(m, i.textarea.KeyMap.DeleteCharacterForward)
		if backward || deleting || key.Matches(m, i.textarea.KeyMap.CharacterForward) {
			if i.editGrapheme(backward, deleting) {
				return i, nil
			}
		}
	}
	cmd, _ := i.applyTextareaUpdate(msg)
	return i, cmd
}

func (i *Input) updatePaste(content string) (*Input, tea.Cmd) {
	remaining := max(0, charLimit-utf8.RuneCountInString(i.UntrimmedValue()))
	content = sanitizeInputLimit(content, remaining)
	if content == "" {
		return i, nil
	}

	if !isLargePaste(content) {
		cmd, _ := i.applyTextareaUpdate(tea.PasteMsg{Content: content})
		return i, cmd
	}

	marker := i.newPasteMarker(content)
	if utf8.RuneCountInString(marker) >= utf8.RuneCountInString(content) {
		cmd, _ := i.applyTextareaUpdate(tea.PasteMsg{Content: content})
		return i, cmd
	}
	cmd, _ := i.insertPasteMarker(marker, content)
	return i, cmd
}

// PasteVerbatim inserts the entire clipboard text or leaves the draft unchanged.
// A marker holds text the terminal editor would transform, such as literal tabs.
func (i *Input) PasteVerbatim(content string) (tea.Cmd, bool) {
	remaining := charLimit - utf8.RuneCountInString(i.UntrimmedValue())
	if utf8.RuneCountInString(content) > remaining {
		return nil, false
	}
	visible := content
	if strings.Count(content, "\n") >= maxInputLines || sanitizeInputLimit(content, remaining) != content || strings.ContainsRune(content, utf8.RuneError) {
		visible = i.newPasteMarker(content)
	}
	// The underlying widget counts existing wide characters by display width.
	if i.textarea.Length()+utf8.RuneCountInString(visible) > i.textarea.CharLimit {
		return nil, false
	}
	if visible != content {
		return i.insertPasteMarker(visible, content)
	}
	return i.applyTextareaUpdate(tea.PasteMsg{Content: content})
}

func (i *Input) insertPasteMarker(marker, content string) (tea.Cmd, bool) {
	start := i.cursorRuneOffset()
	i.nextPasteID++
	cmd, accepted := i.applyTextareaUpdate(tea.PasteMsg{Content: marker})
	if !accepted {
		return cmd, false
	}
	i.pastedBlocks = append(i.pastedBlocks, pastedBlock{marker: marker, content: content, start: start})
	i.syncDisplayCharLimit()
	return cmd, true
}

func (i *Input) setValueCollapsingLargeContent(value string) {
	value = sanitizeInputLimit(value, charLimit)
	if !isLargePaste(value) {
		i.textarea.SetValue(value)
		return
	}
	marker := i.newPasteMarker(value)
	if utf8.RuneCountInString(marker) >= utf8.RuneCountInString(value) {
		i.textarea.SetValue(value)
		return
	}
	i.nextPasteID++
	i.pastedBlocks = append(i.pastedBlocks, pastedBlock{marker: marker, content: value, start: 0})
	i.textarea.SetValue(marker)
}

func (i *Input) newPasteMarker(content string) string {
	lines := strings.Count(content, "\n") + 1
	return fmt.Sprintf("[Pasted Content #%d: %d lines, %d chars]", i.nextPasteID+1, lines, utf8.RuneCountInString(content))
}

// UntrimmedValue retains argument separators while matching command suggestions.
func (i *Input) UntrimmedValue() string {
	return expandDraft(i.textarea.Value(), i.pastedBlocks)
}

func blocksInDisplayOrder(pasted []pastedBlock) []pastedBlock {
	if len(pasted) < 2 {
		return pasted
	}
	blocks := append([]pastedBlock(nil), pasted...)
	sort.Slice(blocks, func(a, b int) bool { return blocks[a].start < blocks[b].start })
	return blocks
}

func expandDraft(text string, pasted []pastedBlock) string {
	display := []rune(text)
	var expanded strings.Builder
	position := 0
	for _, block := range blocksInDisplayOrder(pasted) {
		marker := []rune(block.marker)
		end := block.start + len(marker)
		if block.start < position || block.start < 0 || end > len(display) || string(display[block.start:end]) != block.marker {
			continue
		}
		expanded.WriteString(string(display[position:block.start]))
		expanded.WriteString(block.content)
		position = end
	}
	expanded.WriteString(string(display[position:]))
	return truncateRunes(expanded.String(), charLimit)
}

func (i *Input) applyTextareaUpdate(msg tea.Msg) (tea.Cmd, bool) {
	i.cachedLayout = nil
	i.preferredColumn = -1
	i.syncDisplayCharLimit()
	before := i.textarea.Value()
	beforeCursor := i.cursorRuneOffset()
	var cmd tea.Cmd
	i.textarea, cmd = i.textarea.Update(msg)
	if !i.reconcileDisplayEdit(before, i.textarea.Value(), beforeCursor) {
		i.textarea.SetValue(before)
		i.setCursorRuneOffset(beforeCursor)
		i.syncDisplayCharLimit()
		return cmd, false
	}
	i.syncDisplayCharLimit()
	return cmd, true
}

// reconcileDisplayEdit keeps paste blocks bound to one exact occurrence. An
// edit may happen before or after a marker, but never inside its visible text.
func (i *Input) reconcileDisplayEdit(before, after string, editCursor int) bool {
	if before == after {
		return true
	}
	oldRunes, newRunes := []rune(before), []rune(after)
	prefix := 0
	suffix := 0
	delta := len(newRunes) - len(oldRunes)
	// Insertions are unambiguous when anchored to the cursor. This matters when
	// the inserted text happens to be identical to a marker next to it.
	if delta > 0 && editCursor >= 0 && editCursor <= len(oldRunes) &&
		editCursor+delta <= len(newRunes) &&
		string(newRunes[:editCursor])+string(newRunes[editCursor+delta:]) == before {
		prefix = editCursor
		suffix = len(oldRunes) - editCursor
	} else {
		for prefix < len(oldRunes) && prefix < len(newRunes) && oldRunes[prefix] == newRunes[prefix] {
			prefix++
		}
		for suffix < len(oldRunes)-prefix && suffix < len(newRunes)-prefix && oldRunes[len(oldRunes)-1-suffix] == newRunes[len(newRunes)-1-suffix] {
			suffix++
		}
	}
	oldEnd := len(oldRunes) - suffix
	for _, block := range i.pastedBlocks {
		end := block.start + utf8.RuneCountInString(block.marker)
		deletesMarker := prefix < end && oldEnd > block.start
		insertsInsideMarker := prefix == oldEnd && prefix > block.start && prefix < end
		if deletesMarker || insertsInsideMarker {
			return false
		}
	}
	newStarts := make([]int, len(i.pastedBlocks))
	for idx := range i.pastedBlocks {
		newStarts[idx] = i.pastedBlocks[idx].start
		if oldEnd <= newStarts[idx] {
			newStarts[idx] += delta
		}
		block := i.pastedBlocks[idx]
		block.start = newStarts[idx]
		marker := []rune(block.marker)
		end := block.start + len(marker)
		if block.start < 0 || end > len(newRunes) || string(newRunes[block.start:end]) != block.marker {
			return false
		}
	}
	for idx := range i.pastedBlocks {
		i.pastedBlocks[idx].start = newStarts[idx]
	}
	return true
}

func (i *Input) deletePastedBlockAtCursor(backward bool) bool {
	if len(i.pastedBlocks) == 0 {
		return false
	}
	display := i.textarea.Value()
	displayRunes := []rune(display)
	cursor := i.cursorRuneOffset()
	for idx, block := range i.pastedBlocks {
		start := block.start
		end := start + utf8.RuneCountInString(block.marker)
		hit := backward && cursor > start && cursor <= end
		if !backward {
			hit = cursor >= start && cursor < end
		}
		if !hit {
			continue
		}

		i.cachedLayout = nil
		i.textarea.SetValue(string(append(displayRunes[:start], displayRunes[end:]...)))
		i.setCursorRuneOffset(start)
		i.pastedBlocks = append(i.pastedBlocks[:idx], i.pastedBlocks[idx+1:]...)
		if block.imagePath != "" && i.onImageRemoved != nil {
			i.onImageRemoved(block.imagePath)
		}
		for later := range i.pastedBlocks {
			if i.pastedBlocks[later].start > start {
				i.pastedBlocks[later].start -= end - start
			}
		}
		i.syncDisplayCharLimit()
		return true
	}
	return false
}

func (i *Input) releaseDraftImages() {
	i.releaseImages(i.pastedBlocks)
}

func (i *Input) releaseSavedDraftImages() {
	if i.savedDraft != nil {
		i.releaseImages(i.savedDraft.pastedBlocks)
	}
}

func (i *Input) releaseImages(blocks []pastedBlock) {
	if i.onImageRemoved == nil {
		return
	}
	for _, block := range blocks {
		if block.imagePath != "" {
			i.onImageRemoved(block.imagePath)
		}
	}
}

func (i *Input) CaptureDraft() *InputDraft {
	return &InputDraft{
		displayText:  i.textarea.Value(),
		pastedBlocks: append([]pastedBlock(nil), i.pastedBlocks...),
		nextPasteID:  i.nextPasteID,
		nextImageID:  i.nextImageID,
		cursorOffset: i.cursorRuneOffset(),
	}
}

func (i *Input) RestoreDraft(draft *InputDraft) {
	i.cachedLayout = nil
	i.preferredColumn = -1
	i.draftGeneration++
	i.releaseDraftImages()
	if draft == nil {
		i.setValue("")
		return
	}
	i.pastedBlocks = append(i.pastedBlocks[:0], draft.pastedBlocks...)
	i.nextPasteID = draft.nextPasteID
	i.nextImageID = draft.nextImageID
	i.textarea.CharLimit = charLimit
	i.textarea.SetValue(draft.displayText)
	i.setCursorRuneOffset(draft.cursorOffset)
	i.syncDisplayCharLimit()
}

func (i *Input) syncDisplayCharLimit() {
	displayLength := utf8.RuneCountInString(i.textarea.Value())
	expandedLength := utf8.RuneCountInString(i.UntrimmedValue())
	hiddenLength := max(0, expandedLength-displayLength)
	i.textarea.CharLimit = max(displayLength, charLimit-hiddenLength)
}

func (i *Input) cursorRuneOffset() int {
	lines := strings.Split(i.textarea.Value(), "\n")
	offset := 0
	for row := 0; row < i.textarea.Line() && row < len(lines); row++ {
		offset += utf8.RuneCountInString(lines[row]) + 1
	}
	return offset + i.textarea.Column()
}

func (i *Input) setCursorRuneOffset(offset int) {
	lines := strings.Split(i.textarea.Value(), "\n")
	i.textarea.MoveToBegin()
	for row, line := range lines {
		lineLen := utf8.RuneCountInString(line)
		if offset <= lineLen || row == len(lines)-1 {
			i.textarea.SetCursorColumn(min(offset, lineLen))
			return
		}
		offset -= lineLen + 1
		i.textarea.CursorEnd()
		i.textarea.CursorDown()
	}
}

func isLargePaste(content string) bool {
	return utf8.RuneCountInString(content) >= largePasteCharThreshold || strings.Count(content, "\n")+1 > largePasteLineThreshold
}

func sanitizeInputLimit(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	var clean strings.Builder
	clean.Grow(min(len(value), limit*4))
	written := 0
	writeRune := func(r rune) bool {
		if written == limit {
			return false
		}
		clean.WriteRune(r)
		written++
		return true
	}
	for offset := 0; offset < len(value) && written < limit; {
		r, size := utf8.DecodeRuneInString(value[offset:])
		offset += size
		switch {
		case r == utf8.RuneError && size == 1:
			continue
		case r == '\r':
			if offset < len(value) && value[offset] == '\n' {
				offset++
			}
			writeRune('\n')
		case r == '\n':
			writeRune('\n')
		case r == '\t':
			for spaces := 0; spaces < 4 && written < limit; spaces++ {
				writeRune(' ')
			}
		case unicode.IsControl(r):
			continue
		default:
			writeRune(r)
		}
	}
	return clean.String()
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func (i *Input) View() string { return i.ViewWithQueueHint(i.sending) }

func (i *Input) ViewWithQueueHint(showQueue bool) string {
	w := max(1, i.width)

	tv := i.TextView()

	prefix := styles.BorderStyle.Render(styles.Vertical + " ")
	if showQueue {
		prefix += styles.TealStyle.Render(i.Language.Text("Tab 排队", "Tab queue")) + styles.SubtleStyle.Render(" · ")
	}
	footer := prefix + i.modeControl(false)
	permission := "Manual"
	permissionStyle := styles.TealStyle
	switch i.permissionMode {
	case "full":
		permission = "FULL"
		permissionStyle = styles.RedStyle.Bold(true)
		footer += styles.SubtleStyle.Render(i.Language.Text(" · 权限：", " · Perm: ")) + permissionStyle.Render(i.Language.Option(permission))
	case "manual", "":
		footer += styles.SubtleStyle.Render(i.Language.Text(" · 权限：", " · Perm: ")) + permissionStyle.Render(i.Language.Option(permission))
	default:
		permission = i.permissionMode
		// Auto mode delegates approval decisions to the judge: make it stand
		// out (muted gray read as "inactive") without the alarm-red of FULL.
		permissionStyle = styles.YellowStyle.Bold(true)
		footer += styles.SubtleStyle.Render(i.Language.Text(" · 权限：", " · Perm: ")) + permissionStyle.Render(i.Language.Option(permission))
	}
	if i.model != "" {
		effort := i.displayReasoningEffort()
		footer += styles.SubtleStyle.Render(i.Language.Text(" · 推理：", " · Effort: ")) + styles.YellowStyle.Render(i.Language.Option(effort))
		footer += styles.SubtleStyle.Render(i.Language.Text(" · 模型：", " · Model: ")) + styles.CatEyeStyle.Render(i.model)
	}

	if lipgloss.Width(footer) > w-1 {
		compact := prefix + i.modeControl(true)
		compact += styles.SubtleStyle.Render(i.Language.Text(" · 权:", " · P:")) + permissionStyle.Render(i.Language.Option(permission))
		// Keep unrestricted permissions visible even when the row is too
		// narrow for the other metadata.
		if i.permissionMode == "full" && lipgloss.Width(compact) > w-1 {
			perm := permissionStyle.Render(i.Language.Option(permission))
			compact = prefix + i.modeControl(true) + " " + perm
			if lipgloss.Width(compact) > w-1 {
				compact = i.modeControl(true) + " " + perm
				if lipgloss.Width(compact) > w-1 {
					compact = ansi.Truncate(i.modeValue(), max(0, w-2-lipgloss.Width(perm)), "") + " " + perm
				}
			}
		}
		if i.model != "" {
			compact += styles.SubtleStyle.Render(i.Language.Text(" · 推:", " · E:")) + styles.YellowStyle.Render(i.Language.Option(i.displayReasoningEffort())) +
				styles.SubtleStyle.Render(" · ") + styles.CatEyeStyle.Render(i.model)
		}
		footer = compact
	}
	footer = ansi.Truncate(footer, max(1, w-1), "")
	pad := max(0, w-lipgloss.Width(footer)-1)

	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", i.topBorder(w))
	fmt.Fprintf(&b, "%s\n\n", tv)
	fmt.Fprintf(&b, "%s%s%s\n", footer, strings.Repeat(" ", pad), styles.BorderStyle.Render(styles.Vertical))
	b.WriteString(styles.BorderStyle.Render(strings.Repeat(styles.Horizontal, w)))
	return b.String()
}

func (i *Input) SetNotice(notice string) {
	i.notice = strings.Join(strings.Fields(ansi.Strip(notice)), " ")
}

func (i *Input) topBorder(width int) string {
	rule := func(n int) string { return styles.BorderStyle.Render(strings.Repeat(styles.Horizontal, n)) }
	tr := i.Language.Text
	var hints, keys []string
	add := func(label, key string) {
		key = styles.TealStyle.Render(key)
		hints = append(hints, styles.BaseStyle.Render(label)+" "+key)
		keys = append(keys, key)
	}
	if i.activityHistory {
		add(tr("轮次", "Turns"), "Alt+T")
	}
	if i.taskObserver {
		add(tr("任务", "Tasks"), "Ctrl+G")
	}
	add(tr("待办", "Todos"), "Alt+P")
	row := strings.Join(hints, "   ")
	if lipgloss.Width(row) > width {
		row = strings.Join(hints, " ")
	}
	if lipgloss.Width(row) > width {
		row = strings.Join(keys, "   ")
	}
	if lipgloss.Width(row) > width {
		row = strings.Join(keys, " ")
	}
	if lipgloss.Width(row) > width {
		// Keep one complete shortcut on very narrow terminals.
		row = keys[0]
		if i.taskObserver {
			row = styles.TealStyle.Render("Ctrl+G")
		}
		if lipgloss.Width(row) > width {
			return rule(width)
		}
	}
	spare := width - lipgloss.Width(row)
	if spare < 4 {
		return strings.Repeat(" ", spare) + row
	}
	right := min(2, (spare-2)/2)
	leftSpace := spare - right - 2
	if i.notice != "" && leftSpace >= 10 {
		const (
			gap     = 2
			minLeft = 2
			badgeW  = 2 // "✦ "
		)
		maxNotice := leftSpace - gap - minLeft - badgeW - 2
		if maxNotice >= 4 {
			text := ansi.Truncate(i.notice, maxNotice, "…")
			styled := styles.TealStyle.Render("✦ ") + styles.BaseStyle.Render(text)
			leftRule := leftSpace - gap - lipgloss.Width(styled) - 2
			return rule(leftRule) + " " + styled + " " + rule(gap) + " " + row + " " + rule(right)
		}
	}
	return rule(leftSpace) + " " + row + " " + rule(right)
}

func (i *Input) displayReasoningEffort() string {
	if i.reasoningEffort == "" {
		return "Auto"
	}
	return i.reasoningEffort
}

func (i *Input) Init() tea.Cmd { return tea.Batch(textarea.Blink, BlinkTick()) }

func (d *InputDraft) Value() string {
	return strings.TrimRight(expandDraft(d.displayText, d.pastedBlocks), "\n\t\r ")
}
func (d *InputDraft) Preview() string                { return d.displayText }
func (d *InputDraft) Images() []InputImageAttachment { return draftImages(d.pastedBlocks) }
