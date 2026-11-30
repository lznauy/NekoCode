package background

import (
	"context"
	"errors"
	"path/filepath"

	"nekocode/runtime/internal/taskview"
	"nekocode/util/filelock"
)

var errWorkspaceBusy = filelock.ErrWorkspaceBusy

// Foreground turns and workers reserve the same physical paths across windows.
// An isolated worker supplies its own checkout directory.
func (b *Service) WorkspaceLease(ctx context.Context, sessionID, workspace string) (*filelock.WorkspaceLease, error) {
	if sessionID == "" {
		sessionID = "workspace"
	}
	state := b.path(sessionID)
	if state == "" {
		return nil, nil
	}
	var roots []string
	if workspace == "" && b.host.WorkspaceWriteRoots != nil {
		roots = b.host.WorkspaceWriteRoots()
	}
	if !filepath.IsAbs(workspace) {
		if root := b.host.WorkspaceRoot; root != nil {
			workspace = root()
		} else {
			workspace = "."
		}
	}
	return filelock.WorkspaceWriterContext(ctx, state, append(roots, workspace)...)
}

func (b *Service) HasWorkspaceWriter() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.entries {
		if e.cancel != nil && !e.work.ReadOnly && e.Isolation != "worktree" {
			return true
		}
	}
	return false
}

func (b *Service) queueReasonLocked(e *backgroundEntry, limit int, foregroundWriter bool) string {
	return b.slots.Reason(e.candidate(), limit, foregroundWriter)
}

// Only the owner has the worker slots and foreground state used for admission.
func (b *Service) saveQueueReasonsLocked(limit int, foregroundWriter bool) error {
	changed := make(map[string]bool)
	for _, e := range b.entries {
		if e.QueueReason != b.queueReasonLocked(e, limit, foregroundWriter) {
			changed[e.SessionID] = true
		}
	}
	var err error
	for id := range changed {
		state := b.snapshotLocked(id)
		for i := range state.Tasks {
			t := &state.Tasks[i]
			t.QueueReason = b.queueReasonLocked(b.entries[t.ID], limit, foregroundWriter)
		}
		if saveErr := b.saveStateLocked(id, state); saveErr != nil {
			err = errors.Join(err, saveErr)
			continue
		}
		for _, t := range state.Tasks {
			b.entries[t.ID].QueueReason = t.QueueReason
		}
	}
	return err
}

func (b *Service) admissions(sessionID string, limit int, foregroundWriter bool, local bool) map[string]taskview.Admission {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]taskview.Admission)
	for id, e := range b.entries {
		if e.SessionID == sessionID {
			reason := e.QueueReason
			if local {
				reason = b.queueReasonLocked(e, limit, foregroundWriter)
			}
			out[id] = taskview.Admission{
				ID: id, SessionID: sessionID, Owner: e.Owner, AttemptID: e.AttemptID, AttemptSeq: e.AttemptSeq, Running: e.cancel != nil,
				Status: e.Status, QueueReason: reason, SchedulingNote: e.SchedulingNote,
				Delivery: e.Delivery, Notified: e.Notified, Isolation: e.Isolation, Profile: e.Profile, Title: e.Title, Prompt: e.Prompt, Result: e.Result, Error: e.Error,
			}
		}
	}
	return out
}

func (b *Service) Done() <-chan struct{} { return b.ctx.Done() }
func (b *Service) ObserveAdmissions(session string) (func(int, bool) map[string]taskview.Admission, func(), error) {
	view, release, err := b.observation(session)
	if err != nil {
		return nil, nil, err
	}
	return func(limit int, writer bool) map[string]taskview.Admission {
		return view.admissions(session, limit, writer, view == b)
	}, release, nil
}
