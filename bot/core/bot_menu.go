package core

import (
	"context"
	"strings"

	"nekocode/bot/command"
	"nekocode/bot/config"
	"nekocode/bot/worktree"
	"nekocode/protocol"
)

func (b *Bot) registerCommandMenus(p *command.Parser) {
	p.RegisterMenu("worktree", func(_ context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		if len(cmd.Args) == 0 {
			return protocol.CommandMenu{Title: "Manage worktrees", Items: []protocol.CommandMenuItem{
				{Value: "/worktree list", Label: "list", Description: "List retained worktrees", Submit: true},
				{Value: "/worktree list --all", Label: "list --all", Description: "Inspect retained worktrees across sessions", Submit: true},
				{Value: "/worktree diff", Label: "diff", Description: "Show task changes"},
				{Value: "/worktree apply", Label: "apply", Description: "Apply task changes"},
				{Value: "/worktree remove", Label: "remove", Description: "Remove a retained worktree"},
			}}, true
		}
		if len(cmd.Args) != 1 || cmd.Args[0] != "diff" && cmd.Args[0] != "apply" && cmd.Args[0] != "remove" {
			return protocol.CommandMenu{}, false
		}
		action := cmd.Args[0]
		infos, err := worktree.List(b.sess.CurrentID())
		if err != nil {
			return protocol.CommandMenu{Title: "Worktree tasks", Empty: err.Error()}, true
		}
		items := make([]protocol.CommandMenuItem, 0, len(infos))
		for _, info := range infos {
			items = append(items, protocol.CommandMenuItem{
				Value: "/worktree " + action + " " + info.TaskID,
				Label: info.TaskID, Description: info.Path, Submit: true,
			})
			if action == "remove" {
				items = append(items, protocol.CommandMenuItem{
					Value:       "/worktree remove " + info.TaskID + " --discard",
					Label:       info.TaskID + " --discard",
					Description: "WARNING: permanently discard all unapplied changes",
					Submit:      true,
				})
			}
		}
		return protocol.CommandMenu{Title: "Worktree tasks", Empty: "No retained worktrees in this session", Items: items}, true
	})

	p.RegisterMenu("workspace", func(_ context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		if len(cmd.Args) != 0 {
			return protocol.CommandMenu{}, false
		}
		return protocol.CommandMenu{Title: "Workspace", Items: []protocol.CommandMenuItem{
			{Value: "/workspace", Label: "查看配置", Description: "Show project configuration", Submit: true},
			{Value: "/workspace reload", Label: "reload", Description: "Refresh project configuration", Submit: true},
		}}, true
	})

	p.RegisterMenu("model", func(_ context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		if len(cmd.Args) != 0 {
			return protocol.CommandMenu{}, false
		}
		models, active := b.selectableModelsLocked()
		items := make([]protocol.CommandMenuItem, 0, len(models))
		for _, model := range models {
			items = append(items, protocol.CommandMenuItem{
				Value: "/model " + model.Name, Label: model.Name,
				Description: model.Provider + " / " + model.Model,
				Submit:      true, Current: model.Name == active,
			})
		}
		return protocol.CommandMenu{Title: "Choose model", Empty: "No models configured", Items: items}, true
	})

	p.RegisterMenu("permission", func(_ context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		if len(cmd.Args) != 0 {
			return protocol.CommandMenu{}, false
		}
		full := b.FullAccess()
		manualDesc := "Prompt for approval on guarded commands (default)"
		fullDesc := "Run ALL commands with no approval — DANGEROUS"
		items := []protocol.CommandMenuItem{
			{Value: "/permission manual", Label: "manual", Description: manualDesc, Submit: true, Current: !full && !b.BashAuto()},
		}
		if b.CanBashAuto() {
			items = append(items, protocol.CommandMenuItem{Value: "/permission auto", Label: "auto", Description: "Jev 优先判定 shell 指令，安全直接执行，可疑弹授权", Submit: true, Current: b.BashAuto()})
		}
		items = append(items, protocol.CommandMenuItem{Value: "/permission full", Label: "full (全接管)", Description: fullDesc, Submit: true, Current: full})
		return protocol.CommandMenu{Title: "Permission mode", Items: items}, true
	})

	p.RegisterMenu("effort", func(_ context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		if len(cmd.Args) != 0 {
			return protocol.CommandMenu{}, false
		}
		model := b.activeRunModel()
		current := model.ReasoningEffort
		capability := config.ReasoningCapabilityFor(model)
		levels := capability.Values()
		currentValue := current
		if currentValue == "" {
			currentValue = "auto"
		}
		items := make([]protocol.CommandMenuItem, 0, len(levels))
		for _, level := range levels {
			label := level
			switch level {
			case "auto":
				label = "Auto"
			case "none":
				label = "Off"
			}
			items = append(items, protocol.CommandMenuItem{
				Value: "/effort " + level, Label: label,
				Description: strings.TrimSpace(reasoningEffortDescription(level) + " " + capability.ReferenceNotice()),
				Submit:      true, Current: level == currentValue,
			})
		}
		return protocol.CommandMenu{Title: "Reasoning effort", Items: items}, true
	})

	p.RegisterMenu("rewind", func(_ context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		if len(cmd.Args) != 0 || b.checkpoints == nil || b.sess == nil {
			return protocol.CommandMenu{}, false
		}
		points, err := b.checkpointInfos()
		if err != nil {
			return protocol.CommandMenu{Title: "Rewind to message", Empty: err.Error()}, true
		}
		items := make([]protocol.CommandMenuItem, 0, len(points))
		for _, point := range points {
			items = append(items, protocol.CommandMenuItem{
				Value: "/rewind " + point.ID, Label: point.Label,
				Description: point.Description, Submit: true,
			})
		}
		return protocol.CommandMenu{Title: "Rewind to message", Empty: "No rewind points available", Items: items}, true
	})
}

func reasoningEffortDescription(effort string) string {
	switch effort {
	case "auto":
		return "Use the provider/model default"
	case "none":
		return "Disable reasoning when supported"
	case "minimal":
		return "Minimum reasoning budget"
	case "low":
		return "Faster, lighter reasoning"
	case "medium":
		return "Balanced reasoning"
	case "high":
		return "Deeper reasoning"
	case "xhigh":
		return "Extra-high reasoning when supported"
	default:
		return "Maximum reasoning when supported"
	}
}
