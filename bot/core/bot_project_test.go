package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/bot/config"
	ctxmgr "nekocode/bot/contextmgr"
	"nekocode/bot/project"
	"nekocode/bot/prompt"
	"nekocode/bot/provider/types"
	"nekocode/bot/session"
	"nekocode/protocol"
)

func writeWorkspaceFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestProjectMCPDoesNotContaminateGlobalConfiguration(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	settings := b.Configuration()
	settings.MCPServers = map[string]config.MCPServerConfig{
		"override":  {Command: "global", Args: []string{"global-arg"}, Env: map[string]string{"SECRET": "global"}, Enabled: true},
		"disabled":  {Command: "global", Enabled: true},
		"inherited": {Command: "global", Enabled: true},
	}
	if err := b.ApplyConfiguration(settings); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceFile(t, b.project.MCPPath(), `{"mcpServers":{"override":{"command":"project"},"disabled":{"enabled":false}}}`)
	b.RefreshExtensions()
	if len(b.project.Diagnostics) != 0 {
		t.Fatal(b.project.Diagnostics)
	}
	servers := b.effectiveMCPServers()
	if len(servers) != 2 || servers["override"].Command != "project" || len(servers["override"].Args) != 0 || len(servers["override"].Env) != 0 || servers["inherited"].Command != "global" {
		t.Fatalf("bad effective config: %+v", servers)
	}
	if err := b.SwitchModel("deepseek/alt"); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.MCPServers["override"].Command != "global" || !saved.MCPServers["disabled"].Enabled {
		t.Fatalf("project leaked into global: %+v", saved.MCPServers)
	}
	view := b.Extensions()
	for _, srv := range view.ConfiguredMCP {
		if srv.Name == "override" && (srv.Source != b.project.MCPPath() || srv.Command != "project") {
			t.Fatalf("bad project source: %+v", srv)
		}
		if srv.Name == "disabled" && srv.Enabled {
			t.Fatal("disabled project override shown enabled")
		}
	}
}

func TestMCPCommandIncludesWorkspaceDefinitions(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	writeWorkspaceFile(t, filepath.Join(root, ".nekocode", ".mcp.json"), `{"mcpServers":{
		"workspace-broken":{"command":"/definitely/missing/nekocode-mcp"},
		"workspace-disabled":{"enabled":false}
	}}`)
	b := newPersistTestBot(t)

	out, status := b.ExecuteLocalCommand(context.Background(), "/mcp")
	if status != protocol.LocalCommandExecuted {
		t.Fatalf("/mcp status = %v", status)
	}
	for _, want := range []string{"workspace-broken", "workspace-disabled", b.project.MCPPath()} {
		if !strings.Contains(out, want) {
			t.Fatalf("/mcp output missing %q: %s", want, out)
		}
	}
	menu, ok := b.CommandMenu(context.Background(), "/mcp")
	if !ok {
		t.Fatal("/mcp menu unavailable")
	}
	if len(menu.Items) != 2 {
		t.Fatalf("/mcp menu items = %+v, want both workspace definitions", menu.Items)
	}

	writeWorkspaceFile(t, b.project.MCPPath(), `{"mcpServers":{"workspace-reloaded":{"enabled":false}}}`)
	b.RefreshExtensions()
	out, _ = b.ExecuteLocalCommand(context.Background(), "/mcp")
	if !strings.Contains(out, "workspace-reloaded") || strings.Contains(out, "workspace-disabled") || strings.Contains(out, "workspace-broken") {
		t.Fatalf("/mcp output retained stale workspace definitions after reload: %s", out)
	}
}

func TestWorkspaceStartupReloadAndSessionRestore(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	path := filepath.Join(root, "NEKOCODE.md")
	writeWorkspaceFile(t, path, "Use project convention alpha.")
	writeWorkspaceFile(t, filepath.Join(root, ".nekocode", "skills", "local", "SKILL.md"), "---\nname: workspace-local\ndescription: local\n---\nlocal instructions")
	b := newPersistTestBot(t)
	if !strings.Contains(b.ctxMgr.Snapshot().SystemPrompt, "convention alpha") {
		t.Fatal("startup did not load rules")
	}
	if _, ok := b.ext.Skill("workspace-local"); !ok {
		t.Fatal("startup did not load project skill")
	}
	b.ctxMgr.Add("user", "keep this conversation")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	id := b.CurrentSessionID()
	writeWorkspaceFile(t, path, "Use project convention beta.")
	if err := b.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	if got := b.ctxMgr.Snapshot().SystemPrompt; !strings.Contains(got, "convention beta") || strings.Contains(got, "convention alpha") {
		t.Fatalf("stale restored rules: %s", got)
	}
	writeWorkspaceFile(t, path, "Use project convention gamma.")
	p := b.cmd.Parser()
	output, handled := p.Execute(context.Background(), p.Parse("/workspace reload"))
	if !handled || !strings.Contains(output, root) || !strings.Contains(b.ctxMgr.Snapshot().SystemPrompt, "convention gamma") {
		t.Fatalf("reload failed: %s", output)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	b.RefreshExtensions()
	if strings.Contains(b.ctxMgr.Snapshot().SystemPrompt, "convention gamma") {
		t.Fatal("deleted instructions retained")
	}
}

func TestProjectRulesSurviveCompaction(t *testing.T) {
	builder := prompt.New(t.TempDir())
	builder.SetProjectInstructions("NEKOCODE.md", "unique-project-rule")
	m := ctxmgr.New(ctxmgr.Config{SystemPrompt: builder.BuildStatic(), Summarizer: func([]types.Message, string) (string, error) {
		return "<summary>summary of earlier work</summary>", nil
	}})
	for range 8 {
		m.Add("user", "old question")
		m.Add("assistant", "old answer")
	}
	if ok, err := m.Summarize(context.Background()); err != nil || !ok {
		t.Fatalf("compaction: %v %v", ok, err)
	}
	if !strings.Contains(m.Build()[0].Content, "unique-project-rule") {
		t.Fatal("project rules lost during compaction")
	}
}

func TestCrossProjectSessionResumeRejectedBeforeMutation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	other := session.New(t.TempDir())
	saved := other.Current()
	saved.Messages = []types.Message{{Role: "user", Content: "other project history"}}
	if err := other.Save(saved); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	p, _ := project.New(root)
	b := &Bot{cwd: root, project: p, ctxMgr: ctxmgr.New(ctxmgr.Config{})}
	b.initSession()
	before := b.CurrentSessionID()
	if err := b.ResumeSession(saved.ID); err == nil || !strings.Contains(err.Error(), "session belongs to") {
		t.Fatalf("resume: %v", err)
	}
	if b.CurrentSessionID() != before || len(b.ctxMgr.Snapshot().Transcript) != 0 {
		t.Fatal("rejected resume mutated current session")
	}
}

func TestProjectDirectoryAliases(t *testing.T) {
	root := t.TempDir()
	if !sameProjectDirectory(root, filepath.Join(root, ".")) || sameProjectDirectory(root, t.TempDir()) {
		t.Fatal("incorrect project directory identity")
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if !sameProjectDirectory(root, alias) {
		t.Fatal("symlink to the same project rejected")
	}
}

func TestProjectRefreshConcurrentWithExtensionViews(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	writeWorkspaceFile(t, b.project.MCPPath(), `{"mcpServers":{"local":{"enabled":false}}}`)
	b.ctxMgr.Add("user", "saved conversation")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	id := b.CurrentSessionID()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				b.Extensions()
				b.CommandMenu(context.Background(), "$")
				b.ExecuteLocalCommand(context.Background(), "/help")
			}
		}
	}()
	defer func() { close(stop); <-done }()
	for range 20 {
		if _, err := b.NewSession(); err != nil {
			t.Fatal(err)
		}
		if err := b.ResumeSession(id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSessionWithoutCWDHasExplicitDiagnostic(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := session.New("")
	saved := manager.Current()
	saved.Messages = []types.Message{{Role: "user", Content: "history with missing metadata"}}
	if err := manager.Save(saved); err != nil {
		t.Fatal(err)
	}
	b := &Bot{cwd: t.TempDir(), ctxMgr: ctxmgr.New(ctxmgr.Config{})}
	b.initSession()
	before := b.CurrentSessionID()
	if err := b.ResumeSession(saved.ID); err == nil || !strings.Contains(err.Error(), "missing cwd") {
		t.Fatalf("missing cwd diagnostic: %v", err)
	}
	if b.CurrentSessionID() != before {
		t.Fatal("invalid session mutated active identity")
	}
}

func TestSessionSwitchDefersProjectReloadWhileWorkerUsesServices(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	b := newPersistTestBot(t)
	path := b.project.InstructionsPath()
	writeWorkspaceFile(t, path, "original project rules")
	b.reloadProject()
	if !strings.Contains(b.project.Instructions, "original project rules") {
		t.Fatal("fixture did not load")
	}
	b.backgroundLeases.Add(1)
	writeWorkspaceFile(t, path, "changed project rules")
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.project.Instructions, "original project rules") {
		t.Fatal("session switch reloaded leased project services")
	}
	b.backgroundLeases.Add(-1)
	b.reloadProject()
	if !strings.Contains(b.project.Instructions, "changed project rules") {
		t.Fatal("project did not refresh after release")
	}
}

func TestLastWorkerReleaseRefreshesDeferredProjectAtIdleBoundary(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	path := b.project.InstructionsPath()
	writeWorkspaceFile(t, path, "original rules")
	b.reloadProject()
	b.backgroundLeases.Add(1)
	writeWorkspaceFile(t, path, "updated rules")
	b.reloadProject()
	if !b.projectReloadPending.Load() {
		t.Fatal("leased reload was forgotten")
	}
	// A running foreground operation prevents asynchronous mutation of its services.
	if err := b.operations.acquire(t.Context(), foregroundOperation); err != nil {
		t.Fatal(err)
	}
	b.releaseBackgroundLease()
	b.mu.Lock()
	original := b.project.Instructions
	b.mu.Unlock()
	if !strings.Contains(original, "original rules") {
		b.operations.release()
		t.Fatal("release reloaded active services")
	}
	b.operations.release()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		instructions := b.project.Instructions
		b.mu.Unlock()
		if strings.Contains(instructions, "updated rules") && !b.projectReloadPending.Load() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("deferred project reload not applied after final worker release")
}

func TestDeferredProjectReloadDoesNotReopenClosedBot(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.backgroundLeases.Add(1)
	b.reloadProject()
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.operations.acquire(t.Context(), foregroundOperation); err != nil {
		t.Fatal(err)
	}
	b.releaseBackgroundLease()
	b.operations.release()
	// The same boundary used by the delayed release must ignore shutdown.
	b.flushPendingProjectReload()
	if !b.closed.Load() || !b.projectReloadPending.Load() {
		t.Fatal("shutdown consumed a deferred reload")
	}
}

func TestForegroundWaitsForDeferredProjectReload(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.backgroundLeases.Add(1)
	b.reloadProject()
	// Hold project I/O until a foreground request has arrived during the refresh.
	b.projectReloadMu.Lock()
	locked := true
	defer func() {
		if locked {
			b.projectReloadMu.Unlock()
		}
	}()
	b.releaseBackgroundLease()
	deadline := time.Now().Add(3 * time.Second)
	for {
		b.operations.mu.Lock()
		refreshing := b.operations.done != nil && b.operations.kind == projectRefresh
		b.operations.mu.Unlock()
		if refreshing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("deferred refresh never started")
		}
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.Run(ctx, "cancelled while refreshing", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter: %v", err)
	}
	completed := make(chan error, 1)
	go func() { _, err := b.ExecuteCommand(t.Context(), "ordinary input", nil); completed <- err }()
	select {
	case err := <-completed:
		t.Fatalf("command returned during project refresh: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	b.projectReloadMu.Unlock()
	locked = false
	select {
	case err := <-completed:
		if err != nil {
			t.Fatalf("command after refresh: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("foreground request did not resume")
	}
}

func TestMCPMenuRejectsRetargetedManifestWithSameDefinition(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	path := filepath.Join(root, ".nekocode", ".mcp.json")
	a, b := filepath.Join(t.TempDir(), "a.json"), filepath.Join(t.TempDir(), "b.json")
	const data = `{"mcpServers":{"docs":{"command":"stub","enabled":false}}}`
	writeWorkspaceFile(t, a, data)
	writeWorkspaceFile(t, b, data)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a, path); err != nil {
		t.Skip(err)
	}
	bot := newPersistTestBot(t)
	menu, ok := bot.CommandMenu(t.Context(), "/mcp")
	if !ok || len(menu.Items) != 1 {
		t.Fatal(menu)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b, path); err != nil {
		t.Fatal(err)
	}
	out, _ := bot.ExecuteLocalCommand(t.Context(), menu.Items[0].Value)
	if !strings.Contains(out, "菜单已过期") {
		t.Fatal(out)
	}
	after, err := os.ReadFile(b)
	if err != nil || string(after) != data {
		t.Fatalf("edited replaced target: %q, %v", after, err)
	}
}
