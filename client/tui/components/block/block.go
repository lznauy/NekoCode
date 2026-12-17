// block.go — 内容块类型与结构体。
package block

import (
	"strings"

	"nekocode/internal/interaction"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

type BlockType int

const (
	BlockTool BlockType = iota
	BlockThought
	BlockSubtaskSummary
)

// ShellFailure is a presentation category. Other tools use IsError alone.
type ShellFailure uint8

const (
	ShellOK ShellFailure = iota
	ShellDenied
	ShellNonzero
	ShellOther
)

type ContentBlock struct {
	ShellFailure  ShellFailure
	Type          BlockType
	Content       string
	ToolName      string
	CallID        string
	JevNote       string // trusted verdict extracted from a tool preview, retained after completion
	ToolArgs      string
	ActivityBrief string
	// ToolAction preserves action-like tool args that affect display wording.
	// For process this distinguishes list/wait/watch/stop.
	ToolAction string
	Done       bool
	FullOutput bool   // explicitly expanded tool detail; keep the complete returned text
	IsError    bool   // true when the tool returned an error (used for rendering)
	SubID      string // "" = main agent; non-empty = sub-agent UUID
	SubColor   int    // -1 = main agent; nonnegative slot indices cycle through the palette
}

// NewTool normalizes tool metadata for both the main conversation and task views.
func NewTool(name, callID, arguments string) ContentBlock {
	return ContentBlock{Type: BlockTool, ToolName: name, CallID: callID,
		ToolArgs: interaction.ToolBrief(name, arguments), ToolAction: interaction.ToolAction(name, arguments)}
}

// FilterFinalBlocks keeps the same visible sequence as the session transcript.
// Only retained cards separate command groups in the completed conversation.
func FilterFinalBlocks(blocks []ContentBlock) []ContentBlock {
	out := make([]ContentBlock, 0, len(blocks))
	for _, b := range blocks {
		// A task dispatch with empty output has a separate failure detail card.
		keepError := b.IsError && (b.ToolName != "task" || b.Content != "")
		if b.Type == BlockTool && (keepError || controlruntime.RetainsToolOutput(b.ToolName) || b.JevNote != "") {
			out = append(out, b)
		}
	}
	return out
}

// IsPersistent identifies the tools shown in the live changes section. Batch tasks appear under activity.
func IsPersistent(toolName string) bool {
	return toolName != "task_batch" && controlruntime.RetainsToolOutput(toolName)
}

// ParseReadOutput extracts the displayable content from read tool output.
// New format: [path#TAG]\nlineNo:content... — skip the header line.
func ParseReadOutput(content string) string {
	// If it starts with [path#TAG] header, skip it for display.
	if strings.HasPrefix(content, "[") {
		if idx := strings.IndexByte(content, '\n'); idx >= 0 {
			// Verify '#' is present to avoid matching code like "[array]\n..."
			if strings.Contains(content[:idx], "#") {
				return content[idx+1:]
			}
		}
	}
	return content
}

// SetPreview stores tool-controlled text and trusted decision metadata in
// separate fields so preview content cannot forge a permission verdict.
func (b *ContentBlock) SetPreview(preview string, decision protocol.ToolDecision) {
	b.Content = preview
	if decision == "" {
		return
	}
	note, ok := map[protocol.ToolDecision]string{
		protocol.ToolDecisionJevSafe:           "Jev 判定安全 · 自动放行",
		protocol.ToolDecisionJevDangerous:      "Jev 判定存在风险 · 需要授权确认",
		protocol.ToolDecisionJevFailed:         "jev判断失败 · 按权限规则处理",
		protocol.ToolDecisionJevURLSafe:        "Jev 判定 URL 安全",
		protocol.ToolDecisionJevURLUnavailable: "Jev 暂不可用 · 按权限规则处理",
		protocol.ToolDecisionJevURLRisky:       "Jev 判定 URL 存在风险 · 需要授权确认",
	}[decision]
	if ok {
		b.JevNote = note
	}
}
