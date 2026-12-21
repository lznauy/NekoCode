// processing.go — ProcessingItem：流式渲染 output/thinking 块 + 动态高度。
package processing

import (
	"strconv"
	"strings"

	"nekocode/client/tui/components/block"
	"nekocode/client/tui/components/message"
	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"
	"nekocode/protocol"
)

const (
	thinkLines  = 6 // fixed height for thinking section
	outputLines = 6 // fixed height for output section
	maxActivity = 5 // max visible activity entries
)

type ProcessingItem struct {
	historyAvailable bool
	language         i18n.Language
	liveRowsWidth    int
	liveRowsHeight   int
	liveRows         []string
	activity         liveActivity
	compactions      []*message.CompactionItem
	sty              *styles.Styles
	spinnerView      string
	animFrame        int
	statusText       string
	skill            string
	tokenUsage       string
	compactCount     int
	todos            []protocol.TodoItem
	todoReceipt      string

	blocks       []block.ContentBlock
	thinkingText strings.Builder
	outputText   strings.Builder

	cachedRender                           string
	cachedRenderW                          int
	cachedHeight                           int
	cachedConstrained                      string
	cachedConstrainedW, cachedConstrainedH int

	cachedOutput    string
	cachedOutputW   int
	cachedThinking  string
	cachedThinkingW int

	cachedActivity        string
	cachedActivityW       int
	cachedActivityN       int
	cachedActivityCompact bool

	cachedChanges  string
	cachedChangesW int
	cachedChangesN int

	cachedTodos        string
	cachedCompactTodos string
	cachedTodosW       int

	subSlots        []subSlot
	subagentSummary string
}

// UseHistorySummary keeps the live card compact when a separate execution inspector is available.
func (p *ProcessingItem) UseHistorySummary(language i18n.Language) {
	if !p.historyAvailable {
		p.historyAvailable = true
		p.invalidate()
	}
	p.SetLanguage(language)
}

func (p *ProcessingItem) SetLanguage(language i18n.Language) {
	if p.language != language {
		p.language = language
		p.cachedTodosW = -1
		for _, detail := range p.compactions {
			detail.SetLanguage(language)
		}
		p.invalidate()
	}
}

func (p *ProcessingItem) SetSubagentSummary(summary string) {
	if p.subagentSummary != summary {
		p.subagentSummary = summary
		p.liveRowsWidth = -1
		p.invalidateLight()
	}
}

type subSlot struct {
	ID       string
	ColorIdx int
}

func (p *ProcessingItem) SetSkill(s string) {
	if p.skill != s {
		p.skill = s
		p.invalidate()
	}
}

func NewProcessingItem(sty *styles.Styles) *ProcessingItem {
	return &ProcessingItem{sty: sty, cachedTodosW: -1, cachedOutputW: -1, cachedThinkingW: -1}
}

func (p *ProcessingItem) SetSpinnerView(view string) {
	p.spinnerView = view
	p.animFrame++
	// Repaint live rows on pulse/progress cadence when an active tool or todo bar is visible.
	if (p.activity.running != nil && p.animFrame%4 == 0) || (len(p.todos) > 0 && p.animFrame%6 == 0) {
		p.liveRowsWidth = -1
		p.activity.rows = nil
	}
	p.invalidateLight()
}
func (p *ProcessingItem) SetStatusText(text string) {
	if p.statusText != text {
		p.statusText = text
		p.invalidateLight()
	}
}
func (p *ProcessingItem) SetLiveOutputTokens(output int) {
	usage := strconv.Itoa(max(0, output))
	if p.tokenUsage != usage {
		p.tokenUsage = usage
		p.invalidateLight()
	}
}
func (p *ProcessingItem) SetCompactCount(n int) {
	if p.compactCount != n {
		p.compactCount = n
		p.invalidateLight()
	}
}
func (p *ProcessingItem) SetBlocks(blocks []block.ContentBlock) {
	p.blocks = blocks
	p.ClearStreams()
}

// ClearStreams discards the interrupted model response while preserving tool activity.
func (p *ProcessingItem) ClearStreams() {
	p.thinkingText.Reset()
	p.outputText.Reset()
	p.invalidate()
}
func (p *ProcessingItem) AppendThinkingText(delta string) {
	p.thinkingText.WriteString(delta)
	p.liveRowsWidth = -1
	p.cachedThinkingW = -1
	p.invalidateLight()
}
func (p *ProcessingItem) AppendStreamText(delta string) {
	p.outputText.WriteString(delta)
	p.liveRowsWidth = -1
	p.cachedOutputW = -1
	p.invalidateLight()
}

// SetStreamText projects a persisted/live snapshot into the same sections used
// by the main conversation, without accumulating duplicate deltas on refresh.
func (p *ProcessingItem) SetStreamText(output, thinking string) {
	if p.outputText.String() != output {
		p.outputText.Reset()
		p.outputText.WriteString(output)
		p.liveRowsWidth = -1
		p.cachedOutputW = -1
		p.invalidateLight()
	}
	if p.thinkingText.String() != thinking {
		p.thinkingText.Reset()
		p.thinkingText.WriteString(thinking)
		p.liveRowsWidth = -1
		p.cachedThinkingW = -1
		p.invalidateLight()
	}
}

// DiscardStreamText drops text streamed for the current turn that turned out
// to be provider-injected rather than an answer. It only clears text that has
// not been flushed into a block yet.
func (p *ProcessingItem) DiscardStreamText() {
	p.outputText.Reset()
	p.liveRowsWidth = -1
	p.cachedOutputW = -1
	p.invalidateLight()
}

func (p *ProcessingItem) AddToolBlock(b block.ContentBlock) {
	// Use the same local color as the active header marker. If a start
	// was missed, retain any color supplied by an older runtime.
	if b.SubID != "" {
		for _, child := range p.subSlots {
			if child.ID == b.SubID {
				b.SubColor = child.ColorIdx
				break
			}
		}
	}
	// Flush any accumulated stream text into a thought block before the
	// tool block. Without this, LLM text that arrives between tool calls
	// accumulates in outputText and leaks into the final assistant answer.
	// A child call does not end the parent's response.
	if b.SubID == "" {
		if out := strings.TrimSpace(p.outputText.String()); out != "" {
			p.blocks = append(p.blocks, block.ContentBlock{
				Type:    block.BlockThought,
				Content: out,
			})
			p.outputText.Reset()
		}
	}
	p.blocks = append(p.blocks, b)
	p.invalidate()
}

func (p *ProcessingItem) UpdateToolPreviewForCall(callID, subID, preview string, decision protocol.ToolDecision) {
	for i := 0; i < len(p.blocks); i++ {
		b := &p.blocks[i]
		if b.Type == block.BlockTool && !b.Done && b.SubID == subID && callID != "" && b.CallID == callID {
			b.SetPreview(preview, decision)
			p.invalidate()
			return
		}
	}
}

func (p *ProcessingItem) AddThinkBlock(content string) {
	p.blocks = append(p.blocks, block.ContentBlock{Type: block.BlockThought, Content: content})
	p.invalidate()
}
func (p *ProcessingItem) Clear() {
	p.todos, p.todoReceipt = nil, ""
	p.SetBlocks(nil)
}

func (p *ProcessingItem) invalidate() {
	p.activity = liveActivity{}
	p.liveRowsWidth = -1
	p.cachedOutputW = -1
	p.cachedThinkingW = -1
	p.invalidateLight()
	p.cachedActivityN = -1
	p.cachedChangesN = -1
}
func (p *ProcessingItem) invalidateLight() { p.cachedRenderW = -1; p.cachedConstrained = "" }

func (p *ProcessingItem) Height(width int) int {
	if p.cachedRenderW != width {
		p.Render(width)
	}
	return p.cachedHeight
}

func (p *ProcessingItem) Blocks() []block.ContentBlock { return p.blocks }

func (p *ProcessingItem) OutputText() string   { return p.outputText.String() }
func (p *ProcessingItem) ThinkingText() string { return p.thinkingText.String() }

// AddSubAgent registers a new active sub-agent for header display.
func (p *ProcessingItem) AddSubAgent(id, _ string, colorIdx int) {
	if id == "" {
		return
	}
	var used [len(styles.SubColors)]bool
	for _, child := range p.subSlots {
		if child.ID == id {
			return
		}
		used[child.ColorIdx] = true
	}
	// Older transports can supply a preferred color. Zero also means omitted.
	colorIdx = max(0, colorIdx) % len(used)
	if used[colorIdx] {
		colorIdx = len(p.subSlots) % len(used)
		for i, busy := range used {
			if !busy {
				colorIdx = i
				break
			}
		}
	}
	p.subSlots = append(p.subSlots, subSlot{ID: id, ColorIdx: colorIdx})
	p.invalidateLight()
}

// RemoveSubAgent removes a sub-agent from the header display by ID.
func (p *ProcessingItem) RemoveSubAgent(id string) {
	for i, s := range p.subSlots {
		if s.ID == id {
			p.subSlots = append(p.subSlots[:i], p.subSlots[i+1:]...)
			p.invalidateLight()
			return
		}
	}
}

func (p *ProcessingItem) FinishToolCall(callID, subID, output string, isError bool) {
	p.FinishToolResult(callID, subID, output, isError, block.ShellOK, "")
}

func (p *ProcessingItem) FinishToolResult(callID, subID, output string, isError bool, failure block.ShellFailure, errorKind string) {
	for i := 0; i < len(p.blocks); i++ {
		b := &p.blocks[i]
		if b.Type != block.BlockTool || b.Done || callID == "" || b.CallID != callID {
			continue
		}
		if b.SubID != subID {
			continue
		}
		// The final output replaces any preview so relocated/rebased edits
		// render the exact committed diff.
		b.Content = output
		b.ShellFailure = failure
		b.ErrorKind = errorKind
		b.IsError = isError || failure != block.ShellOK
		b.Done = true
		p.invalidate()
		return
	}
}
