package workspace

import (
	"context"
	"fmt"
	"nekocode/internal/fs"
	"nekocode/tools/authority"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

type Access string

const (
	AccessReadOnly  Access = "read-only"
	AccessReadWrite Access = "read-write"
)

type Root struct {
	Path   string `json:"path"`
	Access Access `json:"access"`
	// Canonical pins a remembered grant to its approved path. Unlike an
	// explicit configuration root, it must never follow a replacement link.
	Canonical bool `json:"-"`
	FileOnly  bool `json:"file_only,omitempty"`
}

// Manager owns workspace authority for one tool registry. Temporary roots are
// isolated by session and never shared across Bot instances.
type Manager struct {
	mu               sync.RWMutex
	private          PrivateFiles
	scratchAliases   map[string]string
	beforeGrant      func(string) error
	pendingBindings  map[RootApproval]bool
	primary          string
	configured       []Root
	sessions         map[string][]Root
	sessionID        string
	approvalRevision uint64
	sessionRevision  uint64
}

func New(primary string, extra []Root) *Manager {
	m := &Manager{sessions: make(map[string][]Root), sessionID: "default"}
	m.Configure(primary, extra)
	return m
}

func (m *Manager) Configure(primary string, extra []Root) {
	if strings.TrimSpace(primary) == "" {
		primary = defaultPrimary()
		extra = slices.Clone(extra)
		for _, path := range filepath.SplitList(os.Getenv("NEKOCODE_EXTRA_DIRS")) {
			if path != "" {
				extra = append(extra, Root{Path: path, Access: AccessReadWrite})
			}
		}
	}
	root, err := normalizeRoot(Root{Path: primary, Access: AccessReadWrite})
	if err != nil {
		m.mu.Lock()
		m.primary = ""
		m.configured = nil
		m.sessions = make(map[string][]Root)
		m.approvalRevision++
		m.pendingBindings = nil
		m.mu.Unlock()
		return
	}
	roots := []Root{root}
	for _, extraRoot := range extra {
		if !filepath.IsAbs(expandHome(extraRoot.Path)) {
			extraRoot.Path = filepath.Join(root.Path, extraRoot.Path)
		}
		roots = append(roots, extraRoot)
	}
	configured := normalizeRoots(roots)
	m.mu.Lock()
	if m.primary != root.Path || !slices.Equal(m.configured, configured) {
		m.approvalRevision++
		m.pendingBindings = nil
	}
	if m.primary != root.Path {
		m.sessions = make(map[string][]Root)
	}
	m.primary = root.Path
	m.configured = configured
	m.mu.Unlock()
}

// Primary is the execution root, independent of the sorted authority roots.
func (m *Manager) Primary() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.primary
}

// WorkingDirectory resolves an injected tool workspace before consulting
// process state. The fallback supports tools used without an executor.
func WorkingDirectory(ctx context.Context) (string, error) {
	if m, ok := FromContext(ctx); ok {
		if root := m.Primary(); root != "" {
			return root, nil
		}
		return "", fmt.Errorf("workspace has no primary directory")
	}
	return os.Getwd()
}

func (m *Manager) SetSession(id string) {
	m.mu.Lock()
	if m.sessionID != id {
		m.sessionRevision++
		m.approvalRevision++
		m.pendingBindings = nil
	}
	m.sessionID = id
	m.mu.Unlock()
}

func (m *Manager) DropSession(id string) {
	if id == "" {
		return
	}
	m.mu.Lock()
	delete(m.sessions, id)
	if m.sessionID == id {
		m.sessionID = ""
		m.sessionRevision++
		m.approvalRevision++
		m.pendingBindings = nil
	}
	m.mu.Unlock()
}

func (m *Manager) AddSessionRoot(path string, access Access) (Root, error) {
	root, err := normalizeRoot(Root{Path: m.anchor(path), Access: access})
	if err != nil {
		return Root{}, err
	}
	if err := m.private.Check(root.Path, access); err != nil {
		return Root{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessionID == "" {
		return Root{}, fmt.Errorf("workspace session is not active")
	}
	m.sessions[m.sessionID] = upsertRoot(m.sessions[m.sessionID], root)
	return root, nil
}

func (m *Manager) Snapshot() []Root {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snapshotLocked()
}

func (m *Manager) snapshotLocked() []Root {
	roots := append([]Root(nil), m.configured...)
	for _, r := range m.sessions[m.sessionID] {
		roots = upsertRoot(roots, r)
	}
	return roots
}

func (m *Manager) CheckRead(path string) (string, Root, bool, error) {
	return m.check(path, AccessReadOnly, false)
}

// CheckReadLexical checks an already configured root without resolving links
// or touching the filesystem. Callers must subsequently use a no-follow open.
func (m *Manager) CheckReadLexical(path string) (string, Root, bool, error) {
	abs, err := filepath.Abs(m.anchor(path))
	if err != nil {
		return "", Root{}, false, fmt.Errorf("path resolution failed: %w", err)
	}
	clean := filepath.Clean(abs)
	if mapped, hostRoot, ok := m.resolveScratchAlias(clean); ok {
		return mapped, Root{Path: hostRoot, Access: AccessReadOnly, Canonical: true}, true, nil
	}
	if err := m.private.Check(clean, AccessReadOnly); err != nil {
		return clean, Root{}, false, err
	}
	for _, root := range m.Snapshot() {
		if rootAllows(root, AccessReadOnly) && root.contains(clean) {
			return clean, root, true, nil
		}
	}
	return clean, Root{}, false, nil
}

func (m *Manager) CheckWrite(path string) (string, Root, bool, error) {
	return m.check(path, AccessReadWrite, false)
}

// CheckWriteDirectory requires a directory grant even when the target does not exist yet.
func (m *Manager) CheckWriteDirectory(path string) (string, Root, bool, error) {
	return m.check(path, AccessReadWrite, true)
}

func (m *Manager) check(path string, need Access, directory bool) (string, Root, bool, error) {
	if need == AccessReadOnly {
		if abs, err := filepath.Abs(m.anchor(path)); err == nil {
			if mapped, hostRoot, ok := m.resolveScratchAlias(filepath.Clean(abs)); ok {
				resolved, err := m.Resolve(mapped)
				if err != nil {
					return "", Root{}, false, err
				}
				if !insideRoot(resolved, hostRoot) {
					return resolved, Root{}, false, nil
				}
				return resolved, Root{Path: hostRoot, Access: AccessReadOnly, Canonical: true}, true, nil
			}
		}
	}
	resolved, err := m.Resolve(path)
	if err != nil {
		return "", Root{}, false, err
	}
	if err := m.private.Check(resolved, need); err != nil {
		return resolved, Root{}, false, err
	}
	if need == AccessReadWrite {
		if err := authority.CheckWritable(resolved); err != nil {
			return resolved, Root{}, false, err
		}
	}
	for _, root := range m.Snapshot() {
		if !rootAllows(root, need) || (directory && root.FileOnly) {
			continue
		}
		if root.contains(resolved) {
			if root.FileOnly {
				info, err := os.Lstat(resolved)
				if (err != nil && !os.IsNotExist(err)) || (err == nil && !info.Mode().IsRegular()) {
					continue
				}
			}
			return resolved, root, true, nil
		}
	}
	return resolved, Root{}, false, nil
}

// RegisterScratchReadAlias maps this actor's sandbox NEKOCODE_SCRATCH alias
// (e.g. /tmp/.nekocode-actor-...) to its real host directory for read-only
// file tools without adding it to project or delegated grants.
func (m *Manager) RegisterScratchReadAlias(alias, hostPath string) error {
	if m == nil || alias == "" || hostPath == "" {
		return nil
	}
	canonicalHost, err := fs.CanonicalPath(hostPath)
	if err != nil {
		return err
	}
	cleanAlias := filepath.Clean(alias)
	if !filepath.IsAbs(cleanAlias) {
		return fmt.Errorf("scratch alias must be absolute: %q", alias)
	}
	m.mu.Lock()
	if m.scratchAliases == nil {
		m.scratchAliases = make(map[string]string)
	}
	m.scratchAliases[cleanAlias] = canonicalHost
	m.mu.Unlock()
	return nil
}

func (m *Manager) resolveScratchAlias(path string) (mapped, hostRoot string, matched bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for alias, host := range m.scratchAliases {
		if insideRoot(path, alias) {
			if path == alias {
				return host, host, true
			}
			rel, err := filepath.Rel(alias, path)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			return filepath.Join(host, rel), host, true
		}
		// Executor rewrites validated alias paths to their canonical host path
		// before invoking read-only file tools, which re-validate readability.
		if insideRoot(path, host) {
			return path, host, true
		}
	}
	return "", "", false
}

// Resolve canonicalizes a tool target relative to this workspace, without granting access.
func (m *Manager) Resolve(path string) (string, error) {
	return Resolve(m.anchor(path))
}

func (m *Manager) anchor(path string) string {
	path = expandHome(path)
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(m.Primary(), path)
}

type managerContextKey struct{}

func WithManager(ctx context.Context, manager *Manager) context.Context {
	if manager == nil {
		return ctx
	}
	return context.WithValue(ctx, managerContextKey{}, manager)
}

func FromContext(ctx context.Context) (*Manager, bool) {
	manager, ok := ctx.Value(managerContextKey{}).(*Manager)
	return manager, ok && manager != nil
}

func Resolve(path string) (string, error) {
	resolved, err := fs.CanonicalPath(expandHome(path))
	if err != nil {
		return "", fmt.Errorf("path resolution failed: %w", err)
	}
	return resolved, nil
}

func CandidateGrant(path string, access Access) (Root, error) {
	resolved, err := Resolve(path)
	if err != nil {
		return Root{}, err
	}
	if info, err := os.Stat(resolved); err == nil && info.IsDir() {
		return Root{Path: resolved, Access: access}, nil
	}
	parent := filepath.Dir(resolved)
	// A grant on the temp root would also be mounted into later shell calls,
	// shadowing their private temp filesystem and nested workspaces.
	if fs.IsTempRoot(parent) {
		return Root{Path: resolved, Access: access, FileOnly: true}, nil
	}
	return Root{Path: parent, Access: access}, nil
}

func normalizeRoots(roots []Root) []Root {
	out := make([]Root, 0, len(roots))
	for _, r := range roots {
		root, err := normalizeRoot(r)
		if err != nil {
			continue
		}
		out = upsertRoot(out, root)
	}
	slices.SortFunc(out, func(a, b Root) int { return strings.Compare(a.Path, b.Path) })
	return out
}

func normalizeRoot(r Root) (Root, error) {
	p := r.Path
	if !r.FileOnly {
		p = strings.TrimSpace(p)
	}
	if strings.TrimSpace(p) == "" {
		return Root{}, fmt.Errorf("workspace path is required")
	}
	p = expandHome(p)
	abs, err := filepath.Abs(p)
	if err != nil {
		return Root{}, err
	}
	if r.FileOnly {
		real, err := Resolve(abs)
		if err != nil || real != filepath.Clean(abs) {
			return Root{}, fmt.Errorf("file grant target changed")
		}
	} else if r.Canonical {
		real, err := filepath.EvalSymlinks(abs)
		if err != nil || filepath.Clean(real) != filepath.Clean(abs) {
			return Root{}, fmt.Errorf("remembered workspace path changed")
		}
	} else if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	r.Path = filepath.Clean(abs)
	if r.Access != AccessReadOnly && r.Access != AccessReadWrite {
		r.Access = AccessReadOnly
	}
	return r, nil
}

// expandHome resolves a leading ~/ to the user's home directory so paths
// handed to Resolve and root normalization behave consistently.
func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, _ := os.UserHomeDir(); home != "" {
			p = filepath.Join(home, strings.TrimPrefix(p, "~/"))
		}
	}
	return p
}

func upsertRoot(roots []Root, root Root) []Root {
	for i, existing := range roots {
		if existing.Path != root.Path || existing.FileOnly != root.FileOnly {
			continue
		}
		if rootAllows(root, AccessReadWrite) || !rootAllows(existing, AccessReadWrite) {
			roots[i] = root
		}
		return roots
	}
	return append(roots, root)
}

func rootAllows(root Root, need Access) bool {
	if need == AccessReadOnly {
		return root.Access == AccessReadOnly || root.Access == AccessReadWrite
	}
	return root.Access == AccessReadWrite
}

func (r Root) contains(path string) bool {
	if r.FileOnly {
		return path == r.Path
	}
	return insideRoot(path, r.Path)
}

func insideRoot(path, root string) bool {
	prefix := strings.TrimSuffix(root, string(filepath.Separator)) + string(filepath.Separator)
	return path == root || strings.HasPrefix(path, prefix)
}

func defaultPrimary() string {
	if root := os.Getenv("NEKOCODE_WORKSPACE"); root != "" {
		return root
	}
	root, _ := os.Getwd()
	return root
}

// SessionRevision invalidates temporary grants even after switching away and back.
func (m *Manager) SessionRevision() uint64 {
	if m == nil {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessionRevision
}

// SessionID identifies the owning tool session for observational records only.
func (m *Manager) SessionID() string { m.mu.RLock(); defer m.mu.RUnlock(); return m.sessionID }
