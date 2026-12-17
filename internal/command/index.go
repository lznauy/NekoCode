package command

import (
	"context"
	"strings"

	"nekocode/protocol"
	"nekocode/tools/workspace"
)

func registerIndex(p *Parser, deps Deps) {
	p.RegisterInfo("index", "Inspect or rebuild the project index", func(ctx context.Context, argText string) string {
		action := strings.ToLower(argText)
		if action == "" {
			action = "status"
		}
		if action != "status" && action != "rebuild" {
			return "Usage: /index [status|rebuild]"
		}
		if deps.ToolRegistry == nil {
			return "Project index is unavailable."
		}
		tool, err := deps.ToolRegistry.Get("index")
		if err != nil {
			return "Project index is unavailable."
		}
		maintainer, ok := tool.(interface {
			Maintain(context.Context, string) (string, error)
		})
		if !ok {
			return "Project index maintenance is unavailable."
		}
		if ws := deps.ToolRegistry.Workspace(); ws != nil {
			ctx = workspace.WithManager(ctx, ws)
		} else {
			return "Project index workspace is unavailable."
		}
		result, err := maintainer.Maintain(ctx, action)
		if err != nil {
			return "Index maintenance failed: " + err.Error()
		}
		return result
	})
	p.RegisterMenu("index", func(_ context.Context, argText string) (protocol.CommandMenu, bool) {
		if argText != "" {
			return protocol.CommandMenu{}, false
		}
		return protocol.CommandMenu{Title: "Project index", Items: []protocol.CommandMenuItem{
			{Key: "status", Value: "/index status", Label: "Status", Description: "Show files, languages, last sync and watcher health", Submit: true},
			{Key: "rebuild", Value: "/index rebuild", Label: "Rebuild", Description: "Back up and rebuild the project index", Submit: true},
		}}, true
	})
}
