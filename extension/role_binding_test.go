package extension

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"nekocode/agent/contextmgr"
	"nekocode/extension/mcp"
	"nekocode/extension/roles"
	"nekocode/internal/command"
	"nekocode/protocol"
	"nekocode/tools"
	"nekocode/tools/core"
)

func TestRoleBindsExistingSkillWithPunctuationAndUnicode(t *testing.T) {
	root := t.TempDir()
	const name = "deploy.prod+工具"
	roleDir := filepath.Join(root, ".nekocode", "roles", "reader")
	skillDir := filepath.Join(root, ".nekocode", "skills", name)
	for _, dir := range []string{roleDir, skillDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: Guide\n---\nReview the release."), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := "schema_version: 2\nid: reader\ninstructions: Read docs\nskills: [{use: project/" + name + "}]\n"
	if err := os.WriteFile(filepath.Join(roleDir, "role.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	profile, err := roles.LoadMain(root, "project/reader", nil)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := BindRole(t.Context(), profile, root, nil, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer bound.Close()
	if len(bound.OnDemand) != 1 || bound.OnDemand[0].Name != "project/"+name || bound.OnDemand[0].Content != "Review the release." {
		t.Fatalf("unexpected bound workflow: %+v", bound.OnDemand)
	}
}

func TestRoleOnDemandSkillMustFitToolOutput(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".nekocode", "skills", "handbook")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// The body alone fits. Formatting and the resource directory tip it over.
	body := strings.Repeat("x", core.MaxSkillOutputBytes-128)
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: handbook\ndescription: Handbook\n---\n"+body), 0600); err != nil {
		t.Fatal(err)
	}
	profile := roles.Profile{Name: "reader", Package: &roles.Package{Skills: []roles.SkillRef{{Use: "project/handbook"}}}}
	check := func(entry string) (*RoleBinding, error) {
		if entry == "inspect" {
			return InspectRole(t.Context(), profile, root, nil)
		}
		return BindRole(t.Context(), profile, root, nil, entry, nil)
	}
	for _, entry := range []string{"inspect", "main", "delegated"} {
		if _, err := check(entry); err == nil || !strings.Contains(err.Error(), "project/handbook") || !strings.Contains(err.Error(), "load: always") {
			t.Fatalf("%s accepted undeliverable required workflow or omitted the remedy: %v", entry, err)
		}
	}
	required := false
	profile.Package.Skills[0].Required = &required
	b, err := check("main")
	if err != nil || len(b.Warnings) != 1 || len(b.OnDemand) != 0 || len(b.Profile.Tools) != 0 {
		t.Fatalf("unavailable optional skill remained visible: %+v, %v", b, err)
	}
	profile.Package.Skills[0].Required = nil
	profile.Package.Skills[0].Load = "always"
	b, err = check("delegated")
	if err != nil || len(b.Always) != 1 || !strings.Contains(b.Always[0], body) {
		t.Fatalf("preloading complete workflow: %v", err)
	}
}

func TestPackagedRoleSkipsStandaloneCatalogOnLoadAndReload(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(root, ".nekocode", "roles", "other")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "role.yaml"), []byte("schema_version: 2\nid: other\ninstructions: Review.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, packaged := range []bool{false, true} {
		m := New(Config{ProjectRoot: root, PackageRole: packaged, Tools: tools.New()})
		t.Cleanup(m.Close)
		for range 2 {
			m.Reload(nil)
			_, err := m.AgentProfile("project/other")
			if (err == nil) == packaged {
				t.Fatalf("packaged=%t, unrelated profile lookup: %v", packaged, err)
			}
		}
	}
}

func TestReinstallRolePreservesOnlyLoadedMatchingWorkflow(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	writeWorkflow := func(base, body string) {
		t.Helper()
		dir := filepath.Join(base, ".nekocode", "skills", "review")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: review\ndescription: Review\n---\n"+body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeWorkflow(root, "Review the project.")
	writeWorkflow(home, "Review the project.")
	ctx := contextmgr.New(contextmgr.Config{})
	reg := tools.New()
	m := New(Config{ProjectRoot: root, PackageRole: true, Context: ctx, Tools: reg})
	defer m.Close()
	handler := command.New(command.Deps{CtxMgr: ctx, ToolRegistry: reg})
	m.RegisterCommands(handler)
	install := func(refs ...string) {
		t.Helper()
		profile := roles.Profile{Name: "reader", Package: &roles.Package{}}
		for _, ref := range refs {
			profile.Package.Skills = append(profile.Package.Skills, roles.SkillRef{Use: ref})
		}
		b, err := BindRole(t.Context(), profile, root, nil, "main", nil)
		if err != nil {
			t.Fatal(err)
		}
		m.InstallRoleBinding(b)
	}
	install("project/review", "user/review")
	loadProject := func() {
		t.Helper()
		if got, err := handler.Parse("$project/review").Execute(t.Context()); err != nil || got.Action != protocol.CommandHandled || !m.Snapshot().LoadedSkills["project/review"] {
			t.Fatalf("role skill command failed: %+v, %v", got, err)
		}
	}
	loadProject()
	install("project/review", "user/review")
	if got := m.Snapshot().LoadedSkills; !got["project/review"] || got["user/review"] {
		t.Fatalf("reloading unchanged definitions lost the loaded source: %v", got)
	}
	writeWorkflow(root, "Review the updated project.")
	install("project/review", "user/review")
	if got := m.Snapshot().LoadedSkills; len(got) != 0 {
		t.Fatalf("replacement workflow inherited loaded state: %v", got)
	}
	loadProject()
	if err := os.WriteFile(filepath.Join(root, ".nekocode", "skills", "review", "checklist.md"), []byte("Review checklist"), 0600); err != nil {
		t.Fatal(err)
	}
	install("project/review", "user/review")
	if m.Snapshot().LoadedSkills["project/review"] {
		t.Fatal("a new resource was listed as already delivered")
	}
	loadProject()
	install("user/review")
	if got := m.Snapshot().LoadedSkills; len(got) != 0 {
		t.Fatalf("removed project workflow still marked loaded: %v", got)
	}
}

func TestRolePublishesOnlyDeclaredMethods(t *testing.T) {
	server := sdk.NewServer(&sdk.Implementation{Name: "docs", Version: "1"}, nil)
	for _, name := range []string{"read", "write"} {
		server.AddTool(&sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{}, nil
		})
	}
	endpoint := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	defer endpoint.Close()
	required := false
	profile := roles.Profile{Name: "reader", Package: &roles.Package{MCP: []roles.MCPRef{
		{Use: "user/docs", Tools: []string{"read", "read"}},
		{Use: "user/optional", Tools: []string{"read", "missing"}, Required: &required},
	}}}
	cfg := RoleServer{Config: mcp.ServerConfig{URL: endpoint.URL}, Enabled: true}
	defs := map[string]RoleServer{"user/docs": cfg, "user/optional": cfg}
	b, err := BindRole(t.Context(), profile, t.TempDir(), defs, "delegated", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	want := []mcp.ToolIdentity{{Server: "user/docs", Tool: "read"}}
	if got := b.manager.CaptureTools().Identities(); !slices.Equal(got, want) {
		t.Errorf("role manager retained undeclared methods: %v", got)
	}
	if !slices.Equal(b.MCP.Identities(), want) || !slices.Equal(b.Profile.Tools, []string{core.MCPRoleTargetName("user/docs", "read"), "capability"}) {
		t.Errorf("role view=%v tools=%v", b.MCP.Identities(), b.Profile.Tools)
	}
	servers, health := b.MCPView()
	if len(servers) != 1 || len(health) != 1 || health["user/docs"].ToolCount != 1 || len(b.Warnings) != 1 || !strings.Contains(b.Warnings[0], "missing") {
		t.Errorf("servers=%v health=%v warnings=%v", servers, health, b.Warnings)
	}
	profile.Package.MCP[0].Tools = nil
	if empty, err := BindRole(t.Context(), profile, t.TempDir(), defs, "main", nil); err == nil {
		empty.Close()
		t.Error("bound an empty role declaration")
	}
}
