package headless

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

type emptyParams struct{}

// decodeParams strictly decodes a control method's params JSON into T,
// rejecting any unknown fields so typos or unsupported parameters fail loudly.
func decodeParams[T any](raw json.RawMessage) (T, error) {
	var zero T
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return zero, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var out T
	if err := dec.Decode(&out); err != nil {
		return zero, fmt.Errorf("invalid params: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return zero, errors.New("invalid params")
	}
	return out, nil
}

func (s *server) manage(ctx context.Context, f frame) error {
	if f.Method == "server.info" {
		if _, err := decodeParams[emptyParams](f.Params); err != nil {
			return s.respond(f.RequestID, nil, err)
		}
		return s.respond(f.RequestID, s.metadata(ctx), nil)
	}
	if f.Method == "shutdown" {
		q, err := decodeParams[struct {
			Mode string `json:"mode"`
		}](f.Params)
		if err != nil {
			return s.respond(f.RequestID, nil, err)
		}
		return s.shutdownRequest(ctx, f.RequestID, q.Mode)
	}
	for _, op := range s.operations(s.manifest()) {
		if op.name != f.Method {
			continue
		}
		if op.idle {
			if err := s.idle(); err != nil {
				return s.respond(f.RequestID, nil, err)
			}
		}
		return op.run(ctx, f.RequestID, f.Params)
	}
	return s.respond(f.RequestID, nil, fmt.Errorf("unsupported method %q", f.Method))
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
	return s.respond(id, map[string]any{"state": "shutting_down", "cancelled_input_ids": cancelled}, nil)
}

type taskListParams struct {
	Kind          string `json:"kind"`
	SessionID     string `json:"session_id"`
	GroupID       string `json:"group_id"`
	AttentionOnly bool   `json:"attention_only"`
	Offset        int    `json:"offset"`
	Limit         int    `json:"limit"`
}

type taskCancelParams struct {
	SessionID string `json:"session_id"`
	TaskID    string `json:"task_id"`
}

func (s *server) listTasks(id string, tasks taskMethods, q taskListParams) error {
	if s.sessionID == "" || s.backend.CurrentSessionID() != s.sessionID || q.SessionID != "" && q.SessionID != s.sessionID {
		return s.respond(id, nil, errors.New("task session mismatch"))
	}
	if (q.GroupID != "" || q.AttentionOnly) && q.Kind != "worker" {
		return s.respond(id, nil, errors.New("task filters require worker tasks.list"))
	}
	page, err := s.taskPage(tasks, q.Kind, q.GroupID, q.AttentionOnly, q.Offset, q.Limit)
	return s.respond(id, page, err)
}

func (s *server) cancelTask(ctx context.Context, id string, tasks taskMethods, q taskCancelParams) error {
	if s.sessionID == "" || s.backend.CurrentSessionID() != s.sessionID || q.SessionID != "" && q.SessionID != s.sessionID {
		return s.respond(id, nil, errors.New("task session mismatch"))
	}
	if q.SessionID == "" {
		return s.respond(id, nil, errors.New("session_id required for cancellation"))
	}
	err := tasks.cancelTask(ctx, s.sessionID, q.TaskID)
	return s.respond(id, map[string]any{"task_id": q.TaskID, "stop_requested": err == nil}, err)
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
		body["input_id"] = s.active.input.id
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
