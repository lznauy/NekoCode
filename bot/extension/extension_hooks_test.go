package extension

import (
	"nekocode/bot/command"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyPluginCannotActivateAtStartupOrReload(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, base := range []string{root, home} {
		dir := agentFixture(t, base, "neko-devkit", `"roles/review.role.yaml"`)
		if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(`{"mcpServers":{"dev-tools":{"command":"absent"}}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m := New(Config{ProjectRoot: root})
	defer m.Close()
	handler := command.New(command.Deps{})
	m.RegisterCommands(handler)
	for _, refresh := range []func(){m.Load, m.Reload} {
		refresh()
		if _, ok := m.mcp.Health()["dev-tools"]; ok {
			t.Fatal("legacy MCP was registered")
		}
		if _, err := m.AgentProfile("neko-devkit/reviewer"); err == nil {
			t.Fatal("legacy agent was registered")
		}
		if ok, _ := handler.CommandAvailability("/plugin"); ok {
			t.Fatal("legacy command registered")
		}
	}
}
