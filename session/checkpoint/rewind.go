package checkpoint

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nekocode/internal/filelock"
	"nekocode/internal/fs"
)

const rewindRollbackDir = "rollback"

// Rewind restores the requested turn anchor and every newer turn. An empty
// target selects the latest turn. Rewound anchors are removed after success.
func (m *Manager) Rewind(session, target string) (Result, error) {
	return m.RewindWithWriter(session, target, nil)
}

// RewindWithWriter reserves the actual files in the authenticated plan,
// including targets outside the current workspace configuration.
func (m *Manager) RewindWithWriter(session, target string, reserve func([]string) (func(), error)) (Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, _, err := m.recoverSession(session, reserve); err != nil {
		return Result{}, err
	}
	index := m.refreshTurns(session)
	turns := index.turns
	if len(turns) == 0 {
		return Result{}, fmt.Errorf("checkpoint: no turns available")
	}
	if len(m.inFlight) > 0 {
		return Result{}, fmt.Errorf("checkpoint: cannot rewind while file tools are running")
	}
	if target == "" {
		target = turns[len(turns)-1]
	}
	idx := slices.Index(turns, target)
	if idx < 0 {
		return Result{}, fmt.Errorf("checkpoint: turn %q not found (available: %s)", target, strings.Join(turns, ", "))
	}

	journal := rewindJournal{Session: session, Phase: "prepared", Target: target, Turns: slices.Clone(turns[idx:])}
	plan, err := m.planRewind(&journal)
	result := Result{Turn: target, UserMessage: journal.Message}
	if err != nil {
		return result, err
	}
	if reserve != nil {
		release, err := reserve(append(slices.Clone(plan.paths), plan.parents...))
		if err != nil {
			return result, err
		}
		defer release()
	}
	stageDir, err := os.MkdirTemp(m.sessionDir(session), ".rewind-")
	if err != nil {
		return result, fmt.Errorf("checkpoint: create rewind staging area: %w", err)
	}
	journal.ID = filepath.Base(stageDir)
	if err := m.prepareRewind(stageDir, plan, &journal); err != nil {
		return Result{}, errors.Join(err, os.RemoveAll(stageDir))
	}
	result.RewindID, result.Changes = journal.ID, journal.Changes
	if err := m.stageRewind(stageDir, plan, journal); err != nil {
		return result, errors.Join(err, m.rollbackRewind(stageDir, journal))
	}
	if err := m.applyRewind(stageDir, plan, journal); err != nil {
		return result, err
	}
	index.turns = slices.Clone(turns[:idx])
	m.indexes[session] = index
	if m.active.Session == session {
		m.clearActive()
	}
	m.registerPending(session, stageDir, result)
	return result, nil
}

// Each path has two relevant versions. Restore the oldest pre-edit snapshot,
// but only if the workspace still matches the newest edit.
type plannedRestore struct {
	entry
	turn     string
	expected entry
}

type rewindPlan struct {
	files          map[string]plannedRestore
	paths, parents []string
	parentModes    map[string]os.FileMode
}

func (m *Manager) planRewind(j *rewindJournal) (rewindPlan, error) {
	plan := rewindPlan{files: make(map[string]plannedRestore), parentModes: make(map[string]os.FileMode)}
	removed := make(directoryRemovals)
	for _, turn := range slices.Backward(j.Turns) {
		dir := m.turnDir(j.Session, turn)
		mf, err := m.readManifest(dir)
		if err != nil {
			return plan, err
		}
		if err := validateManifest(mf, j.Session, turn); err != nil {
			return plan, err
		}
		if turn == j.Target {
			j.Message = messagePreview(mf.UserMessage)
		}
		for _, item := range mf.Entries {
			removed.record(item)
		}
		for _, item := range slices.Backward(mf.Entries) {
			if err := plan.add(item, turn, dir, removed); err != nil {
				return plan, err
			}
		}
	}
	plan.paths = slices.Sorted(maps.Keys(plan.files))
	for _, path := range plan.paths {
		file := plan.files[path]
		action := RollbackRestoredFile
		switch {
		case file.Before == "absent":
			action = RollbackRemovedCreatedFile
		case file.Change == ChangeDeleted:
			action = RollbackRestoredDeletedFile
		}
		j.Changes = append(j.Changes, RollbackChange{Path: path, Action: action})
		if file.expected.parentRemoved() && file.Before == "file" {
			if err := plan.restoreParents(file.expected, removed, j); err != nil {
				return plan, err
			}
		}
	}
	plan.parents = slices.Sorted(maps.Keys(plan.parentModes))
	return plan, nil
}

func (p *rewindPlan) add(item entry, turn, dir string, removed directoryRemovals) error {
	if item.After == nil {
		return fmt.Errorf("checkpoint: cannot verify the version written to %s (legacy or unfinished checkpoint); review the file manually", item.Path)
	}
	if item.Interleaved {
		return fmt.Errorf("checkpoint: another edit intervened within this turn for %s; review the file manually", item.Path)
	}
	next, known := p.files[item.Path]
	if known {
		replaced := item.parentRecorded() && next.parentRecorded() && (item.ParentObject != next.BeforeParentObject || item.Ancestor != next.BeforeAncestor)
		if item.Parent != next.Parent || replaced || *item.After != next.beforeVersion() {
			return fmt.Errorf("checkpoint: another edit intervened between turns for %s; rewind the newer turn separately", item.Path)
		}
	} else {
		next.expected = removed.after(item)
	}
	if item.Before == "file" {
		info, err := os.Lstat(filepath.Join(dir, item.Snapshot))
		if err != nil {
			return fmt.Errorf("checkpoint: inspect snapshot for %s: %w", item.Path, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("checkpoint: snapshot for %s is not a regular file", item.Path)
		}
	}
	next.entry, next.turn = item, turn
	p.files[item.Path] = next
	return nil
}

func (p *rewindPlan) restoreParents(item entry, removed directoryRemovals, j *rewindJournal) error {
	if item.Ancestor.Object == "" {
		return fmt.Errorf("checkpoint: cannot verify the original directory for %s; review the file manually", item.Path)
	}
	if j.CreatedParents == nil {
		j.CreatedParents = make(map[string]string)
		j.ParentBases = make(map[string]string)
	}
	dir := filepath.Dir(item.Path)
	for resolved := item.Parent; resolved != item.Ancestor.Path; resolved = filepath.Dir(resolved) {
		if resolved == filepath.Dir(resolved) {
			return fmt.Errorf("checkpoint: invalid ancestor for %s", item.Path)
		}
		mode := os.FileMode(0o700)
		if original, known := removed[resolved]; known {
			if original.Object == "" {
				return fmt.Errorf("checkpoint: directory replaced between edits at %s; review before rewinding", resolved)
			}
			mode = os.FileMode(original.Mode)
		}
		p.parentModes[dir] = mode
		j.CreatedParents[dir] = ""
		dir = filepath.Dir(dir)
	}
	j.ParentBases[dir] = item.Ancestor.Object
	return nil
}

// Verify every selected snapshot and save rollback data before moving any
// turn or modifying the workspace. Publication rechecks the copied bytes.
func (m *Manager) prepareRewind(stageDir string, plan rewindPlan, j *rewindJournal) error {
	if err := os.Chmod(stageDir, 0o700); err != nil {
		return fmt.Errorf("checkpoint: secure rewind staging area: %w", err)
	}
	rollbackDir := filepath.Join(stageDir, rewindRollbackDir)
	if err := secureDir(rollbackDir); err != nil {
		return fmt.Errorf("checkpoint: create rewind rollback store: %w", err)
	}
	for _, path := range plan.paths {
		file := plan.files[path]
		if file.Before == "file" {
			snapshot := filepath.Join(m.turnDir(j.Session, file.turn), file.Snapshot)
			v, err := currentVersion(snapshot)
			if err != nil {
				return fmt.Errorf("checkpoint: inspect snapshot for %s: %w", path, err)
			}
			if v.Digest != file.Digest {
				return fmt.Errorf("checkpoint: snapshot for %s: content digest mismatch", path)
			}
		}
		same, err := file.expected.sameParent("")
		if err != nil {
			return err
		}
		if !same {
			return fmt.Errorf("checkpoint: parent directory changed for %s; rewind cancelled", path)
		}
		name := snapshotName(path)
		version, err := captureSnapshot(path, filepath.Join(rollbackDir, name))
		if err != nil {
			return fmt.Errorf("checkpoint: save rewind rollback for %s: %w", path, err)
		}
		if version != *file.expected.After {
			return fmt.Errorf("checkpoint: %s changed since this session's edit; rewind cancelled", path)
		}
		rollback := rewindRollback{Path: path, Exists: version.Digest != "", Mode: version.Mode, Digest: version.Digest}
		if rollback.Exists {
			rollback.Snapshot = name
		}
		j.Files = append(j.Files, rollback)
	}
	if err := fs.SyncDirectory(rollbackDir); err != nil {
		return fmt.Errorf("checkpoint: sync rewind rollback directory: %w", err)
	}
	return m.writeRewindJournal(stageDir, *j)
}

// The caller still has a prepared journal on failure. The shared directory
// identities record which parents were created before any interruption.
func (m *Manager) stageRewind(stageDir string, plan rewindPlan, j rewindJournal) error {
	for _, turn := range j.Turns {
		if err := os.Rename(m.turnDir(j.Session, turn), filepath.Join(stageDir, turn)); err != nil {
			return fmt.Errorf("checkpoint: stage rewound turn %s: %w", turn, err)
		}
	}
	if err := fs.SyncDirectory(stageDir); err != nil {
		return fmt.Errorf("checkpoint: sync staged turn destination: %w", err)
	}
	if err := fs.SyncDirectory(m.sessionDir(j.Session)); err != nil {
		return fmt.Errorf("checkpoint: sync staged turns: %w", err)
	}
	for _, dir := range plan.parents {
		if err := m.prepareRestoreParent(stageDir, dir, plan.parentModes[dir], &j); err != nil {
			return err
		}
	}
	j.Phase = "staged"
	return m.writeRewindJournal(stageDir, j)
}

// A live rollback knows exactly which paths were published. A restart has
// only the durable journal and identifies them by their recorded versions.
func (m *Manager) applyRewind(stageDir string, plan rewindPlan, j rewindJournal) error {
	applied := make([]rewindRollback, 0, len(j.Files))
	var cause error
	for _, backup := range j.Files {
		file := plan.files[backup.Path]
		snapshot := filepath.Join(stageDir, file.turn, file.Snapshot)
		changed, err := j.restoreVersion(file.expected, snapshot, *file.expected.After, file.beforeVersion())
		if changed {
			applied = append(applied, backup)
		}
		if err != nil {
			cause = fmt.Errorf("checkpoint: apply rewind to %s: %w", file.Path, err)
			break
		}
	}
	if cause == nil {
		j.Phase = "committed"
		cause = m.writeRewindJournal(stageDir, j)
	}
	if cause == nil {
		return nil
	}
	j.Files, j.Phase = applied, "staged"
	if err := m.rollbackRewind(stageDir, j); err != nil {
		return &PartialRewindError{Cause: errors.Join(cause, err), Changes: j.Changes}
	}
	return cause
}

type directoryRemoval struct {
	removedDirectory
	survivor directoryAnchor
}
type directoryRemovals map[string]directoryRemoval

func (removed directoryRemovals) record(item entry) {
	if !item.parentRemoved() || item.Ancestor.Object == "" {
		return
	}
	dirs := item.RemovedParents
	if len(dirs) == 0 && item.BeforeParentObject != "" {
		// Legacy manifests identify the direct parent without its permissions.
		dirs = []removedDirectory{{directoryAnchor{item.Parent, item.BeforeParentObject}, 0700}}
	}
	for _, dir := range dirs {
		if newer, ok := removed[dir.Path]; ok && newer.Object != dir.Object {
			dir.Object = "" // distinct incarnations cannot share a restore plan
		}
		removed[dir.Path] = directoryRemoval{dir, item.Ancestor}
	}
}

// Later deletions can change the surviving ancestor of an absent sibling.
// Follow only the exact directory objects recorded by these turns.
func (removed directoryRemovals) after(item entry) entry {
	if item.After.Digest != "" {
		return item
	}
	base := item.Ancestor
	if item.ParentObject != "" {
		base = directoryAnchor{item.Parent, item.ParentObject}
	}
	for base.Object != "" {
		change := removed[base.Path]
		if change.Object != base.Object {
			break
		}
		base = change.survivor
		item.ParentObject, item.Ancestor = "", base
	}
	return item
}

// Stage on the destination filesystem so the directory retains its identity
// across rename. A restart can now distinguish our directory from a writer's
// even if the process exits immediately after rename.
func (m *Manager) prepareRestoreParent(stageDir, dir string, mode os.FileMode, journal *rewindJournal) error {
	parent := filepath.Dir(dir)
	tmp := journal.parentTemp(dir)
	if err := os.Mkdir(tmp, 0700); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	object, err := filelock.ObjectID(tmp)
	if err != nil || object == "" {
		_ = os.Remove(tmp)
		return errors.Join(fmt.Errorf("checkpoint: cannot bind restored directory %s", dir), err)
	}
	journal.CreatedParents[dir] = object
	if err := m.writeRewindJournal(stageDir, *journal); err != nil {
		return err
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(fmt.Errorf("checkpoint: parent directory changed for %s", dir), err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		return err
	}
	return fs.SyncDirectory(parent)
}

func (j rewindJournal) parentTemp(dir string) string {
	return filepath.Join(filepath.Dir(dir), j.ID+"-"+snapshotName(dir))
}
