package background

import (
	"context"
	"errors"
	"fmt"

	"nekocode/protocol"
	backgroundresult "nekocode/runtime/internal/background/result"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/scheduler"
)

// A host may implement Error using runtime queries. Render it once before
// taking either scheduler lock, including for coordinator notifications.
func hostDiagnostic(err error) string {
	if err == nil {
		return ""
	}
	return backgroundresult.BoundedText(fmt.Sprint(err))
}

// Cancellation wins until settlement begins. Even a worker that returns
// successfully cannot satisfy dependencies with unfinished work.
func terminalStatus(ctx context.Context, reported string, review *protocol.TaskReview, failed bool) string {
	if ctx.Err() != nil {
		return "interrupted"
	}
	if failed {
		return "failed"
	}
	switch reported {
	case "partial", "failed", "interrupted":
		return reported
	}
	if review != nil && len(review.Unfinished) > 0 {
		return "partial"
	}
	return "completed"
}

// Caller holds both locks. Setting settling freezes this attempt's callbacks.
// Keep the writer reservation, but let readers and other workers proceed while
// building the immutable result and its bounded receipt.
func (b *Service) settleWorkerLocked(ctx context.Context, e *backgroundEntry, result protocol.BackgroundResult, failed bool, diagnostic string) error {
	e.settling = true
	next := e.Task
	next.Status = terminalStatus(ctx, e.workerStatus, result.Review, failed)
	b.mu.Unlock()
	b.commitResult(ctx, &next, result, diagnostic)
	b.mu.Lock()
	if err := b.saveTaskLocked(e, next); err != nil {
		// A failed receipt write cannot change an already committed outcome.
		e.Task = next
		message := backgroundresult.BoundedText("Background result receipt persistence failed: " + err.Error())
		if e.Activity().DeliverySettled() {
			e.DeliveryError = message
		} else {
			e.FailDelivery(message)
		}
		b.markDirtyLocked(next.SessionID)
		return err
	}
	return nil
}

// Only the private receipt is mutated here. A rejected result contributes
// neither evidence nor a reference, even when the task resumed an older attempt.
func (b *Service) commitResult(ctx context.Context, task *backgroundstate.Task, result protocol.BackgroundResult, diagnostic string) {
	record := backgroundresult.Record{
		Owner: task.Owner, SessionID: task.SessionID, TaskID: task.ID,
		AttemptID: task.AttemptID, AttemptSeq: task.AttemptSeq,
		Status: task.Status, Isolation: task.Isolation, Result: result, Error: diagnostic,
	}
	ref, err := b.results.Write(b.path(task.SessionID), record)
	if err != nil {
		record.Status = terminalStatus(ctx, "", nil, true)
		record.Result = protocol.BackgroundResult{}
		message := "persist background result: " + err.Error()
		if diagnostic != "" {
			message += "\n" + diagnostic
		}
		record.Error = backgroundresult.BoundedText(message)
	}
	applyBackgroundResult(task, record, ref)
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
	if q.Ref == "" {
		if err := view.pinResultQuery(session, &q, allows); err != nil {
			return protocol.ResultPage{}, err
		}
	}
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

// Pin the current attempt under the state lock. Explicit historical attempts
// bypass the current receipt and are checked against their immutable record.
func (b *Service) pinResultQuery(session string, q *protocol.ResultQuery, allows func(protocol.RoleIdentity) bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[q.ID]
	if e == nil {
		return nil
	}
	if e.SessionID != session {
		return fmt.Errorf("task belongs to another session")
	}
	if q.AttemptID != "" && q.AttemptID != e.AttemptID {
		return nil
	}
	if !allows(e.Owner) {
		return fmt.Errorf("task unavailable in the current role")
	}
	if protocol.TaskActive(e.Status) {
		return &protocol.ResultNotReadyError{Status: e.Status}
	}
	if e.ResultRef == "" {
		return fmt.Errorf("background result was not committed: %s", e.Error)
	}
	if e.AttemptID == "" {
		return fmt.Errorf("background result receipt is missing its attempt identity")
	}
	q.Ref, q.AttemptID = e.ResultRef, e.AttemptID
	return nil
}

// The mutable delivery projection is derived identically at commit and restart.
func applyBackgroundResult(task *backgroundstate.Task, record backgroundresult.Record, ref string) {
	task.ResultVersion = 1
	task.AttemptID = record.AttemptID
	if record.AttemptSeq > 0 {
		task.AttemptSeq = record.AttemptSeq
	}
	task.Status, task.Error, task.Isolation = record.Status, record.Error, record.Isolation
	task.RecordIssues(backgroundstate.IssueDigest(record.Result.Review))
	task.ResultRef = ref
	task.Evidence = protocol.ReportedEvidence{}
	task.Review, task.ReviewComplete = nil, false
	if review := record.Result.Review; review != nil {
		task.Review, task.ReviewComplete = backgroundresult.ReviewPreview(*review)
		// A clipped preview may omit entire checks and file lists. Only
		// those receipts need totals from the original report.
		if !task.ReviewComplete {
			task.Evidence = review.EvidenceCounts()
		}
		task.Result, task.ResultTruncated = protocol.SubagentTextPreview(review.Summary, 1024), true
	} else {
		task.Result = backgroundresult.BoundedText(record.Result.Text)
		task.ResultTruncated = len(record.Result.Text) > backgroundresult.TextLimit
	}
}

// Only the recorded attempt may repair an unfinished receipt;
// another attempt's report can never certify completion or restart execution.
func (b *Service) recoverResult(task *backgroundstate.Task) error {
	if task.AttemptID == "" || !protocol.TaskActive(task.Status) && task.ResultRef != "" {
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

// Plan activity and notice inventory must see the same workers.
func (e *backgroundEntry) visibleInPlan(session, group string, scope protocol.TaskRoleScope) bool {
	return e != nil && e.SessionID == session && e.GroupID == group && scope.AllowsReport(e.Owner)
}

// Caller holds b.mu. Select reports and inventory from the same scheduler state.
func (b *Service) reviewLocked(sessionID, group string, ids []string, scope protocol.TaskRoleScope) backgroundresult.Notice {
	notice := backgroundresult.NewNotice(group)
	visible := func(id string) *backgroundstate.Task {
		e := b.entries[id]
		if !e.visibleInPlan(sessionID, group, scope) {
			return nil
		}
		return &e.Task
	}
	for _, id := range ids {
		if task := visible(id); task != nil {
			notice.AddResult(task)
		}
	}
	for _, id := range b.order {
		if task := visible(id); task != nil {
			notice.AddTask(task)
		}
	}
	return notice.Notice
}

func (e *backgroundEntry) review() scheduler.Review {
	if e == nil {
		return scheduler.Review{}
	}
	return scheduler.Review{Sequence: e.queueSequence, Task: &e.Task, Reserved: e.reservedLocked(), Budget: e.callBudget}
}

func (b *Service) reviewIDsLocked(session string, scope protocol.TaskRoleScope) ([]string, string) {
	return b.eligibleReviewsLocked(session, scope).Next()
}

func (b *Service) eligibleReviewsLocked(session string, scope protocol.TaskRoleScope) scheduler.ReviewQueue {
	return scheduler.EligibleReviews(b.order, func(id string) scheduler.Review { return b.entries[id].review() }, session, scope)
}
