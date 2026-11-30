package viewmodel

import (
	"slices"

	extensionmgr "nekocode/bot/extension"
	controlruntime "nekocode/runtime"
)

func Extension(snapshot extensionmgr.Snapshot) controlruntime.SkillManagementView {
	view := controlruntime.SkillManagementView{
		Skills: make([]controlruntime.SkillView, 0, len(snapshot.Skills)),
		MCP:    make([]controlruntime.MCPServerView, 0, len(snapshot.ConfiguredMCP)),
	}
	for _, sk := range snapshot.Skills {
		kind, source := "local", "本地"
		if sk.Dir == "" {
			kind, source = "builtin", "内置"
		}
		files := slices.Clone(sk.Files)
		slices.Sort(files)
		view.Skills = append(view.Skills, controlruntime.SkillView{
			Name: sk.Name, Description: sk.Description, Dir: sk.Dir, Files: files,
			Loaded: snapshot.LoadedSkills[sk.Name], Source: source, SourceKind: kind,
		})
	}
	for _, cfg := range snapshot.ConfiguredMCP {
		server := controlruntime.MCPServerView{Name: cfg.Name, Source: cfg.Source, Command: cfg.Command,
			Args: slices.Clone(cfg.Args), URL: cfg.URL, Enabled: cfg.Enabled,
		}
		health, running := snapshot.MCPHealth[cfg.Name]
		switch {
		case !cfg.Enabled:
			server.Status = "disabled"
		case !running:
			server.Status = "unknown"
		case health.Owner != "" && health.Owner != "config:"+cfg.Name:
			server.Status = "shadowed"
		default:
			server.Status, server.Error, server.AuthURL, server.ToolCount = health.Status, health.Error, health.AuthURL, health.ToolCount
		}
		view.MCP = append(view.MCP, server)
	}
	return view
}
