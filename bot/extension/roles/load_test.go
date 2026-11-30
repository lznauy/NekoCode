package roles

import (
	"slices"
	"testing"
)

func knownTool(name string) bool {
	return name == "read"
}

func builtinProfiles(t *testing.T) []Profile {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	catalog := Discover(t.TempDir())
	if len(catalog.Errors) != 0 || len(catalog.Profiles) != 3 {
		t.Fatalf("embedded roles: %+v", catalog)
	}
	return slices.DeleteFunc(catalog.Profiles, func(p Profile) bool { return p.RequiredRole != "" })
}

func TestBuiltinsAreIndependentAndReadOnly(t *testing.T) {
	p := builtinProfiles(t)
	for _, tool := range []string{"shell", "process", "edit", "write"} {
		if slices.Contains(p[1].Tools, tool) {
			t.Fatal("explore gained write tools")
		}
	}
	p[0].Tools[0] = "bad"
	if builtinProfiles(t)[0].Tools[0] != "read" {
		t.Fatal("shared builtin slice")
	}
}

func TestBuiltinNavigationCapabilities(t *testing.T) {
	for _, p := range builtinProfiles(t) {
		for _, name := range []string{"index", "tree", "diff", "lsp_definition", "lsp_references", "lsp_hover", "lsp_diagnostics"} {
			if !slices.Contains(p.Tools, name) {
				t.Errorf("%s cannot use %s", p.Name, name)
			}
		}
	}
}
