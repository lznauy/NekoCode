package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"nekocode/util/filelock"
	"nekocode/util/fs"
)

type pendingRewind struct {
	result   Result
	stageDir string
}

func (m *Manager) rewindStages(session string) ([]string, error) {
	dir := filepath.Join(m.root, session)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("checkpoint: list rewind staging directories: %w", err)
	}
	var stages []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), ".rewind-") {
			stages = append(stages, filepath.Join(dir, entry.Name()))
		}
	}
	return stages, nil
}

// RecoveryPaths returns the workspace targets of interrupted rewinds. Callers
// holding the session writer can reserve them before opening the journal.
func (m *Manager) RecoveryPaths(session string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.recoveryPathsLocked(session)
}

func (m *Manager) recoveryPathsLocked(session string) ([]string, error) {
	if !validID(session) {
		return nil, fmt.Errorf("checkpoint: invalid session %q", session)
	}
	stages, err := m.rewindStages(session)
	if err != nil || len(stages) == 0 {
		return nil, err
	}
	paths := []string{}
	for _, stage := range stages {
		journal, err := m.readRewindJournal(stage)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err = validateRewindJournal(journal, session); err != nil {
			return nil, err
		}
		if journal.Phase == "staged" {
			for _, file := range journal.Files {
				paths = append(paths, file.Path)
			}
		}
		if journal.Phase == "prepared" || journal.Phase == "staged" {
			for parent := range journal.CreatedParents {
				paths = append(paths, parent)
			}
		}
	}
	for i, path := range paths {
		paths[i], err = recoveryLockPath(path)
		if err != nil {
			return nil, err
		}
	}
	return paths, nil
}

// If another writer replaced a path component, the original leaf may no
// longer have a resolvable lock name. Reserve the blocking file itself (or
// the directory containing a dangling link) so it stays put during recovery.
func recoveryLockPath(path string) (string, error) {
	_, resolveErr := fs.CanonicalPath(path)
	if resolveErr == nil {
		return path, nil
	}
	for p := path; p != filepath.Dir(p); p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Stat(p)
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
				return filepath.Dir(p), nil
			}
			if err == nil && p != path && !target.IsDir() {
				return filepath.Dir(p), nil
			}
		} else if p != path && !info.IsDir() {
			return p, nil
		}
		break
	}
	return "", resolveErr
}

// Recovery may restore different files than the requested rewind. Release its
// reservation before obtaining the one for the new plan.
func (m *Manager) recoverBeforeRewind(session string, reserve func([]string) (func(), error)) error {
	if reserve != nil {
		paths, err := m.recoveryPathsLocked(session)
		if err != nil || paths == nil {
			return err
		}
		release, err := reserve(paths)
		if err != nil {
			return err
		}
		defer release()
	}
	return m.ensureRecovered(session)
}

// A different window may have edited a file since the interrupted rewind.
// Only undo writes that still match the state this rewind would have applied.
// The oldest staged turn touching each path defines that state.
func (m *Manager) appliedRewindFiles(stageDir string, journal rewindJournal) ([]rewindRollback, error) {
	expected := make(map[string]entry)
	for _, turn := range journal.Turns {
		mf, err := m.readManifest(filepath.Join(stageDir, turn))
		if errors.Is(err, os.ErrNotExist) {
			mf, err = m.readManifest(m.turnDir(journal.Session, turn))
		}
		if err != nil {
			return nil, err
		}
		if err := validateManifest(mf, journal.Session, turn); err != nil {
			return nil, err
		}
		for _, item := range mf.Entries {
			if first, ok := expected[item.Path]; ok {
				// The first snapshot supplies the rewound contents. The last
				// edit identifies the directory where the rewind took place.
				first.Parent = item.Parent
				first.Ancestor = item.Ancestor
				first.ParentObject = item.ParentObject
				first.BeforeParentObject = item.BeforeParentObject
				item = first
			}
			expected[item.Path] = item
		}
	}
	var files []rewindRollback
	for _, item := range journal.Files {
		target, ok := expected[item.Path]
		if !ok {
			return nil, fmt.Errorf("checkpoint: no staged anchor for %s", item.Path)
		}
		lockedPath, err := recoveryLockPath(item.Path)
		if err != nil {
			return nil, err
		}
		if lockedPath != item.Path {
			continue
		}
		dir := filepath.Dir(item.Path)
		restoredObject := journal.CreatedParents[dir]
		if restoredObject != "" {
			target.Ancestor = journal.parentBase(dir)
		}
		same, err := target.sameParent(restoredObject)
		if err != nil {
			return nil, err
		}
		if !same {
			continue
		}
		info, err := os.Lstat(item.Path)
		if errors.Is(err, os.ErrNotExist) {
			if target.Before == "absent" {
				files = append(files, item)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || target.Before != "file" || uint32(info.Mode().Perm()) != target.Mode {
			continue
		}
		file, err := fs.OpenRegularFile(item.Path)
		if err != nil {
			return nil, err
		}
		digest := sha256.New()
		_, err = io.Copy(digest, file)
		file.Close()
		if err != nil {
			return nil, err
		}
		if hex.EncodeToString(digest.Sum(nil)) == target.Digest {
			files = append(files, item)
		}
	}
	return files, nil
}

func (m *Manager) ensureRecovered(session string) error {
	if !validID(session) {
		return fmt.Errorf("checkpoint: invalid session %q", session)
	}
	matches, err := m.rewindStages(session)
	if err != nil {
		return err
	}
	pending := make(map[string]pendingRewind, len(matches))
	for _, stageDir := range matches {
		journal, readErr := m.readRewindJournal(stageDir)
		if readErr != nil {
			if errors.Is(readErr, os.ErrNotExist) {
				if err := os.RemoveAll(stageDir); err != nil {
					return fmt.Errorf("checkpoint: remove abandoned rewind staging area: %w", err)
				}
				continue
			}
			return readErr
		}
		if err := validateRewindJournal(journal, session); err != nil {
			return err
		}
		if journal.ID != filepath.Base(stageDir) {
			return fmt.Errorf("checkpoint: rewind journal id %q does not match staging directory", journal.ID)
		}
		if journal.Phase == "committed" {
			result := Result{
				RewindID: journal.ID, Turn: journal.Target, UserMessage: journal.Message,
				Changes: append([]RollbackChange(nil), journal.Changes...),
			}
			pending[journal.ID] = pendingRewind{result: result, stageDir: stageDir}
			continue
		}
		if journal.Phase == "acknowledged" {
			if err := os.RemoveAll(stageDir); err != nil {
				return fmt.Errorf("checkpoint: clean acknowledged rewind %s: %w", stageDir, err)
			}
			if err := syncPath(filepath.Join(m.root, session)); err != nil {
				return fmt.Errorf("checkpoint: sync acknowledged rewind cleanup: %w", err)
			}
			continue
		}
		if journal.Phase == "staged" {
			files, err := m.appliedRewindFiles(stageDir, journal)
			if err != nil {
				return err
			}
			journal.Files = files
		}
		if err := m.rollbackRewind(stageDir, journal); err != nil {
			return fmt.Errorf("checkpoint: recover interrupted rewind: %w", err)
		}
	}
	// A different writer may have acknowledged and removed a journal since
	// this instance last opened the session. Publish only a complete scan.
	if len(pending) == 0 {
		delete(m.pending, session)
	} else {
		m.pending[session] = pending
	}
	return nil
}

func (m *Manager) registerPending(session, stageDir string, result Result) {
	if m.pending[session] == nil {
		m.pending[session] = make(map[string]pendingRewind)
	}
	m.pending[session][result.RewindID] = pendingRewind{result: result, stageDir: stageDir}
}

// Recovered returns committed rewinds whose conversation event still needs to
// be persisted by the session layer.
func (m *Manager) Recovered(session string) []Result {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.pending[session]))
	for id := range m.pending[session] {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	results := make([]Result, 0, len(ids))
	for _, id := range ids {
		results = append(results, m.pending[session][id].result)
	}
	return results
}

// AcknowledgeRecovered marks the conversation event durable before deleting
// the crash-recovery evidence.
func (m *Manager) AcknowledgeRecovered(session, rewindID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	pending, ok := m.pending[session][rewindID]
	if !ok {
		return nil
	}
	journal, err := m.readRewindJournal(pending.stageDir)
	if err != nil {
		return err
	}
	journal.Phase = "acknowledged"
	if err := m.writeRewindJournal(pending.stageDir, journal); err != nil {
		return err
	}
	if err := os.RemoveAll(pending.stageDir); err != nil {
		return fmt.Errorf("checkpoint: clean acknowledged rewind: %w", err)
	}
	if err := syncPath(filepath.Join(m.root, session)); err != nil {
		return fmt.Errorf("checkpoint: sync acknowledged rewind cleanup: %w", err)
	}
	delete(m.pending[session], rewindID)
	if len(m.pending[session]) == 0 {
		delete(m.pending, session)
	}
	return nil
}

func (m *Manager) rollbackRewind(stageDir string, journal rewindJournal) error {
	var rollbackErr error
	if journal.Phase != "prepared" {
		for _, item := range journal.Files {
			state := fileState{exists: item.Exists, mode: os.FileMode(item.Mode)}
			if item.Exists {
				data, err := readAuthenticatedFile(filepath.Join(stageDir, rewindRollbackDir, item.Snapshot), item.Digest)
				if err != nil {
					rollbackErr = errors.Join(rollbackErr, fmt.Errorf("read rollback for %s: %w", item.Path, err))
					continue
				}
				state.data = data
			}
			if err := applyFileState(item.Path, state); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore %s: %w", item.Path, err))
			}
		}
	}
	// A replaced directory or one populated by another session belongs to
	// that writer. Remove only our original, still-empty directories.
	for _, dir := range slices.Backward(slices.Sorted(maps.Keys(journal.CreatedParents))) {
		// A crash releases our workspace lease. A replaced checkout may
		// contain even the original staged directory after a move.
		if base := journal.parentBase(dir); base.Object != "" {
			object, err := filelock.ObjectID(base.Path)
			if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
				continue // an ancestor was replaced while the process was down
			}
			if err != nil || object != base.Object {
				rollbackErr = errors.Join(rollbackErr, err)
				continue
			}
		}
		object := journal.CreatedParents[dir]
		if object != "" {
			rollbackErr = errors.Join(rollbackErr, removeRestoreParent(dir, object))
		}
		rollbackErr = errors.Join(rollbackErr, removeRestoreParent(journal.parentTemp(dir), object))
	}
	for idx := len(journal.Turns) - 1; idx >= 0; idx-- {
		turn := journal.Turns[idx]
		staged := filepath.Join(stageDir, turn)
		_, stagedErr := os.Stat(staged)
		_, targetErr := os.Stat(m.turnDir(journal.Session, turn))
		switch {
		case errors.Is(stagedErr, os.ErrNotExist):
			// This turn was not moved before the interruption, or was restored by
			// an earlier recovery attempt.
			continue
		case stagedErr != nil:
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("inspect staged turn %s: %w", turn, stagedErr))
		case targetErr == nil:
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore turn %s: destination already exists", turn))
		case !errors.Is(targetErr, os.ErrNotExist):
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("inspect turn %s: %w", turn, targetErr))
		default:
			if err := os.Rename(staged, m.turnDir(journal.Session, turn)); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore turn %s: %w", turn, err))
			}
		}
	}
	if rollbackErr != nil {
		return rollbackErr
	}
	if err := syncPath(stageDir); err != nil {
		return fmt.Errorf("sync rewind staging source: %w", err)
	}
	sessionDir := filepath.Join(m.root, journal.Session)
	if err := syncPath(sessionDir); err != nil {
		return fmt.Errorf("sync restored checkpoint turns: %w", err)
	}
	if err := os.RemoveAll(stageDir); err != nil {
		return fmt.Errorf("remove rewind staging area: %w", err)
	}
	if err := syncPath(sessionDir); err != nil {
		return fmt.Errorf("sync rewind staging cleanup: %w", err)
	}
	return nil
}

func (j rewindJournal) parentBase(dir string) directoryAnchor {
	for base := filepath.Dir(dir); ; base = filepath.Dir(base) {
		if _, created := j.CreatedParents[base]; !created {
			return directoryAnchor{base, j.ParentBases[base]}
		}
	}
}

func removeRestoreParent(dir, expected string) error {
	lockedPath, err := recoveryLockPath(dir)
	if err != nil || lockedPath != dir {
		return err
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) || err == nil && !info.IsDir() {
		return nil
	}
	if err != nil {
		return err
	}
	if expected != "" {
		object, err := filelock.ObjectID(dir)
		if err != nil || object != expected {
			return err
		}
	}
	err = os.Remove(dir)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
		return nil
	}
	return err
}
