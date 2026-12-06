package roles

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLegacyTodoRoleTools(t *testing.T) {
	const manifest = "schema_version: 2\nid: planner\ninstructions: Plan work.\ntools: [builtin/todo_write, builtin/todo_update]\n"
	want := []string{"todo_create", "todo_update"}
	p, err := parsePackage([]byte(manifest), RoleFile{}, func(name string) bool { return slices.Contains(want, name) })
	if err != nil || !slices.Equal(p.Tools, want) {
		t.Fatalf("legacy role tools = %v, err = %v", p.Tools, err)
	}
	if _, err := parsePackage([]byte(manifest), RoleFile{}, func(name string) bool { return name == "todo_update" }); err == nil {
		t.Fatal("accepted a role whose host lacks todo_create")
	}
}

func TestPackageDiscoveryAndSelection(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	write := func(root, id, body string) {
		t.Helper()
		dir := filepath.Join(root, ".nekocode", "roles", id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "role.yaml"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const manifest = "schema_version: 2\nid: reader\nname: Reader\ninstructions: Read the document.\ntools: [builtin/read]\n"
	write(home, "reader", manifest)
	write(project, "reader", manifest)
	write(project, "invalid", manifest)
	write(project, "nested/wrong", "invalid")
	c := Discover(project)
	if err := os.WriteFile(filepath.Join(project, "legacy"), []byte("schema_version: 1\nid: legacy\ninstructions: Read only\ntools: [read]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadMain(project, filepath.Join(project, "legacy"), knownTool); err == nil {
		t.Fatal("accepted a v1 role")
	}
	if len(c.Profiles) != 5 || len(c.Errors) != 2 || c.Errors["project/invalid"] == "" {
		t.Fatalf("%+v", c)
	}
	if _, err := LoadMain(project, "reader", knownTool); err == nil || !strings.Contains(err.Error(), "project/reader or user/reader") {
		t.Fatalf("ambiguity: %v", err)
	}
	for _, sel := range []string{"project/reader", filepath.Join(project, ".nekocode", "roles", "reader", "role.yaml")} {
		p, err := LoadMain(project, sel, knownTool)
		if err != nil || p.Name != "project/reader" || p.Package == nil || len(p.Tools) != 1 || p.Tools[0] != "read" {
			t.Fatalf("%s: %+v %v", sel, p, err)
		}
	}
	for _, line := range []string{"tools: [read]", "tools: [builtin/skill]", "tools: [builtin/task]", "skills: [{use: self/../secret}]", "mcp: [{use: project/api, tools: ['*']}]", "illegal_field: yes"} {
		write(project, "reader", strings.ReplaceAll(manifest, "tools: [builtin/read]", line))
		if _, err := LoadMain(project, "project/reader", nil); err == nil {
			t.Errorf("accepted %s", line)
		}
	}
}

func TestPackageRejectsIncompleteDependencies(t *testing.T) {
	const base = "schema_version: 2\nid: reader\ninstructions: Read documents.\n"
	for _, field := range []string{
		"skills:", "skills: [null]", "skills: [{use: builtin/check}, null]",
		"skills: [{use: project/.}]", "skills: [{use: project/..}]", "skills: [{use: project/group/name}]",
		`skills: [{use: 'project/group\name'}]`, "skills: [{use: 'project/two words'}]",
		"mcp:", "mcp: [null]", "mcp: [{use: user/doc, tools: [read]}, null]",
		"mcp: [{use: user/doc, tools: [read, null]}]",
		"mcp: [{use: user/doc, tools: [42]}]",
	} {
		if _, err := parsePackage([]byte(base+field), RoleFile{}, nil); err == nil {
			t.Errorf("accepted incomplete declaration %s", field)
		}
	}
	for _, field := range []string{"", "skills: []\nmcp: []", "mcp: [{use: user/doc, tools: ['42']}]"} {
		p, err := parsePackage([]byte(base+field), RoleFile{}, nil)
		if err != nil {
			t.Errorf("valid declaration %q: %v", field, err)
		} else if (field == "") != (p.Package.MCP == nil) {
			t.Errorf("changed saved profile representation for %q: %#v", field, p.Package.MCP)
		}
	}
}

func TestSchemaVersionResolvesTheSameByIDAndFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project := t.TempDir()
	dir := filepath.Join(project, ".nekocode", "roles", "reader")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	standalone := filepath.Join(project, "reader.yaml")
	manifest := []byte("schema_version: 0x2\nid: reader\ninstructions: Read docs.\ntools: [builtin/read]\n")
	for _, path := range []string{filepath.Join(dir, "role.yaml"), standalone} {
		if err := os.WriteFile(path, manifest, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, selector := range []string{"project/reader", standalone} {
		if p, err := LoadMain(project, selector, knownTool); err != nil || p.Package == nil {
			t.Errorf("select %s: package = %v, error = %v", selector, p.Package, err)
		}
	}
}

func TestPublicSkillsRejectIncompleteAgentCardEntries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project := t.TempDir()
	path := filepath.Join(project, "actor.yaml")
	const valid = "{id: review, name: Review, description: Review code, tags: [code]}"
	for _, tc := range []struct {
		skills string
		valid  bool
	}{
		{"[]", true},
		{"[" + valid + "]", true},
		{"[null]", false},
		{"[" + valid + ", null]", false},
		{"[" + strings.Replace(valid, "[code]", "[code, null]", 1) + "]", false},
		{"[" + strings.Replace(valid, "[code]", "[42]", 1) + "]", false},
		{"[" + strings.Replace(valid, "[code]", "['42']", 1) + "]", true},
	} {
		data := "schema_version: 2\nid: actor\ninstructions: Review code.\na2a:\n  skills: " + tc.skills
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		p, err := LoadMain(project, path, nil)
		if (err == nil) != tc.valid {
			t.Errorf("%s: public skills = %v, error = %v", tc.skills, p.PublicSkills, err)
		}
	}
}

func TestQualifiedRoleLookupDoesNotListRolesDirectory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	rolesDir := filepath.Join(root, ".nekocode", "roles")
	dir := filepath.Join(rolesDir, "reader")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "role.yaml"), []byte("schema_version: 2\nid: reader\ninstructions: Read\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(rolesDir, 0111); err != nil {
		t.Skip(err)
	}
	defer os.Chmod(rolesDir, 0700)
	if _, err := os.ReadDir(rolesDir); err == nil {
		t.Skip("filesystem permits listing a search-only directory")
	}
	file, err := LookupFile(root, "project/reader")
	if err != nil || file.Path != filepath.Join(dir, "role.yaml") {
		t.Fatalf("qualified role lookup: %+v, %v", file, err)
	}
}
