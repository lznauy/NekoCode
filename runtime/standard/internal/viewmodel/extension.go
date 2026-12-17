package viewmodel

import (
	"slices"

	extensionmgr "nekocode/extension"
	"nekocode/runtime/api"
)

func Extension(snapshot extensionmgr.Snapshot) api.SkillManagementView {
	view := api.SkillManagementView{
		Skills: make([]api.SkillView, 0, len(snapshot.Skills)),
		MCP:    make([]api.MCPServerView, 0, len(snapshot.ConfiguredMCP)),
	}
	for _, sk := range snapshot.Skills {
		kind, source := "local", "本地"
		if sk.Dir == "" {
			kind, source = "builtin", "内置"
		}
		files := slices.Clone(sk.Files)
		slices.Sort(files)
		view.Skills = append(view.Skills, api.SkillView{
			Name: sk.Name, Description: sk.Description, Dir: sk.Dir, Files: files,
			Loaded: snapshot.LoadedSkills[sk.Name], Source: source, SourceKind: kind,
		})
	}
	for _, cfg := range snapshot.ConfiguredMCP {
		server := api.MCPServerView{Name: cfg.Name, Source: cfg.Source, Command: cfg.Command,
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
