package checkpoint

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"nekocode/util/filelock"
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
	if err := m.recoverBeforeRewind(session, reserve); err != nil {
		return Result{}, err
	}
	turns := m.existingTurns(session, m.turns[session])
	m.turns[session] = turns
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

	result := Result{Turn: target}
	plans := make(map[string]plannedRestore)
	expected := make(map[string]entry)
	removedDirs := make(directoryRemovals)
	for i := len(turns) - 1; i >= idx; i-- {
		turn := turns[i]
		mf, err := m.readManifest(m.turnDir(session, turn))
		if err != nil {
			return result, err
		}
		if err := validateManifest(mf, session, turn); err != nil {
			return result, err
		}
		if turn == target {
			result.UserMessage = messagePreview(mf.UserMessage)
		}
		for _, item := range mf.Entries {
			removedDirs.record(item)
		}
		for j := len(mf.Entries) - 1; j >= 0; j-- {
			item := mf.Entries[j]
			if item.After == nil {
				return result, fmt.Errorf("checkpoint: cannot verify the version written to %s (legacy or unfinished checkpoint); review the file manually", item.Path)
			}
			if item.Interleaved {
				return result, fmt.Errorf("checkpoint: another edit intervened within this turn for %s; review the file manually", item.Path)
			}
			if newer, ok := plans[item.Path]; ok {
				replaced := item.parentRecorded() && newer.parentRecorded() && (item.ParentObject != newer.BeforeParentObject || item.Ancestor != newer.BeforeAncestor)
				if item.Parent != newer.Parent || replaced || *item.After != newer.beforeVersion() {
					return result, fmt.Errorf("checkpoint: another edit intervened between turns for %s; rewind the newer turn separately", item.Path)
				}
			} else {
				expected[item.Path] = removedDirs.after(item)
			}
			plan := plannedRestore{entry: item, turn: turn}
			if item.Before == "file" {
				info, statErr := os.Lstat(filepath.Join(m.turnDir(session, turn), item.Snapshot))
				if statErr != nil {
					return result, fmt.Errorf("checkpoint: inspect snapshot for %s: %w", item.Path, statErr)
				}
				if !info.Mode().IsRegular() {
					return result, fmt.Errorf("checkpoint: snapshot for %s is not a regular file", item.Path)
				}
			}
			action := RollbackRestoredFile
			switch {
			case item.Before == "absent":
				action = RollbackRemovedCreatedFile
			case item.Change == ChangeDeleted:
				action = RollbackRestoredDeletedFile
			}
			plan.action = action
			plans[item.Path] = plan
		}
	}
	paths := make([]string, 0, len(plans))
	for path := range plans {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	var parents []string
	bases := make(map[string]string)
	parentModes := make(map[string]os.FileMode)
	for _, path := range paths {
		item := expected[path]
		if !item.parentRemoved() || plans[path].Before != "file" {
			continue
		}
		if item.Ancestor.Object == "" {
			return result, fmt.Errorf("checkpoint: cannot verify the original directory for %s; review the file manually", path)
		}
		dir := filepath.Dir(path)
		for resolved := item.Parent; resolved != item.Ancestor.Path; resolved = filepath.Dir(resolved) {
			if resolved == filepath.Dir(resolved) {
				return result, fmt.Errorf("checkpoint: invalid ancestor for %s", path)
			}
			mode := os.FileMode(0700)
			if original, known := removedDirs[resolved]; known {
				if original.Object == "" {
					return result, fmt.Errorf("checkpoint: directory replaced between edits at %s; review before rewinding", resolved)
				}
				mode = os.FileMode(original.Mode)
			}
			parentModes[dir] = mode
			parents = append(parents, dir)
			dir = filepath.Dir(dir)
		}
		bases[dir] = item.Ancestor.Object
	}
	sort.Strings(parents)
	parents = slices.Compact(parents)
	if reserve != nil {
		release, err := reserve(append(slices.Clone(paths), parents...))
		if err != nil {
			return result, err
		}
		defer release()
	}
	result.Changes = rollbackChangesForPaths(paths, plans)
	// Move consumed anchors aside before touching the workspace. This makes the
	// rewind durable even if saving the updated session index later fails: old
	// persisted indexes will reconcile the now-missing turn directories. The
	// moves are reversible until the workspace commit succeeds.
	stageDir, err := os.MkdirTemp(filepath.Join(m.root, session), ".rewind-")
	if err != nil {
		return result, fmt.Errorf("checkpoint: create rewind staging area: %w", err)
	}
	if err := os.Chmod(stageDir, 0o700); err != nil {
		_ = os.RemoveAll(stageDir)
		return result, fmt.Errorf("checkpoint: secure rewind staging area: %w", err)
	}
	result.RewindID = filepath.Base(stageDir)
	journal := rewindJournal{
		ID: result.RewindID, Session: session, Phase: "prepared", Target: target, Message: result.UserMessage,
		Turns: append([]string(nil), turns[idx:]...), Changes: append([]RollbackChange(nil), result.Changes...),
	}
	if len(parents) > 0 {
		journal.ParentBases = bases
		journal.CreatedParents = make(map[string]string, len(parents))
		for _, dir := range parents {
			journal.CreatedParents[dir] = ""
		}
	}
	rollbackDir := filepath.Join(stageDir, rewindRollbackDir)
	if err := secureDir(rollbackDir); err != nil {
		_ = os.RemoveAll(stageDir)
		return result, fmt.Errorf("checkpoint: create rewind rollback store: %w", err)
	}
	for _, path := range paths {
		item := expected[path]
		same, err := item.sameParent("")
		if err != nil || !same {
			_ = os.RemoveAll(stageDir)
			if err != nil {
				return Result{}, err
			}
			return Result{}, fmt.Errorf("checkpoint: parent directory changed for %s; rewind cancelled", path)
		}
		state, stateErr := readFileState(path)
		if stateErr != nil {
			_ = os.RemoveAll(stageDir)
			return result, stateErr
		}
		if state.version() != *item.After {
			_ = os.RemoveAll(stageDir)
			return Result{}, fmt.Errorf("checkpoint: %s changed since this session's edit; rewind cancelled", path)
		}
		rollback := rewindRollback{Path: path, Exists: state.exists, Mode: uint32(state.mode.Perm())}
		if state.exists {
			rollback.Snapshot = snapshotName(path)
			rollback.Digest = contentDigest(state.data)
			if err := writePrivateFile(filepath.Join(rollbackDir, rollback.Snapshot), state.data); err != nil {
				_ = os.RemoveAll(stageDir)
				return result, fmt.Errorf("checkpoint: write rewind rollback for %s: %w", path, err)
			}
			if err := syncPath(filepath.Join(rollbackDir, rollback.Snapshot)); err != nil {
				_ = os.RemoveAll(stageDir)
				return result, fmt.Errorf("checkpoint: sync rewind rollback for %s: %w", path, err)
			}
		}
		journal.Files = append(journal.Files, rollback)
	}
	if err := syncPath(rollbackDir); err != nil {
		_ = os.RemoveAll(stageDir)
		return result, fmt.Errorf("checkpoint: sync rewind rollback directory: %w", err)
	}
	if err := m.writeRewindJournal(stageDir, journal); err != nil {
		_ = os.RemoveAll(stageDir)
		return result, err
	}
	for _, turn := range turns[idx:] {
		if err := os.Rename(m.turnDir(session, turn), filepath.Join(stageDir, turn)); err != nil {
			restoreErr := m.rollbackRewind(stageDir, journal)
			return result, errors.Join(fmt.Errorf("checkpoint: stage rewound turn %s: %w", turn, err), restoreErr)
		}
	}
	restoreStagedTurns := func() error {
		return m.rollbackRewind(stageDir, journal)
	}
	if err := syncPath(stageDir); err != nil {
		return result, errors.Join(fmt.Errorf("checkpoint: sync staged turn destination: %w", err), restoreStagedTurns())
	}
	if err := syncPath(filepath.Join(m.root, session)); err != nil {
		return result, errors.Join(fmt.Errorf("checkpoint: sync staged turns: %w", err), restoreStagedTurns())
	}
	// A Git deletion can remove the last file and its directory. Bind the
	// new directory in the journal before publishing any restored file in it.
	for _, dir := range parents {
		if err := m.prepareRestoreParent(stageDir, dir, parentModes[dir], &journal); err != nil {
			return result, errors.Join(err, restoreStagedTurns())
		}
	}
	journal.Phase = "staged"
	if err := m.writeRewindJournal(stageDir, journal); err != nil {
		journal.Phase = "prepared" // no workspace files have been changed yet
		return result, errors.Join(err, restoreStagedTurns())
	}
	for _, path := range paths {
		plan := plans[path]
		state := fileState{exists: plan.Before == "file", mode: os.FileMode(plan.Mode)}
		if state.exists {
			data, readErr := readAuthenticatedFile(filepath.Join(stageDir, plan.turn, plan.Snapshot), plan.Digest)
			if readErr != nil {
				rollbackErr := restoreStagedTurns()
				cause := errors.Join(fmt.Errorf("checkpoint: read staged snapshot for %s: %w", path, readErr), rollbackErr)
				if rollbackErr != nil {
					result.Changes = rollbackChangesForPaths(paths, plans)
					return result, &PartialRewindError{Cause: cause, Changes: result.Changes}
				}
				return result, cause
			}
			state.data = data
		}
		if err := applyFileState(path, state); err != nil {
			rollbackErr := restoreStagedTurns()
			if rollbackErr != nil {
				result.Changes = rollbackChangesForPaths(paths, plans)
				cause := errors.Join(fmt.Errorf("checkpoint: apply rewind to %s: %w", path, err), rollbackErr)
				return result, &PartialRewindError{Cause: cause, Changes: result.Changes}
			}
			return result, fmt.Errorf("checkpoint: apply rewind to %s: %w", path, err)
		}
	}
	journal.Phase = "committed"
	if err := m.writeRewindJournal(stageDir, journal); err != nil {
		rollbackErr := restoreStagedTurns()
		if rollbackErr != nil {
			result.Changes = rollbackChangesForPaths(paths, plans)
			return result, &PartialRewindError{Cause: errors.Join(err, rollbackErr), Changes: result.Changes}
		}
		return result, err
	}
	m.turns[session] = append([]string(nil), turns[:idx]...)
	m.activeSession = ""
	m.active = manifest{}
	m.inFlight = nil
	m.intervening = nil
	m.registerPending(session, stageDir, result)
	return result, nil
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
	return syncPath(parent)
}

func (j rewindJournal) parentTemp(dir string) string {
	return filepath.Join(filepath.Dir(dir), j.ID+"-"+snapshotName(dir))
}

type plannedRestore struct {
	entry
	turn   string
	action string
}

func rollbackChangesForPaths(paths []string, plans map[string]plannedRestore) []RollbackChange {
	changes := make([]RollbackChange, 0, len(paths))
	for _, path := range paths {
		changes = append(changes, RollbackChange{Path: path, Action: plans[path].action})
	}
	return changes
}
