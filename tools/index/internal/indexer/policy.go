package indexer

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
)

const (
	indexMaxFiles = 5000
	indexMaxDepth = 10
)

var (
	ignoreDirs = map[string]bool{
		"node_modules": true, "vendor": true, "target": true, ".git": true,
		"dist": true, "build": true, "__pycache__": true, ".cache": true,
		".next": true, ".turbo": true, "coverage": true, "testdata": true,
		".nekocode": true, "venv": true, ".venv": true, "env": true,
	}

	goGeneratedRE = regexp.MustCompile(`\.(pb|mock|generated)\.go$`)

	supportedExts = map[string]bool{
		".go": true, ".js": true, ".jsx": true, ".ts": true, ".tsx": true,
		".mjs": true, ".cjs": true, ".mts": true, ".cts": true,
		".py": true, ".rs": true,
	}
)

// ShouldSkipDir returns true if the directory should be skipped during walks.
func ShouldSkipDir(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return true
	}
	if rel == "." {
		return false
	}
	name := filepath.Base(dir)
	return ignoreDirs[name] || strings.HasPrefix(name, ".") || strings.Count(rel, string(filepath.Separator)) >= indexMaxDepth
}

// SupportsFile reports whether the path is indexable.
func SupportsFile(path string) bool {
	ext := filepath.Ext(path)
	if !supportedExts[ext] {
		return false
	}
	return ext != ".go" || !goGeneratedRE.MatchString(filepath.Base(path))
}

// ReadIndexFile reads a regular source or manifest and lets callers distinguish
// files that no longer belong in the index from transient read failures.
func ReadIndexFile(name string) ([]byte, error) {
	f, err := fs.OpenRegularFile(name)
	if err != nil {
		// Some special nodes (such as Unix sockets) cannot be opened for reading.
		if info, statErr := os.Stat(name); statErr == nil && !info.Mode().IsRegular() {
			return nil, fs.ErrNotRegular
		}
		return nil, err
	}
	defer cleanup.Close(f)
	return io.ReadAll(f)
}
