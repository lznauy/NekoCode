package transcript

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"nekocode/client/tui/components/block"
	"nekocode/client/tui/components/message"
	"nekocode/internal/interaction"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func RoleLabel(dm controlruntime.DisplayMessage) string {
	if dm.Role != "assistant" {
		return ""
	}
	if name := strings.TrimSpace(dm.RoleDisplayName); name != "" {
		return name
	}
	if dm.RoleID == "" {
		return "历史角色未知"
	}
	name := dm.RoleID[strings.LastIndexByte(dm.RoleID, '/')+1:]
	if name == "" {
		return dm.RoleID
	}
	if name == strings.ToLower(name) {
		r, size := utf8.DecodeRuneInString(name)
		return string(unicode.ToUpper(r)) + name[size:]
	}
	return name
}

func Restore(history []controlruntime.DisplayMessage) []message.ChatMessage {
	messages := make([]message.ChatMessage, 0, len(history))
	for _, dm := range history {
		var blocks []block.ContentBlock
		for _, b := range dm.Blocks {
			if b.ToolName == "子任务" && (b.Summary || b.CallID == "" && b.Args == "") {
				blocks = append(blocks, block.ContentBlock{Type: block.BlockSubtaskSummary, Content: b.Content, Done: true})
				continue
			}
			failure := block.ShellOK
			if b.ToolName == "shell" {
				failure = ShellFailure(b.Content, b.IsError, nil, protocol.ToolNonExecution{})
			}
			blocks = append(blocks, block.ContentBlock{
				ShellFailure: failure,
				ErrorKind:    b.ErrorKind,
				Type:         block.BlockTool,
				ToolName:     b.ToolName,
				ToolArgs:     interaction.ToolBrief(b.ToolName, b.Args),
				ToolAction:   interaction.ToolAction(b.ToolName, b.Args),
				Content:      b.Content,
				Done:         true,
				IsError:      b.IsError || failure != block.ShellOK,
			})
		}
		messages = append(messages, message.ChatMessage{
			Sequence:        dm.Sequence,
			Role:            dm.Role,
			Title:           RoleLabel(dm),
			Content:         dm.Content,
			Reasoning:       dm.Reasoning,
			RenderedContent: dm.Content,
			Blocks:          blocks,
		})
	}
	return messages
}
