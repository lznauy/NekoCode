package extension

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	skill "nekocode/extension/skills"
	"nekocode/internal/command"
	"nekocode/internal/i18n"
	"nekocode/protocol"
)

type skillHost struct {
	*command.Handler
	updates int
}

func (h *skillHost) RegisterSkills(names []string, load func(string) (string, bool)) {
	// A host may resolve a skill while constructing its menu.
	_, _ = load("unknown")
	h.updates++
	h.Handler.RegisterSkills(names, load)
}

func TestHostCanUseSkillLoaderDuringRegistrationAndReload(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	m := newAgentManager()
	defer m.Close()
	host := &skillHost{Handler: command.New(command.Deps{})}
	m.RegisterCommands(host)
	m.Reload(nil)
	if host.updates != 2 || !host.Parse("/skills").Registered() {
		t.Fatalf("missing command registration or skill updates: %d", host.updates)
	}
}

func TestManualSkillsAndVisibleLoadErrors(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", filepath.Join(root, "home"))
	dir := filepath.Join(root, ".nekocode", "skills")
	for name, fields := range map[string]string{"manual": "disable-model-invocation: true", "broken": "context: fork", `bad name`: ""} {
		sd := filepath.Join(dir, name)
		if err := os.MkdirAll(sd, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: demo\n"+fields+"\n---\nworkflow"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m := newAgentManager()
	defer m.Close()
	m.Reload(nil)
	if _, ok := m.Skill("manual"); !ok {
		t.Fatal("manual selection unavailable")
	}
	contextManager := ctxmgr.New(ctxmgr.Config{})
	handler := command.New(command.Deps{CtxMgr: contextManager, ToolRegistry: m.tools})
	m.RegisterCommands(handler)
	if result, err := handler.Parse("$manual").Execute(t.Context()); err != nil || result.Action != protocol.CommandHandled || !strings.Contains(result.Output, "manual") {
		t.Fatalf("manual command: %+v (%v)", result, err)
	}
	loaded := m.LoadedSkills()
	if !loaded["manual"] {
		t.Fatal("manual skill missing from session markers")
	}
	delete(loaded, "manual")
	if !m.Snapshot().LoadedSkills["manual"] {
		t.Fatal("session markers alias the skill registry")
	}
	if _, err := m.ModelSkill("manual"); err == nil {
		t.Fatal("automatic invocation allowed")
	}
	path := filepath.Join(dir, "broken", "SKILL.md")
	if len(m.skills.LoadErrors()) != 2 {
		t.Fatalf("snapshot errors: %v", m.skills.LoadErrors())
	}
	if cmd := handler.Parse("/skills"); !cmd.Registered() || !cmd.Local() {
		t.Fatal("read-only /skills command unavailable")
	}
	for _, tc := range []struct {
		lang  i18n.Language
		label string
	}{{i18n.English, "Load errors · 2"}, {i18n.Chinese, "加载错误 · 2"}} {
		menu, ok := handler.Menu(i18n.WithLanguage(t.Context(), tc.lang), "/skills")
		if !ok || len(menu.Items) == 0 || menu.Items[len(menu.Items)-1].Label != tc.label {
			t.Fatalf("%s skill menu: %+v", tc.lang, menu)
		}
	}

	report, cmdErr := handler.Parse("/skills").Execute(t.Context())
	if cmdErr != nil || report.Action != protocol.CommandHandled {
		t.Fatal("/skills not handled")
	}
	for _, want := range []string{"$manual (manual-only)", path, "unsupported context", filepath.Join(dir, "bad name", "SKILL.md"), "$ command identifier", "whitespace"} {
		if !strings.Contains(report.Output, want) {
			t.Fatalf("report missing %q: %s", want, report.Output)
		}
	}
}

func TestWorkflowHistoryDoesNotRetainOversizedCatalog(t *testing.T) {
	m := newAgentManager()
	defer m.Close()
	content := strings.Repeat("x", maxCachedWorkflowBytes) + "workflow-end"
	binding := &RoleBinding{OnDemand: []*skill.Skill{{Name: "long", Content: content}}}
	m.InstallRoleBinding(binding)
	var buf bytes.Buffer
	if err := m.WriteRoleHistory(&buf, binding); err != nil {
		t.Fatal(err)
	}
	if m.workflows != nil || !bytes.Contains(buf.Bytes(), []byte("workflow-end")) {
		t.Fatal("large workflow should be hashed in full without retaining the encoded catalog")
	}
}
