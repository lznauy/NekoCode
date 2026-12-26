package impl

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// High-risk persistence paths inside writable roots (workspace and explicit
// WritePaths) that are locked read-only in workspace-write mode to prevent
// prompt-injected commands from planting host-executed hooks or editor/MCP/shell
// backdoors.
var protectedWorkspaceDirs = []string{
	".git/hooks",
	".vscode",
	".idea",
}

var protectedWorkspaceFiles = []string{
	".git/config",
	".gitmodules",
	".mcp.json",
	".bashrc",
	".bash_profile",
	".zshrc",
	".zprofile",
	".profile",
}

const (
	protectedScanMaxDepth = 3
	protectedScanMaxDirs  = 2000
)

var protectedDirNameSet = map[string]struct{}{
	".vscode": {},
	".idea":   {},
}

var protectedFileNameSet = map[string]struct{}{
	".gitmodules":   {},
	".mcp.json":     {},
	".bashrc":       {},
	".bash_profile": {},
	".zshrc":        {},
	".zprofile":     {},
	".profile":      {},
}

var protectedScanSkipDirs = map[string]struct{}{
	"node_modules":  {},
	"vendor":        {},
	"target":        {},
	"dist":          {},
	"build":         {},
	".venv":         {},
	"venv":          {},
	"__pycache__":   {},
	".next":         {},
	".nuxt":         {},
	".cache":        {},
	".tox":          {},
	".gradle":       {},
	".turbo":        {},
	".parcel-cache": {},
}

// discoverNestedProtectedPaths scans subdirectories under root up to
// protectedScanMaxDepth levels (depth 1..3) for nested high-risk persistence
// targets (e.g. monorepo packages/app/.vscode, services/api/.mcp.json, or
// submodule .git pointer files / .git/hooks / .git/config).
//
// It skips heavy dependency/build directories, never follows directory symlinks
// during traversal, and stops once protectedScanMaxDirs directories have been
// visited so large repositories stay fast (single-digit milliseconds).
func discoverNestedProtectedPaths(root string, allowGitConfig bool) (dirs, files []string) {
	if root == "" {
		return nil, nil
	}
	type item struct {
		abs   string
		rel   string
		depth int
	}
	queue := []item{{abs: root, rel: "", depth: 0}}
	visited := 0

	for len(queue) > 0 && visited < protectedScanMaxDirs {
		cur := queue[0]
		queue = queue[1:]
		visited++

		entries, err := os.ReadDir(cur.abs)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			rel := name
			if cur.rel != "" {
				rel = filepath.Join(cur.rel, name)
			}
			abs := filepath.Join(cur.abs, name)
			mode := entry.Type()

			// Top-level (depth 0) targets are already handled directly by callers;
			// at depth 0 we only enqueue non-skipped subdirectories.
			if cur.depth > 0 {
				if name == ".git" {
					if mode.IsDir() {
						dirs = append(dirs, filepath.Join(rel, "hooks"))
						if !allowGitConfig {
							files = append(files, filepath.Join(rel, "config"))
						}
					} else {
						// Submodule / worktree .git pointer file (or symlink to one).
						files = append(files, rel)
					}
					continue
				}
				if _, ok := protectedDirNameSet[name]; ok {
					dirs = append(dirs, rel)
					continue
				}
				if _, ok := protectedFileNameSet[name]; ok {
					files = append(files, rel)
					continue
				}
			} else if name == ".git" {
				// Never descend into top-level .git/objects, .git/logs, etc.
				continue
			}

			// Descend only into real subdirectories (never follow symlinked dirs)
			// while staying within the depth and directory budget.
			if !mode.IsDir() || mode&os.ModeSymlink != 0 {
				continue
			}
			if _, skip := protectedScanSkipDirs[name]; skip || strings.HasPrefix(name, "bazel-") {
				continue
			}
			if _, isProtectedDir := protectedDirNameSet[name]; isProtectedDir {
				continue
			}
			if cur.depth < protectedScanMaxDepth {
				queue = append(queue, item{abs: abs, rel: rel, depth: cur.depth + 1})
			}
		}
	}

	sort.Strings(dirs)
	sort.Strings(files)
	return dirs, files
}
