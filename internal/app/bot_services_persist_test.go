package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"nekocode/internal/config"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/tools/permission"
	"nekocode/tools/workspace"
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
	defer testutil.Cleanup(t, b.Close)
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
	if view := b.Extensions().ConfiguredMCP; b.ext != extensions || len(view) != 1 || view[0].Name != "docs" || view[0].Command != "docs" || b.Configuration().MCPServers["docs"].Command != "docs" {
		t.Fatal("MCP edit did not update the live extension catalog in place")
	}
}

func TestApplyConfigurationInstallsMergedMCPServers(t *testing.T) {
	t.Chdir(t.TempDir())
	a := newPersistTestBot(t)
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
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
	if _, err := config.SaveChanges(t.Context(), settings, edited); err != nil {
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

func TestMCPMenuCanBeCancelledWhileStatusRemainsReadable(t *testing.T) {
	for _, scope := range []string{"user", "project"} {
		t.Run(scope, func(t *testing.T) {
			t.Chdir(t.TempDir())
			b := newPersistTestBot(t)
			path := config.MCPPath()
			if scope == "project" {
				path = b.project.MCPPath()
			}
			const disabled = `{"mcpServers":{"docs":{"command":"stub","args":["local"],"enabled":false}}}`
			writeWorkspaceFile(t, path, disabled)
			b.RefreshExtensions()
			rev := b.Extensions().ConfiguredMCP[0].Revision
			unlock, err := config.LockProjectMCP(t.Context(), path)
			testutil.Check(t, err)
			defer unlock()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			wait, waiting := testutil.ObserveDone(ctx)
			done := make(chan error, 1)
			go func() { done <- b.setMCPEnabled(wait, "docs", true, rev) }()
			select {
			case <-waiting:
			case err := <-done:
				t.Fatalf("unexpected early return: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			read := make(chan bool, 1)
			go func() {
				view := b.Extensions()
				view.ConfiguredMCP[0].Enabled = true
				view.ConfiguredMCP[0].Args[0] = "changed"
				view.LoadedSkills["changed"] = true
				view.MCPHealth["changed"] = view.MCPHealth["docs"]
				fresh := b.Extensions()
				_, changed := fresh.MCPHealth["changed"]
				read <- b.CurrentModel().Name != "" && !b.Configuration().MCPServers["docs"].Enabled &&
					!fresh.ConfiguredMCP[0].Enabled && fresh.ConfiguredMCP[0].Args[0] == "local" &&
					!fresh.LoadedSkills["changed"] && !changed
			}()
			select {
			case ok := <-read:
				if !ok {
					t.Error("uncommitted configuration visible while waiting for disk lock")
				}
			case <-time.After(time.Second):
				t.Error("configuration write blocked status reads")
			}
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel: %v", err)
			}
			saved, err := os.ReadFile(path)
			if err != nil || string(saved) != disabled || b.Extensions().ConfiguredMCP[0].Enabled {
				t.Fatalf("cancelled change was published: %s, %v", saved, err)
			}
		})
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
	if _, err := b.SelectSessionModel("deepseek/alt", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SelectSessionModel("", new("high")); err != nil {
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

	if _, err := b.SelectSessionModel("", new("high")); err != nil {
		t.Fatal(err)
	}
	if b.PermissionMode() != permission.ModeFull || !b.getAgent().Executor().FullAccess() {
		t.Fatal("agent rebuild disabled full access")
	}
}

func TestPersistedChangesLeaveRuntimeUnchangedOnSaveFailure(t *testing.T) {
	added := t.TempDir()
	for _, tc := range []struct {
		name          string
		keepTemporary bool
		apply         func(*Bot) error
	}{
		{"model", true, func(b *Bot) error { return b.SwitchModel("deepseek/alt") }},
		{"reasoning", true, func(b *Bot) error { return b.SetReasoningEffort("high") }},
		{"workspace", false, func(b *Bot) error {
			cfg := b.Configuration()
			cfg.Workspaces = []config.WorkspaceConfig{{Path: added, Access: "read-only"}}
			return b.ApplyConfiguration(cfg)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newPersistTestBot(t)
			previous := b.Configuration()
			originalAgent := b.getAgent()
			ws := b.toolbox.Workspace()
			temporary := t.TempDir()
			if _, err := ws.AddSessionRoot(temporary, workspace.AccessReadOnly); err != nil {
				t.Fatal(err)
			}
			revision := ws.ApprovalRevision()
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
			if _, _, ok, err := ws.CheckRead(temporary); err != nil || !ok || ws.ApprovalRevision() != revision {
				t.Fatalf("failed save changed temporary workspace: allowed=%v error=%v", ok, err)
			}
			saved, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			if saved.Active != previous.Active || saved.ActiveModelConfig().ReasoningEffort != previous.ActiveModelConfig().ReasoningEffort {
				t.Error("failed save changed persisted model settings")
			}
			if err := tc.apply(b); err != nil {
				t.Fatal(err)
			}
			if _, _, ok, err := ws.CheckRead(temporary); err != nil || ok != tc.keepTemporary {
				t.Fatalf("successful %s save: temporary workspace allowed=%v error=%v", tc.name, ok, err)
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
	if err := b.operations.acquire(t.Context(), foregroundOperation); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{oldAction, "/MCP disable " + name} {
		if msg, _ := b.ExecuteLocalCommand(t.Context(), input); !strings.Contains(msg, "another operation") {
			t.Errorf("MCP toggle bypassed the foreground operation: %q", msg)
		}
	}
	if msg, _ := b.ExecuteLocalCommand(t.Context(), "/mcp"); strings.Contains(msg, "another operation") {
		t.Error("MCP status blocked by an active operation")
	}
	b.operations.release()
	if msg, _ := b.ExecuteLocalCommand(t.Context(), "/mcp --if-match= enable "+name); !strings.Contains(msg, "菜单已过期") || b.Configuration().MCPServers[name].Enabled {
		t.Fatalf("empty menu revision treated as an unversioned toggle: %q", msg)
	}
	remote := settings.Clone()
	server := remote.MCPServers[name]
	server.Enabled = true
	remote.MCPServers[name] = server
	if _, err := config.SaveChanges(t.Context(), settings, remote); err != nil {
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

func TestPersistingSessionModelChangesOnlyTheRequestedPreference(t *testing.T) {
	const alt = "deepseek/alt"
	for _, tc := range []struct {
		command, savedModel, savedEffort, liveEffort string
	}{
		{"/model " + alt, alt, "", "high"},
		{"/effort high", "deepseek/default", "high", "high"},
		{"/effort auto", "deepseek/default", "", ""},
	} {
		t.Run(strings.TrimPrefix(tc.command, "/"), func(t *testing.T) {
			b := newPersistTestBot(t)
			if _, err := b.SelectSessionModel(alt, new("high")); err != nil {
				t.Fatal(err)
			}
			agent := b.getAgent()
			b.sessions.ctxMgr.Add("user", "pending conversation")
			if _, err := b.ExecuteCommand(t.Context(), tc.command, nil); err != nil {
				t.Fatal(err)
			}
			if len(b.ListSessions()) != 0 {
				t.Fatal("saving a model preference also published pending history")
			}
			saved, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			target, ok := saved.LookupModelConfig(alt)
			if !ok || saved.Active != tc.savedModel || target.ReasoningEffort != tc.savedEffort {
				t.Fatalf("saved model=%q effort=%q, want %q and %q", saved.Active, target.ReasoningEffort, tc.savedModel, tc.savedEffort)
			}
			if live := b.CurrentModel(); live.Name != alt || live.ReasoningEffort != tc.liveEffort {
				t.Fatalf("unexpected live selection %q / %q", live.Name, live.ReasoningEffort)
			}
			if tc.liveEffort == "high" && agent != b.getAgent() {
				t.Fatal("saving the effective choice unnecessarily rebuilt the agent")
			}
		})
	}
}

func TestSessionModelSurvivesUnrelatedEditsAndRetiresWithItsProfile(t *testing.T) {
	b := newPersistTestBot(t)
	base := b.Configuration()
	const alt = "deepseek/alt"
	if _, err := b.SelectSessionModel(alt, new("high")); err != nil {
		t.Fatal(err)
	}
	worker := b.sessions.models.snapshot(b.cfg)
	draft := base.Clone()
	draft.AutoCompactPercent = 65
	if err := b.ApplyConfigurationChanges(base, draft); err != nil {
		t.Fatal(err)
	}
	if current := b.CurrentModel(); current.Name != alt || current.ReasoningEffort != "high" {
		t.Fatal("unrelated settings displaced a live model choice")
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Active != base.Active || saved.AutoCompactPercent != 65 || !reflect.DeepEqual(saved.Providers, base.Providers) {
		t.Fatal("settings editor persisted the temporary selection")
	}
	draft.Providers[0].Models = draft.Providers[0].Models[:1]
	if err := b.ApplyConfiguration(draft); err != nil {
		t.Fatal(err)
	}
	if b.CurrentModel().Name != base.Active {
		t.Fatal("removed profile remained active")
	}
	if err := b.ApplyConfiguration(base); err != nil {
		t.Fatal(err)
	}
	if current, err := b.SelectSessionModel(alt, nil); err != nil || current.ReasoningEffort != "" {
		t.Fatalf("restored profile inherited a stale effort: %q, %v", current.ReasoningEffort, err)
	}
	if m := worker.ActiveModelConfig(); m.Name != alt || m.ReasoningEffort != "high" {
		t.Fatal("admitted worker lost its model snapshot")
	}
}

func TestSelectSessionModelDefaultReset(t *testing.T) {
	b := newPersistTestBot(t)
	base := b.Configuration()
	draft := base.Clone()
	draft.SetModelReasoning("deepseek/default", "low")
	if err := b.ApplyConfigurationChanges(base, draft); err != nil {
		t.Fatal(err)
	}
	if current, err := b.SelectSessionModel("deepseek/alt", new("high")); err != nil || current.Name != "deepseek/alt" || current.ReasoningEffort != "high" {
		t.Fatalf("select alt+high = %+v, %v", current, err)
	}
	if current, err := b.SelectSessionModel("", new("")); err != nil || current.Name != "deepseek/alt" || current.ReasoningEffort != "" {
		t.Fatalf("auto effort = %+v, %v", current, err)
	}
	if current, err := b.SelectSessionModel(protocol.SessionDefaultModel, new(protocol.SessionDefaultEffort)); err != nil || current.Name != "deepseek/default" || current.ReasoningEffort != "low" {
		t.Fatalf("reset to configured defaults = %+v, %v", current, err)
	}
	if current, err := b.SelectSessionModel("", new("")); err != nil || current.ReasoningEffort != "" {
		t.Fatalf("override default model to auto = %+v, %v", current, err)
	}
	if current, err := b.SelectSessionModel("", new(protocol.SessionDefaultEffort)); err != nil || current.ReasoningEffort != "low" {
		t.Fatalf("reset effort to model default = %+v, %v", current, err)
	}
}
