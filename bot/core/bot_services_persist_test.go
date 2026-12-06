package core

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"nekocode/bot/config"
)

// seedPersistConfig writes a two-model config so SwitchModel has a target.
// Both models use deepseek-v4-flash, whose built-in profile supports
// non-auto reasoning efforts (needed by the effort persistence test).
func seedPersistConfig(t *testing.T) {
	t.Helper()
	cfg := config.Config{
		Active:    "deepseek/default",
		Providers: []config.ProviderConfig{{Name: "deepseek", APIKey: "sk-test", Models: []config.ModelDefinition{{Name: "default", Model: "deepseek-v4-flash"}, {Name: "alt", Model: "deepseek-v4-flash"}}}},
	}
	if err := config.Save(cfg); err != nil {
		t.Fatalf("seed config: %v", err)
	}
}

func newPersistTestBot(t *testing.T) *Bot {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	return b
}

func TestSwitchModelPersistsConfig(t *testing.T) {
	b := newPersistTestBot(t)

	if err := b.SwitchModel("deepseek/alt"); err != nil {
		t.Fatalf("SwitchModel: %v", err)
	}
	loaded, err := config.Load()
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if loaded.Active != "deepseek/alt" {
		t.Fatalf("persisted active = %q, want %q", loaded.Active, "deepseek/alt")
	}
}

func TestUnchangedEditorSavePreservesRuntimeAndPersistsDefaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	base := b.Configuration()
	extensions, agent := b.ext, b.ag
	draft := base.Clone()
	draft.MCPServers = map[string]config.MCPServerConfig{}
	if err := b.ApplyConfigurationChanges(base, draft); err != nil {
		t.Fatal(err)
	}
	if b.ext != extensions || b.ag != agent {
		t.Fatal("unchanged settings rebuilt live services")
	}
	if _, err := os.Stat(config.Path()); err != nil {
		t.Fatal(err)
	}
	draft.MCPServers["docs"] = config.MCPServerConfig{Command: "docs"}
	if err := b.ApplyConfigurationChanges(base, draft); err != nil {
		t.Fatal(err)
	}
	if b.ext == extensions || b.Configuration().MCPServers["docs"].Command != "docs" {
		t.Fatal("MCP change did not update runtime services")
	}
}

func TestApplyConfigurationInstallsMergedMCPServers(t *testing.T) {
	t.Chdir(t.TempDir())
	a := newPersistTestBot(t)
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	left, right := a.Configuration(), b.Configuration()
	// Disabled servers exercise the settings and runtime reload without launching processes.
	left.MCPServers = map[string]config.MCPServerConfig{"docs": {Command: "docs"}}
	right.MCPServers = map[string]config.MCPServerConfig{"notes": {Command: "notes"}}
	if err := a.ApplyConfiguration(left); err != nil {
		t.Fatal(err)
	}
	if err := b.ApplyConfiguration(right); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Configuration().MCPServers; len(got) != 2 || !reflect.DeepEqual(got, saved.MCPServers) {
		t.Fatalf("running bot has %v, disk has %v", got, saved.MCPServers)
	}
	left.MCPServers["docs"] = config.MCPServerConfig{Command: "new-docs"}
	if err := a.ApplyConfiguration(left); err != nil {
		t.Fatal(err)
	}
	stale := b.Configuration()
	delete(stale.MCPServers, "docs")
	if err := b.ApplyConfiguration(stale); err == nil {
		t.Fatal("stale deletion succeeded")
	}
	if got := b.Configuration().MCPServers; !reflect.DeepEqual(got, saved.MCPServers) {
		t.Fatalf("failed save partially installed new settings: %v", got)
	}
}

func TestUserMCPMenuToggleOnlyInstallsSelectedChange(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	settings := b.Configuration()
	settings.MCPServers = map[string]config.MCPServerConfig{
		"a": {Command: filepath.Join(t.TempDir(), "missing-server")},
		"b": {Command: "original"},
	}
	if err := b.ApplyConfiguration(settings); err != nil {
		t.Fatal(err)
	}
	edited := settings.Clone()
	edited.MCPServers["b"] = config.MCPServerConfig{Command: "edited"}
	if err := config.SaveChanges(settings, edited); err != nil {
		t.Fatal(err)
	}
	if err := b.setMCPEnabled(t.Context(), "a", true, ""); err != nil {
		t.Fatal(err)
	}
	live := b.Configuration().MCPServers
	if !live["a"].Enabled || live["b"].Command != "original" {
		t.Fatalf("unexpected live settings after toggling a: %+v", live)
	}
	disk, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !disk.MCPServers["a"].Enabled || disk.MCPServers["b"].Command != "edited" {
		t.Fatalf("unexpected saved settings: %+v", disk.MCPServers)
	}
	b.RefreshExtensions()
	if got := b.Configuration().MCPServers["b"].Command; got != "edited" {
		t.Fatalf("explicit refresh kept command %q for service b", got)
	}
	writeWorkspaceFile(t, config.MCPPath(), "{")
	b.RefreshExtensions()
	if b.Configuration().MCPServers["b"].Command != "edited" || len(b.project.Diagnostics) == 0 {
		t.Fatal("invalid user MCP file should preserve the last valid definitions and report a diagnostic")
	}
	if err := os.Remove(config.MCPPath()); err != nil {
		t.Fatal(err)
	}
	b.RefreshExtensions()
	if len(b.Configuration().MCPServers) != 0 {
		t.Fatal("refresh retained removed user definitions")
	}
}

func TestSetReasoningEffortPersistsConfig(t *testing.T) {
	b := newPersistTestBot(t)

	if err := b.SetReasoningEffort("high"); err != nil {
		t.Fatalf("SetReasoningEffort: %v", err)
	}
	loaded, err := config.Load()
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if got := loaded.ActiveModelConfig().ReasoningEffort; got != "high" {
		t.Fatalf("persisted reasoning effort = %q, want %q", got, "high")
	}
}

func TestRuntimeModelChangesDoNotPersistConfig(t *testing.T) {
	b := newPersistTestBot(t)
	if err := b.SwitchModelRuntime("deepseek/alt"); err != nil {
		t.Fatal(err)
	}
	if err := b.SetReasoningEffortRuntime("high"); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Active != "deepseek/default" || loaded.ActiveModelConfig().ReasoningEffort != "" {
		t.Fatalf("runtime-only change leaked to disk: active=%q effort=%q", loaded.Active, loaded.ActiveModelConfig().ReasoningEffort)
	}
}

func TestRuntimeReasoningRebuildPreservesFullAccess(t *testing.T) {
	b := newPersistTestBot(t)
	b.SetFullAccess(true)

	if err := b.SetReasoningEffortRuntime("high"); err != nil {
		t.Fatal(err)
	}
	if !b.FullAccess() || !b.getAgent().Executor().FullAccess() {
		t.Fatal("agent rebuild disabled full access")
	}
}

func TestPersistedModelChangesLeaveRuntimeUnchangedOnSaveFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		apply func(*Bot) error
	}{
		{"model", func(b *Bot) error { return b.SwitchModel("deepseek/alt") }},
		{"reasoning", func(b *Bot) error { return b.SetReasoningEffort("high") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newPersistTestBot(t)
			previous := b.Configuration()
			originalAgent := b.getAgent()
			originalHome := os.Getenv("HOME")
			blocker := filepath.Join(t.TempDir(), "not-a-directory")
			if err := os.WriteFile(blocker, []byte("blocked"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", blocker)
			err := tc.apply(b)
			t.Setenv("HOME", originalHome)
			var pathError *os.PathError
			if !errors.As(err, &pathError) {
				t.Fatalf("save failure lost filesystem error: %v", err)
			}
			if !reflect.DeepEqual(b.Configuration(), previous) {
				t.Error("failed save changed in-memory configuration")
			}
			if b.getAgent() != originalAgent {
				t.Error("failed save rebuilt the agent")
			}
			saved, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			if saved.Active != previous.Active || saved.ActiveModelConfig().ReasoningEffort != previous.ActiveModelConfig().ReasoningEffort {
				t.Error("failed save changed persisted model settings")
			}
		})
	}
}

func TestMCPRepeatedToggleChecksDiskAndOldMenuChecksDefinition(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	const name = "service  name"
	settings := b.Configuration()
	settings.MCPServers = map[string]config.MCPServerConfig{name: {Command: "stub"}}
	if err := b.ApplyConfiguration(settings); err != nil {
		t.Fatal(err)
	}
	menu, ok := b.CommandMenu(t.Context(), "/mcp")
	if !ok || len(menu.Items) != 1 {
		t.Fatal(menu)
	}
	oldAction := menu.Items[0].Value
	remote := settings.Clone()
	server := remote.MCPServers[name]
	server.Enabled = true
	remote.MCPServers[name] = server
	if err := config.SaveChanges(settings, remote); err != nil {
		t.Fatal(err)
	}
	out, _ := b.ExecuteLocalCommand(t.Context(), "/mcp disable "+name)
	if !strings.Contains(out, "reload") {
		t.Fatalf("repeated toggle ignored a concurrent edit: %q", out)
	}
	// Only the environment and source change; both commands have the same display line.
	writeWorkspaceFile(t, b.project.MCPPath(), `{"mcpServers":{"service  name":{"command":"stub","enabled":false,"env":{"MODE":"new"}}}}`)
	b.RefreshExtensions()
	out, _ = b.ExecuteLocalCommand(t.Context(), oldAction)
	if !strings.Contains(out, "菜单已过期") || b.project.Servers[name].Enabled {
		t.Fatalf("old action submitted: %q", out)
	}
	menu, _ = b.CommandMenu(t.Context(), "/mcp")
	currentAction := menu.Items[0].Value
	writeWorkspaceFile(t, b.project.MCPPath(), `{"mcpServers":{"service  name":{"command":"stub","enabled":false,"env":{"MODE":"replaced"}}}}`)
	b.RefreshExtensions()
	out, _ = b.ExecuteLocalCommand(t.Context(), currentAction)
	if !strings.Contains(out, "菜单已过期") || b.project.Servers[name].Enabled {
		t.Fatalf("old environment accepted: %q", out)
	}
	menu, _ = b.CommandMenu(t.Context(), "/mcp")
	out, _ = b.ExecuteLocalCommand(t.Context(), menu.Items[0].Value)
	if !b.project.Servers[name].Enabled || !strings.Contains(out, "已启用") {
		t.Fatalf("fresh action failed: %q", out)
	}
}

func TestMCPAuthorizationPinsUserConfigurationAndOwner(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	cfg := b.Configuration()
	cfg.MCPServers = map[string]config.MCPServerConfig{"docs": {URL: "https://127.0.0.1:1/mcp", Enabled: true, OAuthClientID: "first"}}
	if err := b.ApplyConfiguration(cfg); err != nil {
		t.Fatal(err)
	}
	revision := b.Configuration().UserMCPRevisions()["docs"]
	if revision == "" || b.Extensions().ConfiguredMCP[0].Revision != revision {
		t.Fatal("settings and live MCP view disagree")
	}
	writeWorkspaceFile(t, config.MCPPath(), `{"mcpServers":{"docs":{"url":"https://127.0.0.1:1/mcp","oauth_client_id":"second"}}}`)
	b.RefreshExtensions()
	if err := b.MCPAuthorizationAction("docs", "logout", revision); err == nil || !strings.Contains(err.Error(), "已过期") {
		t.Fatalf("stale MCP authorization accepted: %v", err)
	}
	newRevision := b.Configuration().UserMCPRevisions()["docs"]
	if err := b.MCPAuthorizationAction("docs", "logout", newRevision); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceFile(t, b.project.MCPPath(), `{"mcpServers":{"docs":{"url":"https://127.0.0.1:1/mcp","oauth_client_id":"second"}}}`)
	b.RefreshExtensions()
	if err := b.MCPAuthorizationAction("docs", "logout", newRevision); err == nil {
		t.Fatal("user MCP authorization operated on a project override")
	}
}
