package search

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"nekocode/internal/cleanup"
	"nekocode/tools/core"
	"nekocode/tools/toolutil"
)

type GlobTool struct {
	toolutil.SafeReadOnlyTool
}

func (t *GlobTool) Name() string { return "glob" }

func (t *GlobTool) Description() string {
	return "Find file and directory paths matching a pattern relative to path, including dotfiles. Supports ** for recursive directory search (e.g. \"src/**/*.go\"). Returns newline-separated absolute paths."
}

func (t *GlobTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "pattern", Type: "string", Required: true, Description: "Glob pattern, e.g. \"*.go\" or \"src/**/*.md\". ** matches zero or more directories."},
		{Name: "path", Type: "string", Required: false, Description: "Base directory for the search (default: current working directory)"},
	}
}

func (t *GlobTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	pattern, err := toolutil.RequireStringArg(args, "pattern")
	if err != nil {
		return core.ToolOutput{}, err
	}

	if _, supplied := args["path"]; supplied {
		if _, err := toolutil.StringArg(args, "path"); err != nil {
			return core.ToolOutput{}, err
		}
	}
	basePath := toolutil.OptStringArg(args, "path", ".")
	safeBasePath, err := toolutil.ValidatePathReadableContext(ctx, basePath)
	if err != nil {
		return core.ToolOutput{}, err
	}

	if filepath.IsAbs(pattern) || filepath.VolumeName(pattern) != "" {
		return core.ToolOutput{}, fmt.Errorf("glob pattern must be relative to path")
	}
	pattern = filepath.ToSlash(pattern)
	directoriesOnly := strings.HasSuffix(pattern, "/") || strings.HasSuffix(pattern, "/.")
	for _, segment := range strings.Split(pattern, "/") {
		if segment == ".." {
			return core.ToolOutput{}, fmt.Errorf("glob pattern must not contain parent traversal")
		}
		if _, err := path.Match(segment, ""); err != nil {
			return core.ToolOutput{}, fmt.Errorf("glob failed: %w", err)
		}
	}
	pattern = path.Clean(pattern)
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}
	// Root's filesystem rejects escaping symlinks while opening directories,
	// including replacements during traversal, before their names can be read.
	// The trailing separator requires a directory even when the path names a FIFO.
	root, err := os.OpenRoot(safeBasePath + string(filepath.Separator))
	if err != nil {
		return core.ToolOutput{}, fmt.Errorf("glob failed: %w", err)
	}
	defer cleanup.Close(root)
	filesystem := globDirectoryFS{FS: root.FS(), root: root}
	var matches []string
	parts := strings.Split(pattern, "/")
	if slices.Contains(parts, "**") {
		matches, err = globRecursive(ctx, filesystem, parts)
	} else {
		matches, err = globNonRecursive(ctx, filesystem, pattern)
	}
	if err != nil {
		return core.ToolOutput{}, fmt.Errorf("glob failed: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}

	var sb strings.Builder
	for _, m := range matches {
		if directoriesOnly {
			if err := ctx.Err(); err != nil {
				return core.ToolOutput{}, err
			}
			info, err := fs.Stat(root.FS(), m)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				continue
			}
			if err != nil {
				return core.ToolOutput{}, fmt.Errorf("glob search incomplete at %s: %w", m, err)
			}
			if !info.IsDir() {
				continue
			}
		}
		sb.WriteString(filepath.Join(safeBasePath, filepath.FromSlash(m)))
		sb.WriteByte('\n')
	}
	if sb.Len() == 0 {
		return core.ToolOutput{Text: "No matching files found"}, nil
	}
	return core.ToolOutput{Text: sb.String()}, nil
}

// Keep metadata lookups and directory reads rooted. Directory components
// must be opened as directories: opening a FIFO for reading can block.
type globDirectoryFS struct {
	fs.FS
	root *os.Root
}

func (f globDirectoryFS) Stat(name string) (fs.FileInfo, error) {
	return fs.Stat(f.FS, name)
}

func (f globDirectoryFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == "." {
		return fs.ReadDir(f.FS, ".")
	}
	localPath, err := filepath.Localize(name)
	if err != nil {
		return nil, err
	}
	dir, err := f.root.OpenRoot(localPath + string(filepath.Separator) + ".")
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(dir)
	return fs.ReadDir(dir.FS(), ".")
}

// fs.Glob deliberately ignores I/O errors. Capture them at its FS boundary so
// a permission failure cannot be presented to the model as an empty search.
func globNonRecursive(ctx context.Context, filesystem fs.FS, pattern string) ([]string, error) {
	checked := &checkedGlobFS{FS: filesystem, ctx: ctx}
	matches, err := fs.Glob(checked, pattern)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if checked.err != nil {
		return nil, checked.err
	}
	return matches, err
}

type checkedGlobFS struct {
	fs.FS
	ctx context.Context
	err error
}

func (f *checkedGlobFS) record(name string, err error) {
	// Absent paths and attempts to descend into a file are ordinary non-matches.
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) && f.err == nil {
		f.err = fmt.Errorf("glob search incomplete at %s: %w", name, err)
	}
}

func (f *checkedGlobFS) Stat(name string) (fs.FileInfo, error) {
	if err := f.ctx.Err(); err != nil {
		return nil, err
	}
	info, err := fs.Stat(f.FS, name)
	f.record(name, err)
	return info, err
}

func (f *checkedGlobFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := f.ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(f.FS, name)
	f.record(name, err)
	return entries, err
}

func globRecursive(ctx context.Context, filesystem fs.FS, pattern []string) ([]string, error) {
	// Resolve the part preceding ** with the same rooted FS as ordinary
	// globs. WalkDir follows a link at its starting directory but never
	// follows links encountered during recursive descent.
	roots := []string{"."}
	if i := slices.Index(pattern, "**"); i > 0 {
		var err error
		roots, err = globNonRecursive(ctx, filesystem, strings.Join(pattern[:i], "/"))
		if err != nil {
			return nil, err
		}
	}
	matcher := newGlobMatcher(pattern)
	var matches []string
	for _, root := range roots {
		err := fs.WalkDir(filesystem, root, func(name string, entry fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				if name == root && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)) {
					return nil
				}
				return fmt.Errorf("glob search incomplete at %s: %w", name, err)
			}
			if name == root && !entry.IsDir() {
				return nil // A file in the prefix cannot be traversed by /**.
			}
			if name != "." && matcher.match(name, entry.IsDir()) {
				matches = append(matches, name)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return matches, nil
}

// globMatcher avoids per-entry slices and splits during recursive directory walks.
type globMatcher struct {
	pattern []string
	// Fast path for "**/<leaf>" or "<literal-prefix>/**/<leaf>" where <leaf> != "**".
	fastLeaf     string
	fastPrefix   string // empty for "**/<leaf>", or "<literal-prefix>/"
	fastLiteral  bool   // true when fastLeaf has no glob metacharacters
	fastSuffix   string // non-empty when fastLeaf is "*.<ext>" with literal suffix
	dpCur, dpNxt []bool
	segs         []string
}

func newGlobMatcher(pattern []string) *globMatcher {
	m := &globMatcher{pattern: pattern}
	if len(pattern) >= 2 && pattern[len(pattern)-2] == "**" && pattern[len(pattern)-1] != "**" {
		// Ensure there is no earlier "**" and every prefix segment is literal (no wildcards).
		prefixOK := true
		for _, seg := range pattern[:len(pattern)-2] {
			if seg == "**" || strings.ContainsAny(seg, "*?[\\") {
				prefixOK = false
				break
			}
		}
		if prefixOK {
			leaf := pattern[len(pattern)-1]
			m.fastLeaf = leaf
			if len(pattern) > 2 {
				m.fastPrefix = strings.Join(pattern[:len(pattern)-2], "/") + "/"
			}
			if !strings.ContainsAny(leaf, "*?[\\") {
				m.fastLiteral = true
			} else if strings.HasPrefix(leaf, "*") && !strings.ContainsAny(leaf[1:], "*?[\\") {
				m.fastSuffix = leaf[1:]
			}
		}
	}
	return m
}

func (m *globMatcher) match(name string, isDir bool) bool {
	if m.fastLeaf != "" {
		if m.fastPrefix != "" && !strings.HasPrefix(name, m.fastPrefix) {
			return false
		}
		base := name
		if slash := strings.LastIndexByte(name, '/'); slash >= 0 {
			base = name[slash+1:]
		}
		if m.fastLiteral {
			return base == m.fastLeaf
		}
		if m.fastSuffix != "" {
			return strings.HasSuffix(base, m.fastSuffix)
		}
		ok, _ := path.Match(m.fastLeaf, base)
		return ok
	}
	return m.matchDP(name, isDir)
}

func (m *globMatcher) matchDP(name string, isDir bool) bool {
	m.segs = m.segs[:0]
	start := 0
	for i := 0; i < len(name); i++ {
		if name[i] == '/' {
			m.segs = append(m.segs, name[start:i])
			start = i + 1
		}
	}
	m.segs = append(m.segs, name[start:])
	n := len(m.segs)
	if cap(m.dpCur) < n+1 {
		m.dpCur = make([]bool, n+1)
		m.dpNxt = make([]bool, n+1)
	}
	matched := m.dpCur[:n+1]
	next := m.dpNxt[:n+1]
	clear(matched)
	matched[0] = true
	for i, segment := range m.pattern {
		clear(next)
		if segment == "**" {
			next[0] = matched[0]
			for j := 1; j <= n; j++ {
				next[j] = matched[j] || next[j-1]
			}
			// A trailing /** may match its prefix itself only if it is a directory.
			if i == len(m.pattern)-1 && !isDir {
				next[n] = next[n-1]
			}
		} else {
			for j := 1; j <= n; j++ {
				if matched[j-1] {
					ok, _ := path.Match(segment, m.segs[j-1])
					next[j] = ok
				}
			}
		}
		matched, next = next, matched
	}
	m.dpCur, m.dpNxt = matched, next
	return matched[n]
}

// matchGlobParts matches whole path components; ** consumes zero or more levels.
func matchGlobParts(name string, pattern []string, isDir bool) bool {
	return newGlobMatcher(pattern).match(name, isDir)
}

func (*GlobTool) ComposePositional() []string { return []string{"pattern", "path"} }
