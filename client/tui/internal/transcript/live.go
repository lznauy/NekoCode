package transcript

import (
	"nekocode/client/tui/components"
	"nekocode/client/tui/components/block"
	"nekocode/client/tui/components/processing"
	"nekocode/internal/i18n"
	"nekocode/internal/interaction"
	controlruntime "nekocode/runtime"
)

func ApplyTool(messages *components.Messages, language i18n.Language, kind controlruntime.EventType, p controlruntime.ToolPayload) {
	switch kind {
	case controlruntime.EventToolStarted, controlruntime.EventToolBlocked:
		tool := LiveToolBlock(language, p.ToolName, p.CallID, p.DisplayArguments())
		tool.SubID, tool.SubColor = p.SubAgentID, p.SubAgentColor
		tool.Content = p.Preview
		if kind == controlruntime.EventToolBlocked {
			tool.Content, tool.Done, tool.IsError = p.Output, true, true
			if tool.ToolName == "shell" {
				tool.ShellFailure = ShellFailure(p.Output, true, p.Evidence.Executions, p.NonExecution)
			}
		}
		messages.ProcessToolBlock(tool)
	case controlruntime.EventToolPreview:
		messages.UpdateToolPreviewForCall(p.CallID, p.SubAgentID, p.Preview, p.Decision)
	case controlruntime.EventToolCompleted:
		failure := block.ShellOK
		if p.ToolName == "shell" {
			failure = ShellFailure(p.Output, p.IsError, p.Evidence.Executions, p.NonExecution)
		}
		messages.UpdateProcessing(func(item *processing.ProcessingItem) {
			item.FinishToolResult(p.CallID, p.SubAgentID, p.Output, p.IsError, failure)
		})
	}
}

func LiveToolBlock(language i18n.Language, name, id, args string) block.ContentBlock {
	tool := block.NewTool(name, id, args)
	if !interaction.EmptyToolArguments(args) {
		tool.ActivityBrief = interaction.ToolActivityBrief(name, args, language)
	}
	return tool
}
