package workspace

import (
	"fmt"
	"os"
	"path/filepath"
)

// RootApproval binds an exact root to its manager configuration and session.
// Its fields are private so a UI reply cannot replace the approved authority.
type RootApproval struct {
	manager  *Manager
	root     Root
	session  string
	revision uint64
}

func (a RootApproval) Root() Root { return a.root }

// AllowOutputFile makes one generated regular file readable in the current
// session. The output directory can use a platform alias such as /var on macOS.
func (m *Manager) AllowOutputFile(path string) error {
	path = m.anchor(path)
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return err
	}
	return m.AllowOutputFiles([]string{filepath.Join(dir, filepath.Base(path))})
}

// AllowOutputFiles grants canonical file paths together for a single session.
func (m *Manager) AllowOutputFiles(paths []string) error {
	approvals := make([]RootApproval, 0, len(paths))
	for _, path := range paths {
		grant, err := m.PrepareGrant(Root{Path: path, Access: AccessReadOnly, FileOnly: true})
		if err != nil {
			return err
		}
		approvals = append(approvals, grant)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, grant := range approvals {
		if err := m.validateApprovalLocked(grant); err != nil {
			return err
		}
		if _, err := os.Lstat(grant.root.Path); err != nil {
			return err
		}
	}
	for _, grant := range approvals {
		if m.private.Output != "" && insideRoot(grant.root.Path, m.private.Output) {
			continue // Already covered by this task's own output directory.
		}
		m.sessions[m.sessionID] = upsertRoot(m.sessions[m.sessionID], grant.root)
	}
	return nil
}

// ApprovalRevision changes when configuration or session identity changes,
// including a switch away and back, but not for parallel additive grants.
func (m *Manager) ApprovalRevision() uint64 {
	if m == nil {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.approvalRevision
}

func (m *Manager) PrepareRootApproval(path string, access Access) (RootApproval, error) {
	return m.PrepareGrant(Root{Path: path, Access: access})
}

func (m *Manager) PrepareGrant(grant Root) (RootApproval, error) {
	m.mu.RLock()
	primary, session, revision := m.primary, m.sessionID, m.approvalRevision
	m.mu.RUnlock()
	if session == "" {
		return RootApproval{}, fmt.Errorf("workspace session is not active")
	}
	path := expandHome(grant.Path)
	if !filepath.IsAbs(path) {
		path = filepath.Join(primary, path)
	}
	resolved, err := Resolve(path)
	if err != nil {
		return RootApproval{}, err
	}
	if err := m.private.Check(resolved, grant.Access); err != nil {
		return RootApproval{}, err
	}
	if grant.FileOnly && filepath.Clean(path) != resolved {
		return RootApproval{}, fmt.Errorf("file approval target changed")
	}
	grant.Path = resolved
	root, err := normalizeRoot(grant)
	if err != nil {
		return RootApproval{}, err
	}
	if m.ApprovalRevision() != revision {
		return RootApproval{}, fmt.Errorf("workspace approval context changed; do not retry automatically")
	}
	return RootApproval{manager: m, root: root, session: session, revision: revision}, nil
}

// BindingPending reports whether this exact approval was saved for the project but
// its task checkpoint failed. The caller must recheck the durable grant before retrying.
func (m *Manager) BindingPending(approval RootApproval) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.pendingBindings[approval]
}

// CommitRootApproval validates context and path before persisting or adding
// authority. The callback must not call Manager methods. Failed persistence
// leaves session authority unchanged; no rollback window exposes the root.
func (m *Manager) CommitRootApproval(approval RootApproval, persist func(Root) error) (Root, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.validateApprovalLocked(approval); err != nil {
		return Root{}, err
	}
	if persist != nil {
		if err := persist(approval.root); err != nil {
			return Root{}, err
		}
	}
	if err := m.bindApprovalLocked(approval, persist != nil); err != nil {
		return Root{}, err
	}
	return approval.root, nil
}

// RetryRootBinding completes a previously saved project approval. If it was
// revoked, callers can request a fresh approval without publishing stale access.
func (m *Manager) RetryRootBinding(approval RootApproval, saved func(Root) (bool, error)) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.pendingBindings[approval] {
		return false, nil
	}
	if err := m.validateApprovalLocked(approval); err != nil {
		return false, err
	}
	ok, err := saved(approval.root)
	if err != nil {
		return false, err
	}
	if !ok {
		delete(m.pendingBindings, approval)
		return false, nil
	}
	return true, m.bindApprovalLocked(approval, true)
}

func (m *Manager) bindApprovalLocked(approval RootApproval, permanent bool) error {
	if m.beforeGrant != nil {
		next := upsertRoot(m.snapshotLocked(), approval.root)
		if err := m.beforeGrant(configurationHash(m.primary, next)); err != nil {
			if permanent {
				if m.pendingBindings == nil {
					m.pendingBindings = make(map[RootApproval]bool)
				}
				m.pendingBindings[approval] = true
				return fmt.Errorf("project workspace approval was saved, but the task checkpoint failed; retry this request after the checkpoint is writable: %w", err)
			}
			return err
		}
	}
	delete(m.pendingBindings, approval)
	if permanent {
		root := approval.root
		root.Canonical = true
		m.configured = upsertRoot(m.configured, root)
	} else {
		m.sessions[m.sessionID] = upsertRoot(m.sessions[m.sessionID], approval.root)
	}
	return nil
}

func (m *Manager) validateApprovalLocked(approval RootApproval) error {
	if approval.manager != m || approval.session == "" || approval.session != m.sessionID || approval.revision != m.approvalRevision {
		return fmt.Errorf("workspace approval context changed; do not retry automatically")
	}
	resolved, err := Resolve(approval.root.Path)
	if err != nil {
		return err
	}
	if approval.root.FileOnly {
		info, statErr := os.Lstat(resolved)
		if statErr != nil && !os.IsNotExist(statErr) || statErr == nil && !info.Mode().IsRegular() {
			return fmt.Errorf("approved file type changed")
		}
	}
	if resolved != approval.root.Path {
		return fmt.Errorf("workspace approval target changed; do not retry automatically")
	}
	return nil
}
