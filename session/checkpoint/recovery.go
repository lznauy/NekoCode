package checkpoint

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"nekocode/internal/filelock"
	"nekocode/internal/fs"
)

type pendingRewind struct {
	result   Result
	stageDir string
}

// A stage without a journal was abandoned before any turns were moved.
type rewindStage struct {
	dir     string
	journal *rewindJournal
}

// Read and authenticate each journal once under the session writer. The
// workspace reservation and rollback must describe exactly the same files.
func (m *Manager) readStages(session, dir string, entries []os.DirEntry) ([]rewindStage, error) {
	var stages []rewindStage
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), ".rewind-") {
			continue
		}
		stage := rewindStage{dir: filepath.Join(dir, entry.Name())}
		journal, err := m.readRewindJournal(stage.dir)
		if !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return nil, err
			}
			if err := validateRewindJournal(journal, session); err != nil {
				return nil, err
			}
			if journal.ID != entry.Name() {
				return nil, fmt.Errorf("checkpoint: rewind journal id %q does not match staging directory", journal.ID)
			}
			stage.journal = &journal
		}
		stages = append(stages, stage)
	}
	return stages, nil
}

// Reuse the directory listing for turn discovery in the ordinary case. A
// rollback may move manifests back into place, so only then list it again.
func (m *Manager) recoverSession(session string, reserve func([]string) (func(), error)) ([]os.DirEntry, bool, error) {
	if !validSessionID(session) {
		return nil, false, fmt.Errorf("checkpoint: invalid session %q", session)
	}
	dir := m.sessionDir(session)
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("checkpoint: list rewind staging directories: %w", err)
	}
	stages, err := m.readStages(session, dir, entries)
	if err != nil {
		return nil, false, err
	}
	if len(stages) == 0 {
		delete(m.pending, session)
		return entries, false, nil
	}
	if reserve != nil {
		paths, err := recoveryPaths(stages)
		if err != nil {
			return nil, false, err
		}
		if len(paths) != 0 {
			release, err := reserve(paths)
			if err != nil {
				return nil, false, err
			}
			defer release()
		}
	}
	if err := m.recoverStages(session, stages); err != nil {
		return nil, false, err
	}
	entries, err = os.ReadDir(dir)
	return entries, true, err
}

func recoveryPaths(stages []rewindStage) ([]string, error) {
	var paths []string
	for _, stage := range stages {
		journal := stage.journal
		if journal == nil {
			continue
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
		locked, err := recoveryLockPath(path)
		if err != nil {
			return nil, err
		}
		paths[i] = locked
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

// A different window may have edited a file since the interrupted rewind.
// Only undo writes that still match the state this rewind would have applied.
// The oldest staged turn touching each path defines that state.
func (m *Manager) appliedRewindFiles(stageDir string, journal rewindJournal) (map[string]entry, error) {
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
	files := make(map[string]entry)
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
		if target.beforeVersion() == item.version() {
			continue // the selected turns made no net change
		}
		same, err := journal.sameParent(target)
		if err != nil {
			return nil, err
		}
		if !same {
			continue
		}
		info, err := os.Lstat(item.Path)
		if errors.Is(err, os.ErrNotExist) {
			if target.Before == "absent" {
				files[item.Path] = target
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || target.Before != "file" || uint32(info.Mode().Perm()) != target.Mode {
			continue
		}
		version, err := currentVersion(item.Path)
		if err != nil {
			return nil, err
		}
		if version == target.beforeVersion() {
			files[item.Path] = target
		}
	}
	return files, nil
}

func (m *Manager) recoverStages(session string, stages []rewindStage) error {
	pending := make(map[string]pendingRewind, len(stages))
	for _, stage := range stages {
		stageDir, journal := stage.dir, stage.journal
		if journal == nil {
			if err := os.RemoveAll(stageDir); err != nil {
				return fmt.Errorf("checkpoint: remove abandoned rewind staging area: %w", err)
			}
			continue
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
			if err := fs.SyncDirectory(m.sessionDir(session)); err != nil {
				return fmt.Errorf("checkpoint: sync acknowledged rewind cleanup: %w", err)
			}
			continue
		}
		if err := m.rollbackRewind(stageDir, *journal); err != nil {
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
	result.Changes = slices.Clone(result.Changes)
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
		result := m.pending[session][id].result
		result.Changes = slices.Clone(result.Changes)
		results = append(results, result)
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
	if err := fs.SyncDirectory(m.sessionDir(session)); err != nil {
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
	if journal.Phase == "staged" && len(journal.Files) > 0 {
		files, err := m.appliedRewindFiles(stageDir, journal)
		if err != nil {
			return err
		}
		for _, item := range journal.Files {
			target, ok := files[item.Path]
			if !ok {
				continue
			}
			snapshot := filepath.Join(stageDir, rewindRollbackDir, item.Snapshot)
			if _, err := journal.restoreVersion(target, snapshot, target.beforeVersion(), item.version()); err != nil {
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
	if err := fs.SyncDirectory(stageDir); err != nil {
		return fmt.Errorf("sync rewind staging source: %w", err)
	}
	sessionDir := m.sessionDir(journal.Session)
	if err := fs.SyncDirectory(sessionDir); err != nil {
		return fmt.Errorf("sync restored checkpoint turns: %w", err)
	}
	if err := os.RemoveAll(stageDir); err != nil {
		return fmt.Errorf("remove rewind staging area: %w", err)
	}
	if err := fs.SyncDirectory(sessionDir); err != nil {
		return fmt.Errorf("sync rewind staging cleanup: %w", err)
	}
	return nil
}

func (item rewindRollback) version() fileVersion {
	return fileVersion{Digest: item.Digest, Mode: item.Mode}
}

func (j rewindJournal) sameParent(target entry) (bool, error) {
	dir := filepath.Dir(target.Path)
	restoredObject := j.CreatedParents[dir]
	if restoredObject != "" {
		target.Ancestor = j.parentBase(dir)
	}
	return target.sameParent(restoredObject)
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
