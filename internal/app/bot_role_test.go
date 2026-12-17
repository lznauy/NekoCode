package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/mode"
	"nekocode/internal/config"
	"nekocode/internal/testutil"
	runner "nekocode/tools/executor"
)

func TestEmbeddedRolesStartAndDelegateFromSameManifest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	seedPersistConfig(t)
	host, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, host.Close)
	for _, name := range []string{"coder", "explore"} {
		t.Run(name, func(t *testing.T) {
			main, err := NewWithRole(name)
			if err != nil {
				t.Fatal(err)
			}
			defer testutil.Cleanup(t, main.Close)
			worker, err := host.ext.AgentProfile("builtin/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if main.role.err != nil || main.historyRole().ID != worker.Name || main.role.declared.Package.Digest != worker.Package.Digest || !slices.Equal(main.role.declared.Tools, worker.Tools) {
				t.Fatalf("main and delegated role differ: %s, %s, %v", main.role.declared.Name, worker.Name, main.role.err)
			}
			for _, tool := range []string{"shell", "process", "edit", "write"} {
				if slices.Contains(main.ToolNames(), tool) != (name == "coder") {
					t.Errorf("unexpected %s access for %s", tool, name)
				}
			}
		})
	}
	writeRoleFixture(t, filepath.Join(host.cwd, ".nekocode", "roles", "explore", "role.yaml"), "schema_version: 2\nid: explore\ninstructions: Custom exploration.\n")
	host.RefreshExtensions()
	if _, err := NewWithRole("explore"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("main short name: %v", err)
	}
	if _, err := host.ext.AgentProfile("explore"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("delegated short name: %v", err)
	}
	for _, id := range []string{"project/explore", "builtin/explore"} {
		p, err := host.ext.AgentProfile(id)
		if err != nil || p.Name != id {
			t.Fatalf("qualified %s: %s, %v", id, p.Name, err)
		}
	}
}

func TestMainRoleSurvivesSessionAndModelRebuild(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	seedPersistConfig(t)
	path := filepath.Join(t.TempDir(), "reviewer.role.yaml")
	if err := os.WriteFile(path, []byte("schema_version: 2\nid: reviewer\nname: Reviewer\ninstructions: Inspect selected changes only.\nskills: [{use: builtin/check, load: always}]\ntools: [builtin/read]\nmodel: deepseek/alt\nmax_steps: 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := NewWithRole(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testutil.Cleanup(t, b.Close) })
	verify := func(e *runner.Executor) {
		t.Helper()
		if got := b.ToolNames(); len(got) != 1 || got[0] != "read" {
			t.Fatalf("catalog: %v", got)
		}
		prompt := roleRequestText(b)
		if !strings.Contains(prompt, "Inspect selected changes only.") || !strings.Contains(prompt, "Skill: builtin/check") {
			t.Fatal("lost role instructions or skill")
		}
		if got := e.ToolDescriptors(); len(got) != 1 || got[0].Name != "read" {
			t.Fatalf("unexpected model tools: %+v", got)
		}
		if e.CheckToolPolicy("task") == nil || e.CheckToolPolicy("shell") == nil {
			t.Fatal("lost role tool ceiling")
		}
		if b.CurrentModel().Name != "deepseek/alt" {
			t.Fatal("lost selected model")
		}
		models, active := b.SelectableModels()
		if len(models) != 1 || active != "deepseek/alt" || models[0].Name != active {
			t.Fatalf("role model choices = %v, active %q", models, active)
		}
		menu, ok := b.CommandMenu(t.Context(), "/model")
		if !ok || len(menu.Items) != 1 || menu.Items[0].Value != "/model "+active || !menu.Items[0].Current {
			t.Fatalf("role model menu = %+v", menu)
		}
		result, err := b.ExecuteCommand(t.Context(), "/model", &subagentDemoHost{})
		if err != nil || !strings.Contains(result.Output, active) || strings.Contains(result.Output, "deepseek/default") {
			t.Fatalf("role model command = %q, %v", result.Output, err)
		}
	}
	verify(b.ag.Executor())
	b.EnsureSessionIdentity()
	previous := b.sessions.store.CurrentID()
	b.sessions.ctxMgr.Add("user", "Review this change.")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	if err := b.ResumeSession(previous); err != nil {
		t.Fatal(err)
	}
	b.SetFullAccess(true)
	if _, err := b.SelectSessionModel("", new("high")); err != nil {
		t.Fatal(err)
	}
	verify(b.ag.Executor())
	persisted, err := config.Load()
	if err != nil || persisted.Active != "deepseek/default" {
		t.Fatalf("persisted model changed: %v", err)
	}
}

func TestNamedRoleRejectsDelegatedModeAcrossSessionBoundaries(t *testing.T) {
	t.Chdir(t.TempDir())
	host := newPersistTestBot(t)
	host.sessions.ctxMgr.Add("user", "coordinate changes")
	if err := host.SetInteractionMode(mode.SuperAgent); err != nil {
		t.Fatal(err)
	}
	id := host.CurrentSessionID()
	b, err := NewWithRole("builtin/explore")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	previous := b.CurrentSessionID()
	menu, ok := b.CommandMenu(t.Context(), "/mode")
	if !ok || len(menu.Items) != 2 || menu.Items[0].Key != "standard" || menu.Items[1].Key != "plan" {
		t.Fatalf("role mode menu = %+v", menu)
	}
	if err := b.SetInteractionMode(mode.SuperAgent); err == nil || b.InteractionMode() != mode.Standard {
		t.Fatalf("named role selected coordinator mode: %v", err)
	}
	result, err := b.ExecuteCommand(t.Context(), "/mode super-agent", &subagentDemoHost{})
	if err != nil || !strings.Contains(result.Output, "cannot delegate") || b.InteractionMode() != mode.Standard {
		t.Fatalf("mode command = %+v, %v", result, err)
	}
	if err := b.ResumeSession(id); err == nil || b.CurrentSessionID() != previous || b.InteractionMode() != mode.Standard {
		t.Fatalf("incompatible resume changed current session or mode: %v", err)
	}
	d, _ := mode.Resolve(mode.SuperAgent)
	if _, err := b.Run(mode.WithSnapshot(t.Context(), d.Snapshot), "inspect", nil, &subagentDemoHost{}); err == nil || !strings.Contains(err.Error(), "cannot delegate") {
		t.Fatalf("admitted a captured coordinator policy: %v", err)
	}
	if err := host.SetInteractionMode(mode.Plan); err != nil {
		t.Fatal(err)
	}
	if err := b.ResumeSession(id); err != nil || b.InteractionMode() != mode.Plan {
		t.Fatalf("compatible resume: %v, mode %q", err, b.InteractionMode())
	}
}

func TestMainRoleSkillTracksWorkspaceReload(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	seedPersistConfig(t)
	dir := filepath.Join(".nekocode", "skills", "review-workflow")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeSkill := func(frontmatter, instructions string) {
		t.Helper()
		content := "---\nname: review-workflow\ndescription: Review test workflow\n" + frontmatter + "---\n" + instructions
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeSkill("", "Original workflow instructions.")
	path := filepath.Join(t.TempDir(), "reviewer.role.yaml")
	if err := os.WriteFile(path, []byte("schema_version: 2\nid: reviewer\nname: Reviewer\ninstructions: Review changes.\nskills: [{use: project/review-workflow, load: always}]\ntools: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := NewWithRole(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testutil.Cleanup(t, b.Close) })
	if !strings.Contains(roleRequestText(b), "Original workflow instructions.") {
		t.Fatal("initial role skill missing")
	}
	writeSkill("disable-model-invocation: true\n", "Manual workflow instructions.")
	b.RefreshExtensions()
	prompt := roleRequestText(b)
	if strings.Contains(prompt, "Original workflow instructions.") || strings.Contains(prompt, "Manual workflow instructions.") {
		t.Fatal("manual-only skill retained in role prompt after reload")
	}
	if _, err := b.runAgent(t.Context(), "Review changes", nil, nil); err == nil || !strings.Contains(err.Error(), "manual-only") {
		t.Fatalf("run with unavailable role skill: %v", err)
	}
	writeSkill("", "Replacement workflow instructions.")
	b.RefreshExtensions()
	if !strings.Contains(roleRequestText(b), "Replacement workflow instructions.") {
		t.Fatal("replacement skill missing after reload")
	}
}

func TestMainRoleCompactionDefaultsToRoleModel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	for _, tc := range []struct{ override, want string }{
		{"", "reviewer"}, {"local/summary", "summary"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct{ Model string }
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Model != tc.want {
					t.Errorf("summary request model = %q, want %q: %v", request.Model, tc.want, err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"<summary>Summary of earlier questions and answers.</summary>"}}]}`+"\n\ndata: [DONE]\n\n")
			}))
			defer server.Close()
			cfg := config.Config{Active: "local/default", CompactionModel: tc.override,
				Providers: []config.ProviderConfig{{Name: "local", BaseURL: server.URL + "/v1", Protocol: "openai",
					Models: []config.ModelDefinition{{Name: "default", Model: "default"}, {Name: "reviewer", Model: "reviewer"}, {Name: "summary", Model: "summary"}},
				}}}
			if err := config.Save(cfg); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "review.role.yaml")
			if err := os.WriteFile(path, []byte("schema_version: 2\nid: review\ninstructions: Review only.\nmodel: local/reviewer\n"), 0600); err != nil {
				t.Fatal(err)
			}
			b, err := NewWithRole(path)
			if err != nil {
				t.Fatal(err)
			}
			defer testutil.Cleanup(t, b.Close)
			for range 8 {
				b.sessions.ctxMgr.Add("user", "Old question")
				b.sessions.ctxMgr.Add("assistant", "Old reply")
			}
			if applied, err := b.sessions.ctxMgr.Summarize(t.Context()); !applied || err != nil {
				t.Fatalf("compaction applied = %t, error = %v", applied, err)
			}
		})
	}
}

func roleRequestText(b *Bot) string {
	var text strings.Builder
	for _, msg := range b.sessions.ctxMgr.BuildRequest(ctxmgr.ModelRequest{}) {
		text.WriteString(msg.Content)
		text.WriteByte('\n')
	}
	return text.String()
}

func TestMainRoleComposeBudget(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	seedPersistConfig(t)
	path := filepath.Join(t.TempDir(), "reader.role.yaml")
	if err := os.WriteFile(path, []byte("schema_version: 2\nid: reader\ninstructions: Read files.\ntools: [builtin/read, builtin/compose]\ncompose_max_calls: 24\n"), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := NewWithRole(path)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	check := func() {
		t.Helper()
		for _, d := range b.ag.Executor().ToolDescriptors() {
			if d.Name == "compose" && strings.Contains(d.Description, "24 calls per program.") {
				return
			}
		}
		t.Fatal("compose budget missing from foreground tool description")
	}
	check()
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	check()
	if err := b.ag.Executor().CheckToolPolicy("shell"); err == nil {
		t.Fatal("budget widened role permissions")
	}
}
