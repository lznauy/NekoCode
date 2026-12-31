// messages.go — Messages 容器：管理消息列表、处理中状态、流式内容分发。
package components

import (
	"sync"

	tea "charm.land/bubbletea/v2"

	"nekocode/internal/i18n"
	"nekocode/protocol"
	"nekocode/tui/components/block"
	"nekocode/tui/components/message"
	"nekocode/tui/components/processing"
	"nekocode/tui/styles"
)

type Messages struct {
	*List
	Processing         bool
	Follow             bool
	sty                *styles.Styles
	language           i18n.Language
	processingItem     *processing.ProcessingItem
	renderingSuspended bool
	pendingFollow      bool
	processingDirty    bool
	historyPageOlder   bool
	historyPageNewer   bool
	historyBefore      int
	historyEnd         int
	historyTotal       int
	historySequences   []int
	onHistoryPage      func(int) tea.Cmd
	mu                 sync.Mutex
}

func NewMessages(width, height int, sty *styles.Styles) *Messages {
	l := NewList()
	l.SetSize(width, height)
	l.SetGap(1)

	return &Messages{
		List:   l,
		Follow: true,
		sty:    sty,
	}
}

// SetRenderingSuspended keeps receiving data while an overlay displays a
// snapshot. Resuming defers the accumulated scroll work until the next view.
func (m *Messages) SetRenderingSuspended(suspended bool) {
	m.renderingSuspended = suspended
}

func (m *Messages) followToBottom() {
	if m.renderingSuspended || m.processingDirty {
		m.pendingFollow = true
		return
	}
	m.pendingFollow = false
	m.ScrollToBottom()
}

func (m *Messages) flushPendingRendering() {
	if m.processingDirty {
		m.processingDirty = false
		if idx := len(m.Items()) - 1; idx >= 0 {
			m.InvalidateItem(idx)
		}
	}
	if m.pendingFollow {
		m.pendingFollow = false
		if m.Follow {
			m.ScrollToBottom()
		}
	}
}

func (m *Messages) Render() string {
	m.flushPendingRendering()
	return m.List.Render()
}

func (m *Messages) SetLanguage(language i18n.Language) {
	if m.language == language {
		return
	}
	m.language = language
	for _, item := range m.Items() {
		if localized, ok := item.(interface{ SetLanguage(i18n.Language) }); ok {
			localized.SetLanguage(language)
		}
	}
	m.Invalidate()
}

func (m *Messages) SetSize(width, height int) {
	m.List.SetSize(width, height)
}

func (m *Messages) SetProcessing(on bool) {
	m.mu.Lock()
	m.Processing = on
	follow := m.Follow
	if on && m.processingItem == nil {
		m.processingItem = processing.NewProcessingItem(m.sty)
		m.processingItem.SetLanguage(m.language)
		m.AppendItems(m.processingItem)
		if m.Follow {
			m.followToBottom()
		}
	} else if !on && m.processingItem != nil {
		anchorIndex, anchorLine := m.ViewportAnchor()
		items := m.Items()
		m.SetItems()
		for _, item := range items {
			if active, ok := item.(*processing.ProcessingItem); ok {
				if history := active.CompactionHistory(); history != nil {
					m.AppendItems(history)
				}
			} else {
				m.AppendItems(item)
			}
		}
		m.processingItem = nil
		if follow {
			m.followToBottom()
		} else {
			// Removing the live status item must not reset an explicit
			// reading position in the preceding conversation.
			m.RestoreViewportAnchor(anchorIndex, anchorLine)
			if m.ScrollY() > max(0, m.TotalContentHeight()-m.Height()) {
				m.ScrollToBottom()
			}
		}
	}
	m.mu.Unlock()
}

// MoveProcessingFrom keeps live output when a prepared history window replaces
// its container. The host calls this on the UI thread after preparation ends.
func (m *Messages) MoveProcessingFrom(previous *Messages) {
	if previous == nil || previous == m {
		return
	}
	previous.mu.Lock()
	item, suspended := previous.processingItem, previous.renderingSuspended
	previous.mu.Unlock()
	m.SetRenderingSuspended(suspended)
	if item == nil {
		return
	}
	previous.SetProcessing(false)
	m.mu.Lock()
	m.processingItem = item
	item.SetLanguage(m.language)
	m.Processing = true
	m.AppendItems(item)
	if m.Follow {
		m.followToBottom()
	}
	m.mu.Unlock()
}

func (m *Messages) SetSpinnerView(view string) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.SetSpinnerView(view) })
}

func (m *Messages) SetSkill(s string) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.SetSkill(s) })
}

func (m *Messages) SetProcessingStatus(text string) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.SetStatusText(text) })
}

func (m *Messages) SetBlocks(blocks []block.ContentBlock) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.SetBlocks(blocks) })
}

func (m *Messages) SetTodos(items []protocol.TodoItem) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.SetTodos(items, "") })
}

func (m *Messages) ProcessStreamText(delta string) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.AppendStreamText(delta) })
}

func (m *Messages) ProcessThinkingText(delta string) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.AppendThinkingText(delta) })
}

// DiscardStreamText drops streamed text that was not an answer, so it never
// reaches the committed blocks.
func (m *Messages) DiscardStreamText() {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.DiscardStreamText() })
}

func (m *Messages) ProcessToolBlock(b block.ContentBlock) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.AddToolBlock(b) })
}

func (m *Messages) UpdateToolPreviewForCall(callID, subID, preview string, decision protocol.ToolDecision) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) {
		p.UpdateToolPreviewForCall(callID, subID, preview, decision)
	})
}

func (m *Messages) AccumulatedText() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.processingItem != nil {
		return m.processingItem.OutputText()
	}
	return ""
}

func (m *Messages) AddThinkBlock(content string) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.AddThinkBlock(content) })
}

func (m *Messages) UpdateProcessing(fn func(p *processing.ProcessingItem)) {
	m.mu.Lock()
	if m.processingItem != nil {
		fn(m.processingItem)
		m.invalidateProcessing()
	}
	m.mu.Unlock()
}

func (m *Messages) AddSubAgent(id, subType string, colorIdx int) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.AddSubAgent(id, subType, colorIdx) })
}

func (m *Messages) RemoveSubAgent(id string) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.RemoveSubAgent(id) })
}

func (m *Messages) FinishToolCall(callID, subID, output string, isError bool) {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.FinishToolCall(callID, subID, output, isError) })
}

func (m *Messages) ClearProcessing() {
	m.UpdateProcessing(func(p *processing.ProcessingItem) { p.Clear() })
}

func (m *Messages) ProcessingBlocks() []block.ContentBlock {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.processingItem != nil {
		return m.processingItem.Blocks()
	}
	return nil
}

func (m *Messages) invalidateProcessing() {
	m.processingDirty = true
	if m.Follow {
		m.pendingFollow = true
	}
	if !m.renderingSuspended {
		m.flushPendingRendering()
	}
}

func (m *Messages) AddMessage(msg message.ChatMessage) {
	m.mu.Lock()
	defer m.mu.Unlock()

	item := m.messageItem(msg)
	if m.processingItem != nil {
		// Keep the processing item pinned as the last list item — both
		// invalidateProcessing and the tick animation assume it is final.
		m.InsertItem(len(m.Items())-1, item)
	} else {
		m.AppendItems(item)
	}
	if m.Follow {
		m.followToBottom()
	}
}

func (m *Messages) messageItem(msg message.ChatMessage) Item {
	switch msg.Role {
	case "user":
		return message.NewUserMessageItem(m.sty, msg.Content)
	case "assistant":
		a := message.NewConversationReply(m.sty, msg.Content)
		a.SetLanguage(m.language)
		a.SetRoleLabel(msg.Title)
		a.SetReasoning(msg.Reasoning)
		if msg.RenderedContent != "" {
			a.SetRenderedContent(msg.RenderedContent)
		}
		a.SetBlocks(msg.Blocks)
		if msg.Footer != "" {
			a.SetFooter(msg.Footer)
		}
		if msg.Telemetry != nil {
			a.SetTelemetry(*msg.Telemetry)
		}
		return a
	case "telemetry":
		if msg.Telemetry == nil {
			return message.NewTelemetryMessageItem(m.sty, protocol.Metrics{})
		}
		return message.NewTelemetryMessageItem(m.sty, *msg.Telemetry)
	case "system":
		s := message.NewSystemMessageItem(m.sty, msg.Content)
		if msg.Title != "" {
			s.SetTitle(msg.Title)
		}
		if msg.RenderedContent != "" {
			s.SetRenderedContent(msg.RenderedContent)
		}
		return s
	case "error":
		return message.NewErrorMessageItem(m.sty, msg.Content)
	default:
		return message.NewUserMessageItem(m.sty, msg.Content)
	}
}

func (m *Messages) SetFollow(follow bool) {
	m.mu.Lock()
	m.Follow = follow
	m.mu.Unlock()
}

func (m *Messages) GotoBottom() {
	m.followToBottom()
	m.SetFollow(true)
}

func (m *Messages) Update(msg tea.Msg) (*Messages, tea.Cmd) {
	lines := 0
	switch event := msg.(type) {
	case tea.KeyPressMsg:
		switch event.String() {
		case "up":
			lines = -1
		case "down":
			lines = 1
		case "pgup":
			lines = -m.Height()
		case "pgdown":
			lines = m.Height()
		}
	case tea.MouseMsg:
		switch event.Mouse().Button {
		case tea.MouseWheelUp:
			lines = -3
		case tea.MouseWheelDown:
			lines = 3
		}
	}
	if m.onHistoryPage != nil {
		if lines < 0 && m.historyPageOlder && m.offsetIdx == 0 && m.offsetLine == 0 ||
			lines > 0 && m.historyPageNewer && m.AtBottom() {
			return m, m.onHistoryPage(lines)
		}
	}
	if lines < 0 {
		m.ScrollBy(lines)
		if m.Processing {
			m.SetFollow(false)
		}
	} else if lines > 0 {
		m.ScrollBy(lines)
	}

	if m.AtBottom() {
		m.SetFollow(true)
	} else if !m.Processing {
		m.SetFollow(false)
	}
	// During processing: if user scrolled away, preserve their choice.
	// If they scroll back to bottom (AtBottom), re-enable follow.

	return m, nil
}

// ReplaceHistoryWindow holds only one disk-backed window. Moving beyond its
// edges asks the host for another window rather than accumulating old pages.
func (m *Messages) ReplaceHistoryWindow(messages []message.ChatMessage, before, end, total int, older, newer bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.historyBefore, m.historyEnd, m.historyTotal = before, end, total
	m.historySequences = make([]int, len(messages))
	for i, msg := range messages {
		m.historySequences[i] = msg.Sequence
	}
	m.onHistoryPage = nil
	items := make([]Item, 0, len(messages))
	for _, msg := range messages {
		items = append(items, m.messageItem(msg))
	}
	m.Processing = false
	m.processingItem = nil
	m.SetItems(items...)
	m.Follow = !newer
	m.historyPageOlder = older
	m.historyPageNewer = newer
	m.followToBottom()
}

func (m *Messages) SetHistoryPageHandler(handler func(int) tea.Cmd) { m.onHistoryPage = handler }

// MarkHistoryStart stops backward paging when older records were all hidden.
func (m *Messages) MarkHistoryStart() {
	m.historyPageOlder = false
	m.historyBefore = 1
}

// ContinueHistoryScroll keeps the first visible transcript row fixed across
// overlapping windows, then applies the key or wheel event that triggered I/O.
func (m *Messages) ContinueHistoryScroll(old *Messages, lines int) {
	index, line := old.ViewportAnchor()
	if index < len(old.historySequences) && old.historySequences[index] > 0 {
		for i, seq := range m.historySequences {
			if seq == old.historySequences[index] {
				m.RestoreViewportAnchor(i, line)
				m.ScrollBy(lines)
				if m.AtBottom() {
					m.ScrollToBottom()
				}
				m.SetFollow(!m.historyPageNewer && m.AtBottom())
				return
			}
		}
	}
	// A byte-limited window can contain just one oversized record.
	if lines > 0 {
		m.ScrollToTop()
	}
	m.SetFollow(false)
}

// ScrollbarMetrics projects the loaded window onto the whole transcript.
// When visible items carry raw transcript sequences, position is derived
// directly from the visible viewport's [topSeq, botSeq] interval so overlapping
// page switches stay continuous and strictly monotonic even across dense tool
// collapses.
func (m *Messages) ScrollbarMetrics() (totalHeight, viewportHeight int, percent float64) {
	m.flushPendingRendering()
	totalHeight, viewportHeight = m.TotalContentHeight(), m.Height()
	percent = m.ScrollPercent()
	span := m.historyEnd - m.historyBefore + 1
	if m.historyBefore < 1 || span < 1 || m.historyTotal < m.historyEnd {
		return
	}
	if topSeq, botSeq, ok := m.sequenceRangeForViewport(viewportHeight); ok {
		total := float64(m.historyTotal)
		switch {
		case !m.historyPageOlder && m.offsetIdx == 0 && m.offsetLine == 0 && totalHeight > viewportHeight:
			percent = 0
		case !m.historyPageNewer && m.AtBottom():
			percent = 1
		case totalHeight <= viewportHeight:
			if !m.historyPageNewer {
				percent = 1
			} else if !m.historyPageOlder {
				percent = 0
			} else if denom := topSeq + (total - botSeq); denom > 0 {
				percent = topSeq / denom
			} else {
				percent = float64(m.historyEnd) / total
			}
		default:
			if denom := topSeq + (total - botSeq); denom > 0 {
				percent = topSeq / denom
			} else {
				percent = 1
			}
		}
		percent = max(0, min(1, percent))
		// Clamp extrapolated lines-per-sequence density so thumb width does not
		// wildly inflate on collapsed tool pages and shrink to 1 cell on prose pages.
		density := float64(max(totalHeight, 1)) / float64(span)
		density = max(0.5, min(4.0, density))
		totalHeight = max(totalHeight, int(density*total))
		if m.historyPageOlder || m.historyPageNewer {
			totalHeight = max(totalHeight, viewportHeight+1)
		}
		return
	}
	start := float64(m.historyBefore-1) / float64(m.historyTotal)
	end := float64(m.historyEnd) / float64(m.historyTotal)
	// A short page has no local scroll offset. Prefer its newest boundary,
	// matching ReplaceHistoryWindow's initial bottom-aligned viewport.
	if totalHeight <= viewportHeight {
		percent = 1
	}
	percent = start + (end-start)*percent
	totalHeight = max(totalHeight, int(float64(max(totalHeight, 1))*float64(m.historyTotal)/float64(span)))
	if m.historyPageOlder || m.historyPageNewer {
		totalHeight = max(totalHeight, viewportHeight+1)
	}
	return
}

func (m *Messages) itemLineSpan(idx int) int {
	h := max(1, m.getItem(idx).height)
	if idx < len(m.items)-1 {
		h += max(m.gap, 0)
	}
	return h
}

func (m *Messages) sequenceBoundsForItem(idx int) (float64, float64) {
	n := len(m.historySequences)
	if n == 0 || idx < 0 {
		return float64(m.historyBefore - 1), float64(m.historyBefore - 1)
	}
	if idx >= n {
		end := float64(m.historyEnd)
		if !m.historyPageNewer {
			end = float64(m.historyTotal)
		}
		return float64(m.historyEnd), end
	}
	start := float64(m.historyBefore - 1)
	if idx > 0 {
		for prev := idx - 1; prev >= 0; prev-- {
			if m.historySequences[prev] > 0 {
				start = float64(m.historySequences[prev])
				break
			}
		}
	}
	end := float64(m.historySequences[idx])
	if idx == n-1 && m.historyEnd > m.historySequences[idx] {
		end = float64(m.historyEnd)
	}
	if end < start {
		end = start
	}
	return start, end
}

func (m *Messages) sequenceAt(idx, line int) float64 {
	if len(m.items) == 0 || idx < 0 {
		return float64(m.historyBefore - 1)
	}
	if idx >= len(m.items) {
		if !m.historyPageNewer {
			return float64(m.historyTotal)
		}
		return float64(m.historyEnd)
	}
	start, end := m.sequenceBoundsForItem(idx)
	span := m.itemLineSpan(idx)
	frac := max(0, min(1, float64(line)/float64(span)))
	return start + (end-start)*frac
}

func (m *Messages) sequenceRangeForViewport(viewportHeight int) (topSeq, botSeq float64, ok bool) {
	if len(m.historySequences) == 0 || m.historyBefore < 1 || m.historyTotal < m.historyEnd {
		return 0, 0, false
	}
	hasSeq := false
	for _, seq := range m.historySequences {
		if seq > 0 {
			hasSeq = true
			break
		}
	}
	if !hasSeq {
		return 0, 0, false
	}
	topSeq = m.sequenceAt(m.offsetIdx, m.offsetLine)
	rem := max(1, viewportHeight)
	idx := m.offsetIdx
	line := m.offsetLine
	for idx < len(m.items) {
		span := m.itemLineSpan(idx)
		avail := span - line
		if rem <= avail {
			botSeq = m.sequenceAt(idx, line+rem)
			return topSeq, max(topSeq, botSeq), true
		}
		rem -= avail
		idx++
		line = 0
	}
	if !m.historyPageNewer {
		botSeq = float64(m.historyTotal)
	} else {
		botSeq = float64(m.historyEnd)
	}
	return topSeq, max(topSeq, botSeq), true
}

// HistoryWindowBytes conservatively counts source and rendered string bytes.
// It is a cache budget, not a measurement of total process RSS.
func (m *Messages) HistoryWindowBytes(messages []message.ChatMessage) int {
	n := 0
	for _, msg := range messages {
		n += len(msg.Content) + len(msg.RenderedContent) + len(msg.Reasoning)
		for _, b := range msg.Blocks {
			n += len(b.Content) + len(b.ToolArgs)
		}
	}
	m.cacheMu.RLock()
	defer m.cacheMu.RUnlock()
	for _, item := range m.cache {
		for _, line := range item.lines {
			n += len(line)
		}
	}
	return n
}
