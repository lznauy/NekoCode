package viewmodel

import (
	"reflect"
	"testing"

	extensionmgr "nekocode/bot/extension"
	"nekocode/bot/extension/mcp"
	"nekocode/bot/extension/skill"
)

func TestEffectiveProjectMCPView(t *testing.T) {
	snapshot := extensionmgr.Snapshot{
		ConfiguredMCP: []extensionmgr.ConfiguredMCP{
			{Name: "same", Source: "/project/.nekocode/.mcp.json", Command: "project", Enabled: false},
			{Name: "local", Source: "/project/.nekocode/.mcp.json", Command: "local", Enabled: true},
			{Name: "shadowed", Source: "/project/.nekocode/.mcp.json", Enabled: true},
		},
		MCPHealth: map[string]mcp.Health{
			"local":    {Status: mcp.StatusReady, ToolCount: 1},
			"shadowed": {Owner: "session:acp:shadowed", Status: mcp.StatusReady, ToolCount: 5, AuthURL: "https://example.org/auth"},
		},
	}
	got := Extension(snapshot)
	if len(got.MCP) != 3 || got.MCP[0].Command != "project" || got.MCP[0].Status != "disabled" || got.MCP[1].Status != mcp.StatusReady {
		t.Fatalf("project definitions not reflected: %+v", got.MCP)
	}
	if server := got.MCP[2]; server.Status != "shadowed" || server.ToolCount != 0 || server.AuthURL != "" || !server.Enabled || server.Source != "/project/.nekocode/.mcp.json" {
		t.Fatalf("unexpected view of shadowed MCP server: %+v", server)
	}
}

func TestBuildSkillViews(t *testing.T) {
	skills := []*skill.Skill{
		{Name: "builtin", Description: "built in"},
		{Name: "local-skill", Description: "from project", Dir: "/project/.nekocode/skills/s1", Files: []string{"b", "a"}},
	}
	loaded := map[string]bool{"builtin": true}
	got := Extension(extensionmgr.Snapshot{Skills: skills, LoadedSkills: loaded}).Skills
	if len(got) != 2 {
		t.Fatalf("unexpected views: %+v", got)
	}
	if got[0].Name != "builtin" || !got[0].Loaded || got[0].Source != "内置" || got[0].SourceKind != "builtin" {
		t.Fatalf("builtin skill mismatch: %+v", got[0])
	}
	if got[1].Name != "local-skill" || got[1].Loaded || got[1].Source != "本地" || got[1].SourceKind != "local" {
		t.Fatalf("local skill mismatch: %+v", got[1])
	}
	if !reflect.DeepEqual(got[1].Files, []string{"a", "b"}) {
		t.Fatalf("files not sorted: %+v", got[1].Files)
	}
}
