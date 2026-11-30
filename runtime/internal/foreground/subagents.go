package foreground

import (
	"fmt"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/taskview"
)

type SubagentReader interface {
	Subagents(api.SubagentFilter) (api.SubagentPage, error)
	SubagentHistory(sessionID, id string, before, limit int) (api.SubagentHistoryPage, error)
}

var _ SubagentReader = (*Runtime)(nil)

func (r *Runtime) Subagents(filter api.SubagentFilter) (api.SubagentPage, error) {
	if filter.AllSessions {
		return r.allSubagents(filter)
	}
	if filter.Offset < 0 || filter.Limit < 1 || filter.Limit > 1000 {
		return api.SubagentPage{}, fmt.Errorf("invalid subagent offset or limit")
	}
	return r.sessionSubagents(filter)
}

// sessionSubagents projects one session from one storage read.
func (r *Runtime) sessionSubagents(filter api.SubagentFilter) (api.SubagentPage, error) {
	r.mu.Lock()
	callback, closed := r.services.Sessions.Subagents, r.closed
	if filter.RoleScope != (protocol.TaskRoleScope{}) && r.services.Sessions.SubagentsForAuthorization != nil {
		callback = r.services.Sessions.SubagentsForAuthorization
	}
	r.mu.Unlock()
	if closed {
		return api.SubagentPage{}, api.NewError(api.ErrorClosed, "subagents", "closed")
	}
	if callback == nil {
		return api.SubagentPage{}, fmt.Errorf("subagent observation unavailable")
	}
	if filter.SessionID == "" {
		filter.SessionID = r.CurrentSessionID()
	}
	admissions, doneReading, err := r.background.ObserveAdmissions(filter.SessionID)
	if err != nil {
		return api.SubagentPage{}, err
	}
	defer doneReading()
	items, err := callback(filter.SessionID)
	if err != nil {
		return api.SubagentPage{}, err
	}
	limit, foregroundWriter := r.backgroundScheduling()
	current := admissions(limit, foregroundWriter)
	live := r.runs.Subagents(filter.SessionID, func(id string) bool {
		entry, ok := current[id]
		return ok && entry.AttemptID == ""
	})
	return taskview.Project(filter, items, live, current, r.services.Sessions.SubagentDeleted)
}

func (r *Runtime) SubagentHistory(sessionID, id string, before, limit int) (api.SubagentHistoryPage, error) {
	if id == "" || before < 0 || limit < 1 || limit > 1000 {
		return api.SubagentHistoryPage{}, fmt.Errorf("invalid subagent history cursor or limit")
	}
	r.mu.Lock()
	callback, closed := r.services.Sessions.SubagentHistory, r.closed
	r.mu.Unlock()
	if closed {
		return api.SubagentHistoryPage{}, api.NewError(api.ErrorClosed, "subagent_history", "closed")
	}
	if callback == nil {
		return api.SubagentHistoryPage{}, fmt.Errorf("subagent history unavailable")
	}
	if sessionID == "" {
		sessionID = r.CurrentSessionID()
	}
	return callback(sessionID, id, before, limit)
}

// SubagentOutputReader pages the original artifact referenced by a committed
// tool result. No caller-supplied paths cross this boundary.
type SubagentAttemptReader interface {
	SubagentAttempts(sessionID, id string, before, limit int) (api.SubagentAttemptPage, error)
}

func (r *Runtime) SubagentAttempts(sessionID, id string, before, limit int) (api.SubagentAttemptPage, error) {
	if id == "" || before < 0 || limit < 1 || limit > 1000 {
		return api.SubagentAttemptPage{}, fmt.Errorf("invalid subagent attempt cursor or limit")
	}
	r.mu.Lock()
	callback, closed := r.services.Sessions.SubagentAttempts, r.closed
	r.mu.Unlock()
	if closed {
		return api.SubagentAttemptPage{}, api.NewError(api.ErrorClosed, "subagent_attempts", "closed")
	}
	if callback == nil {
		return api.SubagentAttemptPage{}, fmt.Errorf("subagent attempts unavailable")
	}
	if sessionID == "" {
		sessionID = r.CurrentSessionID()
	}
	return callback(sessionID, id, before, limit)
}

type SubagentOutputReader interface {
	SubagentToolOutput(sessionID, id string, sequence int, offset int64) (api.SubagentOutputPage, error)
}

func (r *Runtime) SubagentToolOutput(sessionID, id string, sequence int, offset int64) (api.SubagentOutputPage, error) {
	if id == "" || sequence < 1 || sequence == int(^uint(0)>>1) || offset < 0 {
		return api.SubagentOutputPage{}, fmt.Errorf("invalid tool output cursor")
	}
	r.mu.Lock()
	callback, closed := r.services.Sessions.SubagentToolOutput, r.closed
	r.mu.Unlock()
	if closed {
		return api.SubagentOutputPage{}, api.NewError(api.ErrorClosed, "subagent_output", "closed")
	}
	if callback == nil {
		return api.SubagentOutputPage{}, fmt.Errorf("stored tool output unavailable")
	}
	if sessionID == "" {
		sessionID = r.CurrentSessionID()
	}
	return callback(sessionID, id, sequence, offset)
}

// SubagentObservationAvailable distinguishes optional application services
// from the Runtime's always-present Go methods.
func (r *Runtime) SubagentObservationAvailable() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.closed && r.services.Sessions.Subagents != nil && r.services.Sessions.SubagentHistory != nil
}
