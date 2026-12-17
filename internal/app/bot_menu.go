package app

import (
	"context"

	"nekocode/internal/command"
	"nekocode/internal/i18n"
	"nekocode/internal/worktree"
	"nekocode/protocol"
)

func (b *Bot) registerCommandMenus(p *command.Parser) {
	p.RegisterMenu("worktree", func(ctx context.Context, action string) (protocol.CommandMenu, bool) {
		if action == "" {
			return protocol.CommandMenu{Title: "Manage worktrees", Items: []protocol.CommandMenuItem{
				{Value: "/worktree list", Label: "list", Description: "List retained worktrees", Submit: true},
				{Value: "/worktree list --all", Label: "list --all", Description: "Inspect retained worktrees across sessions", Submit: true},
				{Value: "/worktree diff", Label: "diff", Description: "Show task changes"},
				{Value: "/worktree verify", Label: "verify", Description: "Check patch against main working copy"},
				{Value: "/worktree apply", Label: "apply", Description: "Apply task changes"},
				{Value: "/worktree remove", Label: "remove", Description: "Remove a retained worktree"},
			}}, true
		}
		if !worktreeTaskAction(action) {
			return protocol.CommandMenu{}, false
		}
		infos, err := worktree.List(b.sessions.store.CurrentID())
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
					Description: i18n.FromContext(ctx, i18n.English).Text("警告：所有尚未应用的改动将被永久丢弃", "WARNING: permanently discard all unapplied changes"),
					Submit:      true,
				})
			}
		}
		return protocol.CommandMenu{Title: "Worktree tasks", Empty: "No retained worktrees in this session", Items: items}, true
	})

	p.RegisterMenu("workspace", func(_ context.Context, argText string) (protocol.CommandMenu, bool) {
		if argText != "" {
			return protocol.CommandMenu{}, false
		}
		return protocol.CommandMenu{Title: "Workspace", Items: []protocol.CommandMenuItem{
			{Value: "/workspace", Label: "查看配置", Description: "Show project configuration", Submit: true},
			{Value: "/workspace reload", Label: "reload", Description: "Refresh project configuration", Submit: true},
		}}, true
	})

	p.RegisterMenu("rewind", func(ctx context.Context, argText string) (protocol.CommandMenu, bool) {
		if argText != "" || b.sessions.checkpoints == nil || b.sessions.store == nil {
			return protocol.CommandMenu{}, false
		}
		points, err := b.sessions.checkpointInfos(i18n.FromContext(ctx, i18n.English))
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
