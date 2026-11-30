package checkpoint

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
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
		for j := len(mf.Entries) - 1; j >= 0; j-- {
			item := mf.Entries[j]
			plan := plannedRestore{mode: os.FileMode(item.Mode), turn: turn, snapshot: item.Snapshot, digest: item.Digest}
			switch item.Before {
			case "absent":
				plan.exists = false
			case "file":
				info, statErr := os.Lstat(filepath.Join(m.turnDir(session, turn), item.Snapshot))
				if statErr != nil {
					return result, fmt.Errorf("checkpoint: inspect snapshot for %s: %w", item.Path, statErr)
				}
				if !info.Mode().IsRegular() {
					return result, fmt.Errorf("checkpoint: snapshot for %s is not a regular file", item.Path)
				}
				plan.exists = true
			default:
				return result, fmt.Errorf("checkpoint: invalid state %q for %s", item.Before, item.Path)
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
	if reserve != nil {
		release, err := reserve(paths)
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
	rollbackDir := filepath.Join(stageDir, rewindRollbackDir)
	if err := secureDir(rollbackDir); err != nil {
		_ = os.RemoveAll(stageDir)
		return result, fmt.Errorf("checkpoint: create rewind rollback store: %w", err)
	}
	for _, path := range paths {
		state, stateErr := readFileState(path)
		if stateErr != nil {
			_ = os.RemoveAll(stageDir)
			return result, stateErr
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
	journal.Phase = "staged"
	if err := m.writeRewindJournal(stageDir, journal); err != nil {
		return result, errors.Join(err, restoreStagedTurns())
	}
	for _, path := range paths {
		plan := plans[path]
		state := fileState{exists: plan.exists, mode: plan.mode}
		if plan.exists {
			data, readErr := readAuthenticatedFile(filepath.Join(stageDir, plan.turn, plan.snapshot), plan.digest)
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
	m.registerPending(session, stageDir, result)
	return result, nil
}

type plannedRestore struct {
	exists   bool
	mode     os.FileMode
	turn     string
	snapshot string
	digest   string
	action   string
}

func rollbackChangesForPaths(paths []string, plans map[string]plannedRestore) []RollbackChange {
	changes := make([]RollbackChange, 0, len(paths))
	for _, path := range paths {
		changes = append(changes, RollbackChange{Path: path, Action: plans[path].action})
	}
	return changes
}
