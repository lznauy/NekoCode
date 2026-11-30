package extension

import (
	"nekocode/mode"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ctxmgr "nekocode/bot/contextmgr"
	"nekocode/bot/extension/roles"
	"nekocode/bot/extension/tool"
	"nekocode/bot/extension/tool/builtin/catalog"
	"nekocode/bot/extension/tool/builtin/filesystem/read"
)

func agentFixture(t *testing.T, root, owner, files string) string {
	t.Helper()
	dir := filepath.Join(root, ".nekocode", "plugins", owner)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nekocode.plugin.yaml"), []byte(`{"schema_version":1,"name":"`+owner+`","roles":[`+files+`]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "review.role.yaml"), []byte("schema_version: 1\nid: reviewer\ndescription: Review changes\ntools: [read]\nskills: [check]\nmax_steps: 4\ninstructions: Review carefully."), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newAgentManager() *Manager {
	return New(Config{Context: ctxmgr.New(ctxmgr.Config{}), Tools: tools.New(&read.ReadTool{})})
}

func TestExecutorDiscoveryIsScopedToCoordinator(t *testing.T) {
	m := newAgentManager()
	defer m.Close()
	m.Load()
	entry, err := m.tools.Lookup("agent_profiles")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []mode.ID{mode.Standard, mode.Plan, mode.SuperAgent} {
		d, _ := mode.Resolve(id)
		output, err := entry.Tool.Execute(mode.WithSnapshot(t.Context(), d.Snapshot), nil)
		if err != nil {
			t.Fatal(err)
		}
		if id == mode.SuperAgent && (strings.Contains(output.Text, `"id":"builtin/explore"`) || strings.Contains(output.Text, `"id":"builtin/coder"`)) {
			t.Fatalf("coordinator discovered legacy worker choices: %s", output.Text)
		}
		found := strings.Contains(output.Text, `"id":"builtin/executor"`)
		if found != (id == mode.SuperAgent) {
			t.Fatalf("%s discovery executor=%v", id, found)
		}
	}
}

func TestExecutorToolsBelongOnlyToEmbeddedRole(t *testing.T) {
	project := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(project, ".nekocode", "roles", "executor")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "role.yaml"), []byte("schema_version: 2\nid: executor\ninstructions: Run the local workflow.\n"), 0600); err != nil {
		t.Fatal(err)
	}

	registry := tools.New()
	m := New(Config{ProjectRoot: project, Tools: registry, Context: ctxmgr.New(ctxmgr.Config{})})
	defer m.Close()
	m.Load()
	if _, err := m.AgentProfile("executor"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("short name: %v", err)
	}
	if _, err := roles.LoadMain(project, roles.ExecutorID, nil); err == nil || !strings.Contains(err.Error(), "coordinator") {
		t.Fatalf("main executor: %v", err)
	}
	for _, allowed := range []bool{true, false} {
		registry.RegisterWithOptions(&read.ReadTool{}, tools.RegistrationOptions{DelegationAllowed: allowed})
		p, err := m.AgentProfile(roles.ExecutorID)
		if err != nil || p.RequiredRole != mode.Coordinator || p.Package == nil || p.SystemPrompt == "" || slices.Contains(p.Tools, "read") != allowed {
			t.Fatalf("embedded role: %+v, %v", p, err)
		}
		local, err := m.AgentProfile("project/executor")
		if err != nil || local.RequiredRole != "" || len(local.Tools) != 0 {
			t.Fatalf("local role: %+v, %v", local, err)
		}
	}
}

func TestUnreadableRoleSourceFailsBothShortNameEntrypoints(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(root, ".nekocode")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	m := New(Config{ProjectRoot: root, Tools: catalog.NewToolboxWithConfig(catalog.ToolboxConfig{}).Registry})
	defer m.Close()
	m.Load()
	for _, id := range []string{"explore", "builtin/explore"} {
		_, mainErr := roles.LoadMain(root, id, nil)
		_, delegatedErr := m.AgentProfile(id)
		wantErr := id == "explore"
		if (mainErr != nil) != wantErr || (delegatedErr != nil) != wantErr {
			t.Fatalf("%s main=%v delegated=%v", id, mainErr, delegatedErr)
		}
	}
}
