// processing.go — ProcessingItem：流式渲染 output/thinking 块 + 动态高度。
package processing

import (
	"strconv"
	"strings"

	"nekocode/interaction/tui/components/block"
	"nekocode/interaction/tui/components/message"
	"nekocode/interaction/tui/styles"
	"nekocode/protocol"
	"nekocode/util/i18n"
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
	liveDiffWidth    int
	liveDiffs        []block.FileDiff
	compactions      []*message.CompactionItem
	sty              *styles.Styles
	spinnerView      string
	statusText       string
	skill            string
	tokenUsage       string
	compactCount     int
	todos            string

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
	SubType  string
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

func (p *ProcessingItem) SetSpinnerView(view string) { p.spinnerView = view; p.invalidateLight() }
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
func (p *ProcessingItem) SetTodos(text string) {
	if p.todos != text {
		p.todos = text
		p.cachedTodosW = -1
		p.invalidate()
	}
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
	p.todos = ""
	p.SetBlocks(nil)
}

func (p *ProcessingItem) invalidate() {
	p.liveDiffWidth = -1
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
func (p *ProcessingItem) AddSubAgent(id, subType string, colorIdx int) {
	p.subSlots = append(p.subSlots, subSlot{ID: id, SubType: subType, ColorIdx: colorIdx})
	p.invalidateLight()
}

// RemoveSubAgent removes a sub-agent from the header display by ID.
func (p *ProcessingItem) RemoveSubAgent(id string) {
	for i, s := range p.subSlots {
		if s.ID == id {
			p.subSlots = append(p.subSlots[:i], p.subSlots[i+1:]...)
			break
		}
	}
	p.invalidateLight()
}

func (p *ProcessingItem) FinishToolCall(callID, subID, output string, isError bool) {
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
		b.IsError = isError
		b.Done = true
		p.invalidate()
		return
	}
}
