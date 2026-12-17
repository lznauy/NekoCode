package workspace

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"nekocode/internal/fs"
)

// PrivateFiles is the host-owned state hidden from a shared task. Only its
// own output directory is readable. The same scope is passed to the shell.
type PrivateFiles struct {
	Directories []string
	Output      string
}

func (p PrivateFiles) Check(path string, access Access) error {
	if p.Output != "" && insideRoot(path, p.Output) && access == AccessReadOnly {
		return nil
	}
	for _, dir := range p.Directories {
		if insideRoot(path, dir) || insideRoot(dir, path) {
			return fmt.Errorf("delegated access overlaps private session storage; choose a project path outside that storage")
		}
	}
	return nil
}

// CheckPrivateRead also applies to tools that normally read system dependencies
// outside project grants, such as a language server's definition snippets.
func CheckPrivateRead(ctx context.Context, path string) error {
	m, ok := FromContext(ctx)
	if !ok || len(m.private.Directories) == 0 {
		return nil
	}
	resolved, err := m.Resolve(path)
	if err != nil {
		return err
	}
	return m.private.Check(resolved, AccessReadOnly)
}

func (m *Manager) PrivateFiles() PrivateFiles {
	return PrivateFiles{slices.Clone(m.private.Directories), m.private.Output}
}

// BindAdditionalGrants installs a pre-dispatch checkpoint for new task grants.
// Hash the effective post-approval workspace while grants are serialized.
func (m *Manager) BindAdditionalGrants(bind func(string) error) {
	m.mu.Lock()
	m.beforeGrant = bind
	m.mu.Unlock()
}

// Delegate shares the project's effective grants, never the parent's implicit
// host-data grants. Copy the validated roots verbatim to avoid re-resolving a
// stale grant into new authority. Task-local grants cannot modify the parent.
func (m *Manager) Delegate(session, output string, directories ...string) (*Manager, error) {
	var private PrivateFiles
	for _, dir := range directories {
		path, err := fs.CanonicalPath(dir)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(private.Directories, func(parent string) bool { return insideRoot(path, parent) }) {
			private.Directories = append(private.Directories, path)
		}
	}
	parent, err := fs.CanonicalPath(filepath.Dir(filepath.Dir(output)))
	if err != nil {
		return nil, err
	}
	private.Output, err = fs.CanonicalPath(output)
	if err != nil || private.Output != filepath.Join(parent, "subagents", session) || !slices.ContainsFunc(private.Directories, func(dir string) bool { return insideRoot(private.Output, dir) }) {
		return nil, fmt.Errorf("invalid delegated output directory")
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	child := &Manager{primary: m.primary, sessionID: session, private: private, sessions: make(map[string][]Root)}
	for _, root := range m.snapshotLocked() {
		if !slices.ContainsFunc(private.Directories, func(dir string) bool { return insideRoot(root.Path, dir) }) {
			child.configured = append(child.configured, root)
		}
	}
	if slices.ContainsFunc(private.Directories, func(dir string) bool { return insideRoot(child.primary, dir) }) {
		return nil, fmt.Errorf("delegated working directory is inside private session storage")
	}
	child.configured = append(child.configured, Root{Path: private.Output, Access: AccessReadOnly, Canonical: true})
	return child, nil
}
