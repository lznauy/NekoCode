package impl

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDiscoverNestedProtectedPathsRespectsDepthSkipAndSymlinks(t *testing.T) {
	root := t.TempDir()
	mustMkdir := func(rel string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite := func(rel string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Depth 0 (top-level) should not be duplicated by nested discovery.
	mustMkdir(".vscode")
	mustWrite(".mcp.json")
	mustWrite(".git/objects/.mcp.json") // inside top-level .git -> skipped

	// Depth 1..3 nested targets should be discovered.
	mustMkdir("packages/web/.vscode")
	mustWrite("services/api/.mcp.json")
	mustMkdir("libs/sub/.git/hooks")
	mustWrite("libs/sub/.git/config")
	mustWrite("libs/wt/.git") // worktree/submodule pointer file
	mustWrite("a/b/c/.bashrc")

	// Depth 4 (beyond max depth 3) and skipped heavy directories should be ignored.
	mustWrite("a/b/c/d/.mcp.json")
	mustWrite("node_modules/pkg/.mcp.json")
	mustMkdir("vendor/lib/.vscode")

	// Symlink loop must not hang discovery.
	if err := os.Symlink(root, filepath.Join(root, "loop")); err != nil {
		t.Fatal(err)
	}

	dirs, files := discoverNestedProtectedPaths(root, false)
	for _, wantDir := range []string{
		filepath.Join("packages", "web", ".vscode"),
		filepath.Join("libs", "sub", ".git", "hooks"),
	} {
		if !slices.Contains(dirs, wantDir) {
			t.Errorf("missing nested dir %q in %v", wantDir, dirs)
		}
	}
	for _, wantFile := range []string{
		filepath.Join("services", "api", ".mcp.json"),
		filepath.Join("libs", "sub", ".git", "config"),
		filepath.Join("libs", "wt", ".git"),
		filepath.Join("a", "b", "c", ".bashrc"),
	} {
		if !slices.Contains(files, wantFile) {
			t.Errorf("missing nested file %q in %v", wantFile, files)
		}
	}
	for _, unwanted := range []string{
		".mcp.json",
		filepath.Join(".git", "objects", ".mcp.json"),
		filepath.Join("a", "b", "c", "d", ".mcp.json"),
		filepath.Join("node_modules", "pkg", ".mcp.json"),
	} {
		if slices.Contains(files, unwanted) {
			t.Errorf("unexpected file %q in %v", unwanted, files)
		}
	}
	if slices.Contains(dirs, filepath.Join("vendor", "lib", ".vscode")) {
		t.Errorf("vendor should be skipped: %v", dirs)
	}

	// allowGitConfig=true omits nested .git/config while keeping hooks locked.
	dirs2, files2 := discoverNestedProtectedPaths(root, true)
	if !slices.Contains(dirs2, filepath.Join("libs", "sub", ".git", "hooks")) {
		t.Errorf("allowGitConfig must keep nested hooks: %v", dirs2)
	}
	if slices.Contains(files2, filepath.Join("libs", "sub", ".git", "config")) {
		t.Errorf("allowGitConfig should omit nested .git/config: %v", files2)
	}
}
