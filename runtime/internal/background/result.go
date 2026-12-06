package background

import (
	"context"
	"errors"
	"fmt"

	"nekocode/protocol"
	"nekocode/runtime/internal/backgroundresult"
	"nekocode/runtime/internal/backgroundstate"
	"nekocode/runtime/internal/scheduler"
)

// Caller holds mutationMu and mu. Commit evidence before exposing a terminal
// receipt, releasing the state lock for encoding and storage.
func (b *Service) commitResultLocked(e *backgroundEntry, result protocol.BackgroundResult, status string, executionErr error) (backgroundstate.Task, error) {
	if result.Review != nil {
		if err := protocol.ValidateHandoff(result.Review.Outcome, result.Review.NextAction, result.Review.Unfinished); err != nil {
			return backgroundstate.Task{}, err
		}
		result.Review = result.Review.Clone()
		result.Text = "" // Render the authoritative structured data on read.
	}
	attempt := e.AttemptID
	if attempt == "" {
		return backgroundstate.Task{}, fmt.Errorf("background attempt was not admitted")
	}
	record := backgroundresult.Record{Owner: e.Owner, SessionID: e.SessionID, TaskID: e.ID, AttemptID: attempt, AttemptSeq: e.AttemptSeq, Status: status, Isolation: e.Isolation, Result: result}
	if executionErr != nil {
		record.Error = backgroundresult.BoundedText(executionErr.Error())
	}
	b.mu.Unlock()
	ref, err := b.results.Write(b.path(record.SessionID), record)
	b.mu.Lock()
	if err != nil {
		return backgroundstate.Task{}, err
	}
	next := e.Task
	applyBackgroundResult(&next, record, ref)
	return next, nil
}

// A worker keeps the read authority of its admission even when a caller
// starts a new context for an individual read.
type workerResultReader struct {
	service *Service
	session string
	scope   protocol.TaskRoleScope
}

func (r workerResultReader) ReadBackgroundResult(ctx context.Context, session string, q protocol.ResultQuery) (protocol.ResultPage, error) {
	if session != r.session {
		return protocol.ResultPage{}, fmt.Errorf("background result belongs to another session")
	}
	return r.service.readBackgroundResult(ctx, session, q, r.scope)
}

func (b *Service) ReadBackgroundResult(ctx context.Context, session string, q protocol.ResultQuery) (protocol.ResultPage, error) {
	return b.readBackgroundResult(ctx, session, q, protocol.TaskRoleScope{})
}

func (b *Service) readBackgroundResult(ctx context.Context, session string, q protocol.ResultQuery, admission protocol.TaskRoleScope) (protocol.ResultPage, error) {
	if err := ctx.Err(); err != nil {
		return protocol.ResultPage{}, err
	}
	if !q.ValidRange() || q.Offset > 0 && q.Ref == "" {
		return protocol.ResultPage{}, fmt.Errorf("invalid result pagination")
	}
	caller := protocol.TaskRoleFromContext(ctx)
	allows := func(owner protocol.RoleIdentity) bool {
		return admission.AllowsReport(owner) && caller.AllowsReport(owner)
	}
	view, doneReading, err := b.observation(session)
	if err != nil {
		return protocol.ResultPage{}, err
	}
	defer doneReading()
	// Only scheduling-state selection runs under view.mu. Disk I/O, decoding and
	// pagination must not block cancellation or other workers' progress callbacks.
	view.mu.Lock()
	if q.Ref == "" {
		e := view.entries[q.ID]
		if e != nil && e.SessionID != session {
			view.mu.Unlock()
			return protocol.ResultPage{}, fmt.Errorf("task belongs to another session")
		}
		if e != nil && (q.AttemptID == "" || q.AttemptID == e.AttemptID) {
			if !allows(e.Owner) {
				view.mu.Unlock()
				return protocol.ResultPage{}, fmt.Errorf("task unavailable in the current role")
			}
			if backgroundstate.Pending(e.Status) {
				err := &protocol.ResultNotReadyError{Status: e.Status}
				view.mu.Unlock()
				return protocol.ResultPage{}, err
			}
			if e.ResultRef == "" {
				err := fmt.Errorf("background result was not committed: %s", e.Error)
				view.mu.Unlock()
				return protocol.ResultPage{}, err
			}
			if e.AttemptID == "" {
				view.mu.Unlock()
				return protocol.ResultPage{}, fmt.Errorf("background result receipt is missing its attempt identity")
			}
			q.Ref, q.AttemptID = e.ResultRef, e.AttemptID
		}
	}
	view.mu.Unlock()
	record, ref, err := b.results.Read(b.path(session), session, q)
	if err != nil {
		return protocol.ResultPage{}, err
	}
	if deleted := b.host.Storage.Deleted; deleted != nil && deleted(session, record.TaskID) {
		return protocol.ResultPage{}, protocol.ErrBackgroundResultNotFound
	}
	if !allows(record.Owner) {
		return protocol.ResultPage{}, fmt.Errorf("task unavailable in the current role")
	}
	if q.ID != "" && q.ID != record.TaskID || q.AttemptID != "" && q.AttemptID != record.AttemptID {
		return protocol.ResultPage{}, fmt.Errorf("result reference does not match this parent/task/attempt")
	}
	if err := ctx.Err(); err != nil {
		return protocol.ResultPage{}, err
	}
	page := protocol.ResultPage{ID: record.TaskID, AttemptID: record.AttemptID, Ref: ref, Status: record.Status, Isolation: record.Isolation}
	if review := record.Result.Review; review != nil {
		page.WorkspaceBase, page.SourceHead, page.WorkspaceKind = review.WorkspaceBase, review.SourceHead, review.WorkspaceKind
	}
	return q.Paginate(record.Text(), page)
}

// The mutable delivery projection is derived identically at commit and restart.
func applyBackgroundResult(task *backgroundstate.Task, record backgroundresult.Record, ref string) {
	task.ResultVersion = 1
	task.AttemptID = record.AttemptID
	if record.AttemptSeq > 0 {
		task.AttemptSeq = record.AttemptSeq
	}
	task.Status, task.Error, task.Isolation = record.Status, record.Error, record.Isolation
	task.ResultRef = ref
	task.Review, task.ReviewComplete = nil, false
	if review := record.Result.Review; review != nil {
		task.Review, task.ReviewComplete = backgroundresult.ReviewPreview(*review)
		task.Result, task.ResultTruncated = protocol.SubagentTextPreview(review.Summary, 1024), true
	} else {
		task.Result = backgroundresult.BoundedText(record.Result.Text)
		task.ResultTruncated = len(record.Result.Text) > backgroundresult.TextLimit
	}
}

// Only the recorded attempt may repair an unfinished receipt;
// another attempt's report can never certify completion or restart execution.
func (b *Service) recoverResult(task *backgroundstate.Task) error {
	if task.AttemptID == "" || !backgroundstate.Pending(task.Status) && task.ResultRef != "" {
		return nil
	}
	path := b.path(task.SessionID)
	if path == "" {
		return nil
	}
	record, ref, err := b.results.Read(path, task.SessionID, protocol.ResultQuery{ID: task.ID, AttemptID: task.AttemptID})
	if errors.Is(err, protocol.ErrBackgroundResultNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if record.Owner != task.Owner {
		return fmt.Errorf("background result owner does not match its admission")
	}
	applyBackgroundResult(task, record, ref)
	return nil
}

// Caller holds mutationMu and mu. Explicit deletion removes all attempts, while scheduler
// history eviction leaves records intact so issued evidence refs keep working.
func (b *Service) deleteResultsLocked(session, task string) error {
	b.mu.Unlock()
	err := b.results.Delete(b.path(session), session, task)
	b.mu.Lock()
	return err
}

var _ protocol.BackgroundResultReader = (*Service)(nil)

// Caller holds b.mu. Select reports and inventory from the same scheduler state.
func (b *Service) reviewLocked(sessionID, group string, ids []string, scope protocol.TaskRoleScope) backgroundresult.Notice {
	notice := backgroundresult.NewNotice(group)
	for _, id := range ids {
		task := b.entries[id]
		if task == nil || task.SessionID != sessionID || task.GroupID != group || !scope.AllowsReport(task.Owner) {
			continue
		}
		notice.AddResult(&task.Task)
	}
	for _, id := range b.order {
		task := b.entries[id]
		if task == nil || task.SessionID != sessionID || task.GroupID != group || !scope.AllowsReport(task.Owner) {
			continue
		}
		notice.AddTask(&task.Task)
	}
	return notice.Notice
}

func (e *backgroundEntry) review() scheduler.Review {
	if e == nil {
		return scheduler.Review{}
	}
	return scheduler.Review{Task: &e.Task, Running: e.cancel != nil, HasBudget: e.callBudget != nil}
}

func (b *Service) reviewIDsLocked(session string, scope protocol.TaskRoleScope) ([]string, string) {
	return scheduler.SelectReviews(b.order, func(id string) scheduler.Review { return b.entries[id].review() }, session, scope)
}
