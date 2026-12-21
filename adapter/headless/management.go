package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	rt "nekocode/runtime"
)

func (s *server) idle() error {
	if s.active != nil || len(s.pendingTurns) != 0 || len(s.queue) != 0 {
		return errors.New("busy: wait for the active turn and input queue to settle")
	}
	if s.shuttingDown {
		return errors.New("connection is shutting down")
	}
	return nil
}

type managementRequest struct {
	Execute           bool    `json:"execute"`
	DiscardTarget     string  `json:"discard_target"`
	All               bool    `json:"all"`
	Cursor            string  `json:"cursor"`
	PatchID           string  `json:"patch_id"`
	Discard           bool    `json:"discard"`
	IncludeBackground bool    `json:"include_background"`
	AttentionOnly     bool    `json:"attention_only"`
	GroupID           string  `json:"group_id"`
	Kind              string  `json:"kind"`
	TaskID            string  `json:"task_id"`
	Model             string  `json:"model"`
	Name              *string `json:"name"`
	SessionID         string  `json:"session_id"`
	CheckpointID      string  `json:"checkpoint_id"`
	FullAccess        *bool   `json:"full_access"`
	Text              string  `json:"text"`
	Offset            int     `json:"offset"`
	Limit             int     `json:"limit"`
	Mode              string  `json:"mode"`
	State             string  `json:"state"`
	Source            string  `json:"source"`
	RunID             string  `json:"run_id"`
}

func (s *server) manage(ctx context.Context, f frame, method string) error {
	var request managementRequest
	if err := json.Unmarshal(f.Request, &request); err != nil {
		return s.respond(f.RequestID, nil, errors.New("invalid request fields"))
	}
	if method == "server.info" {
		return s.respond(f.RequestID, s.metadata(ctx), nil)
	}
	if method == "shutdown" {
		return s.shutdownRequest(ctx, f.RequestID, request.Mode)
	}
	for _, op := range s.operations(s.manifest()) {
		if op.name != method {
			continue
		}
		if op.idle {
			if err := s.idle(); err != nil {
				return s.respond(f.RequestID, nil, err)
			}
		}
		return op.run(ctx, f.RequestID, request)
	}
	return s.respond(f.RequestID, nil, fmt.Errorf("unsupported method %q", method))
}

func (s *server) shutdownRequest(ctx context.Context, id, mode string) error {
	if mode != "" && mode != "drain" && mode != "cancel" {
		return s.respond(id, nil, errors.New("shutdown mode must be drain or cancel"))
	}
	cancelled := []string{}
	if mode == "cancel" {
		if _, err := s.cancelCurrentTurn(ctx, true); err != nil {
			return s.respond(id, nil, err)
		}
		var err error
		cancelled, err = s.cancelQueuedTurns(ctx)
		if err != nil {
			return s.respond(id, nil, err)
		}
		s.cancelInteractions = true
		if err := s.rejectPending(ctx); err != nil {
			return err
		}
	}
	s.shuttingDown = true
	return s.respond(id, map[string]any{"state": "shutting_down", "cancelled_message_uuids": cancelled}, nil)
}

func (s *server) taskRequest(ctx context.Context, id string, tasks taskMethods, cancel bool, request managementRequest) error {
	if s.sessionID == "" || s.backend.CurrentSessionID() != s.sessionID || request.SessionID != "" && request.SessionID != s.sessionID {
		return s.respond(id, nil, errors.New("task session mismatch"))
	}
	if (request.GroupID != "" || request.AttentionOnly) && (cancel || request.Kind != "worker") {
		return s.respond(id, nil, errors.New("task filters require worker tasks.list"))
	}
	if cancel {
		if request.SessionID == "" {
			return s.respond(id, nil, errors.New("session_id required for cancellation"))
		}
		err := tasks.cancelTask(ctx, s.sessionID, request.TaskID)
		return s.respond(id, map[string]any{"task_id": request.TaskID, "stop_requested": err == nil}, err)
	}
	page, err := s.taskPage(tasks, request.Kind, request.GroupID, request.AttentionOnly, request.Offset, request.Limit)
	return s.respond(id, page, err)

}

func (s *server) contextSnapshot(reader contextReader, includeBackground bool) map[string]any {
	body := map[string]any{"session_id": s.sessionID, "context": reader.ContextSnapshot()}
	// A session that never dispatched a worker need not have a
	// background journal. Omit the count on unsupported or failed reads.
	if includeBackground && s.sessionID != "" {
		if source, ok := s.backend.(backgroundTaskReader); ok {
			if tasks, err := source.BackgroundTasks(s.sessionID); err == nil {
				body["background_task_count"] = len(tasks)
				body["background_settlement"] = rt.BackgroundSettlement(tasks)
				if controls, ok := s.backend.(taskScope); ok {
					scope := sync.OnceValue(controls.TaskControlScope)
					for _, task := range tasks {
						if task.AwaitingNotification() && !scope().AllowsReport(task.Owner) {
							body["background_role_mismatch"] = true
							break
						}
					}
				}
			}
		}
	}
	if s.callBudget != nil {
		body["execution_budget"] = s.callBudget.Snapshot()
	}
	if s.active != nil {
		body["run_id"] = s.active.runID
		body["user_message_uuid"] = s.active.input.id
	}
	return body

}

// Changing the selected session also updates the transport binding. A backend
// may have switched before reporting an error, so recheck the actual ID.
func (s *server) changeSession(id string, change func() (any, error)) error {
	if busy := s.backgroundSessionBusy(); busy != nil {
		return s.respond(id, nil, busy)
	}
	result, err := change()
	if err == nil || s.backend.CurrentSessionID() != s.sessionID {
		s.sessionID = s.backend.CurrentSessionID()
		if s.sessionID == "" {
			return errors.New("backend lost session binding")
		}
		if sendErr := s.send("system", map[string]any{"subtype": "session_changed", "session_id": s.sessionID}); sendErr != nil {
			return sendErr
		}
	}
	return s.respond(id, result, err)
}
