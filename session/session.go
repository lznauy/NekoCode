package session

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer cleanup.Close(root)
	_, err = replaceRootFile(root, filepath.Base(path), data, perm)
	return err
}

// A directory sync can fail after the rename committed; retain that outcome
// so the owner can retry without treating its own manifest as another writer.
func replaceRootFile(root *os.Root, name string, data []byte, perm os.FileMode) (bool, error) {
	temp := ".session-" + rand.Text() + ".tmp"
	tmp, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return false, err
	}
	defer func(path string) { _ = root.Remove(path) }(temp)
	if err := writeAndSync(tmp, data, perm); err != nil {
		return false, err
	}
	if err := root.Rename(temp, name); err != nil {
		return false, err
	}
	return true, syncRootDir(root)
}

func writeAndSync(file *os.File, data []byte, perm os.FileMode) error {
	err := file.Chmod(perm)
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}

func syncRootDir(root *os.Root) error {
	folder, err := root.Open(".")
	if err != nil {
		return err
	}
	return fs.SyncAndCloseDirectory(folder)
}

// Manager owns only the current session identity and persistence lifecycle.
// Cross-module state capture and restore belongs to the bot assembly layer.
type Manager struct {
	mu        sync.Mutex
	persistMu persistenceLock
	cwd       string
	sess      *Snapshot
}

// A fork may wait behind a save or backup which itself is waiting on a
// different process. Allow the fork to leave that queue on cancellation.
type persistenceLock struct {
	once sync.Once
	held chan struct{}
}

func (l *persistenceLock) lockContext(ctx context.Context) error {
	l.once.Do(func() { l.held = make(chan struct{}, 1) })
	select {
	case l.held <- struct{}{}:
		if err := ctx.Err(); err != nil {
			l.Unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (l *persistenceLock) Lock()   { _ = l.lockContext(context.Background()) }
func (l *persistenceLock) Unlock() { <-l.held }

// DefaultExportPath is the default context-export destination under ~/.nekocode/exports.
// Applications can override it before exporting. An unavailable home leaves
// it empty until an export can resolve a valid home.
var DefaultExportPath, _ = userExportPath()

func userExportPath() (string, error) {
	home, err := fs.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve session export directory: %w", err)
	}
	return filepath.Join(home, ".nekocode", "exports", "nekocode-context.json"), nil
}

func resolveExportPath(path string) (string, error) {
	if path != "" {
		return path, nil
	}
	if DefaultExportPath != "" {
		return DefaultExportPath, nil
	}
	return userExportPath()
}

// New creates a manager with a fresh current session.
func New(cwd string) *Manager {
	return &Manager{cwd: cwd, sess: newSnapshot(cwd)}
}

// Current returns a detached snapshot. Changes become visible only through
// Save or Activate, never by mutating state after the manager lock is released.
func (m *Manager) Current() *Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sess.Clone()
}

func (m *Manager) CurrentID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sess == nil {
		return ""
	}
	return m.sess.ID
}

// CurrentInteractionMode reads only the selected snapshot's mode. An empty
// value lets the host use its default, including for a fresh draft.
func (m *Manager) CurrentInteractionMode() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sess == nil {
		return ""
	}
	return m.sess.InteractionMode
}

func (m *Manager) set(sess *Snapshot) {
	m.mu.Lock()
	m.sess = sess.Clone()
	m.mu.Unlock()
}

// StartNew replaces the current session identity.
func (m *Manager) StartNew() *Snapshot {
	sess := newSnapshot(m.cwd)
	m.set(sess)
	return sess
}

// ClearCurrent drops the current session identity.
func (m *Manager) ClearCurrent() {
	m.set(nil)
}

// IsDraft reports whether this session needs in-memory restoration because it
// has neither persisted conversation history nor a session goal.
func (s *Snapshot) IsDraft() bool {
	return s.Goal == nil && len(s.Transcript) == 0 && len(s.Messages) == 0 && s.TranscriptSeq == 0 && s.TranscriptBase == 0
}

// Save persists the current session or removes its disposable draft.
func (m *Manager) Save(sess *Snapshot) error {
	return m.save(sess, false)
}

// SavePreservingDraft keeps an empty conversation's active identity in memory
// without creating a saved-history entry. UI preferences and pending attachments
// belong to that draft until the user explicitly starts another session.
func (m *Manager) SavePreservingDraft(sess *Snapshot) error {
	return m.save(sess, true)
}

func (m *Manager) save(sess *Snapshot, keepDraft bool) error {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	if sess == nil {
		return fmt.Errorf("session: cannot save nil snapshot")
	}
	if sess.IsDraft() {
		if err := sess.discardDraft(); err != nil {
			return err
		}
		if keepDraft {
			m.set(sess)
		} else {
			m.clearCurrentIfID(sess.ID)
		}
		return nil
	}
	base := sess.revision
	err := sess.save()
	if err != nil && base == sess.revision {
		return err
	}
	if sess.TranscriptLazy {
		saved := *sess
		saved.Transcript = nil
		saved.TranscriptBase = saved.TranscriptSeq
		sess = &saved
	}
	m.set(sess)
	return err
}

func (s *Snapshot) discardDraft() error {
	unlock, err := lockSession(s.ID)
	if err != nil {
		return err
	}
	defer unlock()
	d := filepath.Join(dir(), s.ID)
	if _, _, err := s.readBase(filepath.Join(d, "session.json")); err != nil {
		return err
	}
	// A goal-only session may have a journal append awaiting its first
	// manifest commit. A detached empty draft cannot discard that turn.
	info, err := os.Stat(filepath.Join(d, transcriptFileName))
	if err == nil && info.Size() > 0 {
		return fmt.Errorf("%w: session has pending history", ErrSessionConflict)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// An unsaved draft has no manifest to discard. Its directory can already
	// contain recorded commands, background receipts and delegated sessions.
	if s.revision == "" {
		return nil
	}
	sessions, err := os.OpenRoot(dir())
	if err != nil {
		return err
	}
	defer cleanup.Close(sessions)
	info, err = sessions.Lstat(s.ID)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid session directory: %s", s.ID)
	}
	root, err := sessions.OpenRoot(s.ID)
	if err != nil {
		return err
	}
	// The manifest stays authoritative if removal stops after the fence.
	// Once both are gone, the next save can commit the same draft identity.
	for _, name := range []string{commitHeaderName, "session.json"} {
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.Join(err, root.Close())
		}
	}
	s.revision = ""
	// These are disposable once the conversation has been removed. The
	// recording and worker directories have their own retention lifecycle.
	for _, name := range []string{messagesPath("", 0), messagesPath("", 1), "list-meta.json", transcriptFileName, "transcript.idx"} {
		_ = root.Remove(name)
	}
	_ = root.Close()
	_ = sessions.Remove(s.ID) // succeeds only if no other component owns files here
	return nil
}

func (m *Manager) clearCurrentIfID(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sess != nil && m.sess.ID == id {
		m.sess = nil
	}
}

// Load validates and reads a persisted session without changing the current
// session identity. Callers can finish fail-closed cleanup before activation.
func (m *Manager) Load(id string) (*Snapshot, error) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	sess, err := load(id)
	if err != nil {
		return nil, fmt.Errorf("session: load: %w", err)
	}
	return sess, nil
}

// LoadLazy restores active context and history metadata without retaining old
// transcript bodies. Load reads the full transcript.
func (m *Manager) LoadLazy(id string) (*Snapshot, error) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	if err := fs.ValidateSessionID(id); err != nil {
		return nil, err
	}
	unlock, err := lockSession(id)
	if err != nil {
		return nil, &protocol.SessionError{Code: protocol.SessionUnavailable, Cause: err}
	}
	defer unlock()
	root := dir()
	snapshot, err := loadModeAt(root, id, true)
	if err == nil {
		return snapshot, nil
	}
	var classified *protocol.SessionError
	if errors.As(err, &classified) {
		return nil, err
	}
	return nil, &protocol.SessionError{Code: restoreFailureCode(root, id, err), Cause: err}
}

// Only a missing session directory beneath an accessible store permits replacing a binding.
func restoreFailureCode(root, id string, err error) protocol.SessionErrorCode {
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		return protocol.SessionCorrupt
	}
	if !errors.Is(err, os.ErrNotExist) {
		return protocol.SessionUnavailable
	}
	_, err = os.Lstat(filepath.Join(root, id))
	if err == nil {
		return protocol.SessionCorrupt
	} // A required file is missing inside the session.
	if errors.Is(err, os.ErrNotExist) {
		if info, err := os.Stat(root); err == nil && info.IsDir() {
			return protocol.SessionNotFound
		}
	}
	return protocol.SessionUnavailable
}

// Activate replaces the current session with a previously loaded snapshot.
func (m *Manager) Activate(sess *Snapshot) error {
	if sess == nil || sess.ID == "" {
		return fmt.Errorf("session: cannot activate an empty snapshot")
	}
	if err := fs.ValidateSessionID(sess.ID); err != nil {
		return err
	}
	m.set(sess)
	return nil
}

func (m *Manager) List() []Meta {
	return list()
}

// Exists checks for the main session manifest without parsing it.
func (m *Manager) Exists(id string) (bool, error) {
	if err := fs.ValidateSessionID(id); err != nil {
		return false, err
	}
	_, err := os.Stat(filepath.Join(dir(), id, "session.json"))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// HasDurableState recognizes a saved manifest or the commit header that
// lets the last writer recover it. Discarding an empty draft removes both.
func (m *Manager) HasDurableState(id string) (bool, error) {
	if exists, err := m.Exists(id); exists || err != nil {
		return exists, err
	}
	return hasSessionCommitHeader(id)
}

func hasSessionCommitHeader(id string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dir(), id, commitHeaderName))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (m *Manager) Delete(id string) error {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	return deleteSnapshot(id)
}

func ExportMessages(msgs []types.Message, path string) (string, error) {
	path, err := resolveExportPath(path)
	if err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(msgs, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal context: %w", err)
	}
	if err := writeAtomic(path, data, 0600); err != nil {
		return "", fmt.Errorf("write file: %w", err)
	}
	return path, nil
}

// CurrentGoal returns an independent copy without cloning conversation history.
func (m *Manager) CurrentGoal() *Goal {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sess == nil || m.sess.Goal == nil {
		return nil
	}
	return m.sess.Goal.clone()
}
