package foreground

import (
	"fmt"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/taskview"
)

func (r *Runtime) Subagents(filter api.SubagentFilter) (api.SubagentPage, error) {
	if filter.AllSessions {
		if filter.GroupID != "" {
			return api.SubagentPage{}, fmt.Errorf("group_id requires a single session")
		}
		return r.allSubagents(filter)
	}
	if filter.Offset < 0 || filter.Limit < 1 || filter.Limit > 1000 {
		return api.SubagentPage{}, fmt.Errorf("invalid subagent offset or limit")
	}
	return r.sessionSubagents(filter)
}

// Session selection calls the host, which can close the runtime. Check
// again before dispatching the read. Missing services never need selection.
func (r *Runtime) taskReadSession(id, operation, resource string, available bool) (string, error) {
	if id == "" && available {
		id = r.CurrentSessionID()
	}
	if r.isClosed() {
		return "", api.NewError(api.ErrorClosed, operation, "closed")
	}
	if !available {
		return "", fmt.Errorf("%s unavailable", resource)
	}
	return id, nil
}

// sessionSubagents projects one session from one storage read.
func (r *Runtime) sessionSubagents(filter api.SubagentFilter) (api.SubagentPage, error) {
	callback := r.services.Sessions.Subagents
	if filter.RoleScope != (protocol.TaskRoleScope{}) && r.services.Sessions.SubagentsForAuthorization != nil {
		callback = r.services.Sessions.SubagentsForAuthorization
	}
	var err error
	filter.SessionID, err = r.taskReadSession(filter.SessionID, "subagents", "subagent observation", callback != nil)
	if err != nil {
		return api.SubagentPage{}, err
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
	current := admissions()
	live := r.runs.Subagents(filter.SessionID, func(id string) bool {
		entry := current[id]
		return entry != nil && entry.AttemptID == ""
	})
	return taskview.Project(filter, items, live, current, r.services.Sessions.SubagentDeleted)
}

func (r *Runtime) SubagentHistory(sessionID, id string, before, limit int) (api.SubagentHistoryPage, error) {
	if id == "" || before < 0 || limit < 1 || limit > 1000 {
		return api.SubagentHistoryPage{}, fmt.Errorf("invalid subagent history cursor or limit")
	}
	callback := r.services.Sessions.SubagentHistory
	sessionID, err := r.taskReadSession(sessionID, "subagent_history", "subagent history", callback != nil)
	if err != nil {
		return api.SubagentHistoryPage{}, err
	}
	return callback(sessionID, id, before, limit)
}

func (r *Runtime) SubagentAttempts(sessionID, id string, before, limit int) (api.SubagentAttemptPage, error) {
	if id == "" || before < 0 || limit < 1 || limit > 1000 {
		return api.SubagentAttemptPage{}, fmt.Errorf("invalid subagent attempt cursor or limit")
	}
	callback := r.services.Sessions.SubagentAttempts
	sessionID, err := r.taskReadSession(sessionID, "subagent_attempts", "subagent attempts", callback != nil)
	if err != nil {
		return api.SubagentAttemptPage{}, err
	}
	return callback(sessionID, id, before, limit)
}

func (r *Runtime) SubagentToolOutput(sessionID, id string, sequence int, offset int64) (api.SubagentOutputPage, error) {
	if id == "" || sequence < 1 || sequence == int(^uint(0)>>1) || offset < 0 {
		return api.SubagentOutputPage{}, fmt.Errorf("invalid tool output cursor")
	}
	callback := r.services.Sessions.SubagentToolOutput
	sessionID, err := r.taskReadSession(sessionID, "subagent_output", "stored tool output", callback != nil)
	if err != nil {
		return api.SubagentOutputPage{}, err
	}
	return callback(sessionID, id, sequence, offset)
}

// SubagentObservationAvailable distinguishes optional application services
// from the Runtime's always-present Go methods.
func (r *Runtime) SubagentObservationAvailable() bool {
	return !r.isClosed() && r.services.Sessions.Subagents != nil && r.services.Sessions.SubagentHistory != nil
}
