package foreground

import (
	"context"
	"fmt"
	"io"
	"slices"

	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

// DeleteSubagent pins foreground admission through the background storage commit.
func (r *Runtime) DeleteSubagent(ctx context.Context, parent, id string) error {
	if err := r.mutationMu.LockContext(ctx); err != nil {
		return err
	}
	defer r.mutationMu.Unlock()
	r.mu.Lock()
	closed, busy := r.closed, r.turn.status != core.RunIdle
	r.mu.Unlock()
	if closed {
		return api.NewError(api.ErrorClosed, "", "closed")
	}
	if busy {
		return fmt.Errorf("wait for the foreground turn before deleting task history")
	}
	return r.background.DeleteHistory(parent, id)
}

// ResumeBackgroundDemand pins session, mode and role until the receipt is queued.
func (r *Runtime) ResumeBackgroundDemand(ctx context.Context, sessionID string, id core.RunID) error {
	if err := r.mutationMu.LockContext(ctx); err != nil {
		return err
	}
	defer r.mutationMu.Unlock()
	if err := r.ensureOpen(); err != nil {
		return err
	}
	if sessionID != r.CurrentSessionID() || !r.superAgent() {
		return fmt.Errorf("select this session in Super Agent mode before resuming")
	}
	return r.background.ResumeDemand(ctx, sessionID, id, r.currentTaskRole())
}

func (r *Runtime) allSubagents(filter api.SubagentFilter) (api.SubagentPage, error) {
	if filter.Offset < 0 || filter.Offset > 100000 || filter.Limit < 1 || filter.Limit > 1000 {
		return api.SubagentPage{}, fmt.Errorf("invalid task page")
	}
	if err := r.ensureOpen(); err != nil {
		return api.SubagentPage{}, err
	}
	if r.services.Sessions.ListSessions == nil {
		return api.SubagentPage{}, fmt.Errorf("session catalog unavailable")
	}
	// Pages are grouped by parent. Read each parent once so concurrent task
	// updates cannot change the snapshot halfway through that parent's rows.
	var sessions []string
	for _, parent := range r.services.Sessions.ListSessions() {
		if parent.ID != "" {
			sessions = append(sessions, parent.ID)
		}
	}
	slices.Sort(sessions)
	items := make([]api.SubagentSummary, 0, filter.Limit)
	count := 0
	end := filter.Offset + filter.Limit
	for _, id := range slices.Compact(sessions) {
		local := filter
		local.AllSessions = false
		local.SessionID = id
		local.Offset = 0
		// After filling the page we still need each remaining session's total.
		local.Limit = max(1, end-count)
		page, err := r.sessionSubagents(local)
		if err != nil {
			return api.SubagentPage{}, err
		}
		start := max(0, filter.Offset-count)
		if count < end && start < len(page.Items) {
			items = append(items, page.Items[start:]...)
		}
		count += page.Total
	}
	if filter.Offset > count {
		return api.SubagentPage{}, fmt.Errorf("offset exceeds task count")
	}
	next := filter.Offset + len(items)
	return api.SubagentPage{Items: items, Total: count, NextOffset: next, HasMore: next < count}, nil
}

func (r *Runtime) SearchSubagentOutputs(ctx context.Context, parent, id, query string, after, limit int) (api.TaskSearchPage, error) {
	if err := r.ensureOpen(); err != nil {
		return api.TaskSearchPage{}, err
	}
	if r.services.Sessions.SearchSubagentOutputs == nil {
		return api.TaskSearchPage{}, fmt.Errorf("task output search unavailable")
	}
	return r.services.Sessions.SearchSubagentOutputs(ctx, parent, id, query, after, limit)
}
func (r *Runtime) ExportSubagentOutputs(ctx context.Context, parent, id string, w io.Writer) error {
	if err := r.ensureOpen(); err != nil {
		return err
	}
	if r.services.Sessions.ExportSubagentOutputs == nil {
		return fmt.Errorf("task output export unavailable")
	}
	return r.services.Sessions.ExportSubagentOutputs(ctx, parent, id, w)
}
