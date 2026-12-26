package indexer

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
)

const (
	indexMaxFiles = 5000
	indexMaxDepth = 10
	// racyStatWindow smudges mtime/size for recently modified files so coarse
	// filesystem timestamps cannot hide same-size edits made within the same
	// clock tick (even if an unrelated file later updates the index).
	racyStatWindow = 2 * time.Second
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
	content, _, _, err := ReadIndexFileWithStat(name)
	return content, err
}

// ReadIndexFileWithStat opens name once, reads its bytes, and fstats the open
// file descriptor after reading so mtime/size come from the same inode and
// reflect any concurrent overwrite during the read. Files modified within
// racyStatWindow (or whose size changed during the read) return mtimeNS=0, size=0
// so startup scans always verify them by content hash.
func ReadIndexFileWithStat(name string) (content []byte, mtimeNS, size int64, err error) {
	f, err := fs.OpenRegularFile(name)
	if err != nil {
		// Some special nodes (such as Unix sockets) cannot be opened for reading.
		if info, statErr := os.Stat(name); statErr == nil && !info.Mode().IsRegular() {
			return nil, 0, 0, fs.ErrNotRegular
		}
		return nil, 0, 0, err
	}
	defer cleanup.Close(f)
	content, err = io.ReadAll(f)
	if err != nil {
		return nil, 0, 0, err
	}
	info, statErr := f.Stat()
	if statErr == nil && info.Mode().IsRegular() && int64(len(content)) == info.Size() {
		mt := info.ModTime().UnixNano()
		if mt > 0 && time.Now().UnixNano()-mt >= int64(racyStatWindow) {
			mtimeNS = mt
			size = info.Size()
		}
	}
	return content, mtimeNS, size, nil
}
