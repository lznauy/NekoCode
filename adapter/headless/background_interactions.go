package headless

import (
	"context"
	"errors"
	"time"

	"nekocode/protocol"
	rt "nekocode/runtime"
)

type backgroundTaskReader interface {
	BackgroundTasks(string) ([]rt.BackgroundTask, error)
}

// Background workers outlive the foreground turn. Route their interactions
// independently, after checking the task belongs to this connection's session.
func (s *server) backgroundInteraction(ctx context.Context, event rt.Event) error {
	if event.SessionID != "" && event.SessionID != s.sessionID {
		return nil
	}
	switch event.Type {
	case rt.EventRunStarted:
		if s.active == nil && s.ownsCoordinatorRun(event.RunID, event.Source) {
			s.active = &turn{input: userInput{id: string(event.RunID)}, runID: event.RunID, started: event.Time,
				cancel: func() { _ = s.backend.CancelRun(context.Background(), event.RunID) }, tools: make(map[toolKey]*toolState), wireIDs: make(map[string]bool)}
			if s.active.started.IsZero() {
				s.active.started = time.Now()
			}
			if init := s.initFields(ctx); init != nil {
				init["nekocode_source"] = event.Source
				return s.sendTurn("system", init)
			}
		}
	case rt.EventApprovalResolved:
		if p, ok := event.Payload.(rt.ApprovalView); ok {
			return s.resolved("approval", p.ID)
		}
	case rt.EventQuestionResolved:
		if p, ok := event.Payload.(rt.QuestionView); ok {
			return s.resolved("question", p.ID)
		}
	case rt.EventApprovalRequested:
		p, ok := event.Payload.(rt.ApprovalView)
		if !ok || !s.ownsBackgroundTask(p.SubAgentID, p.SessionID, p.AttemptID) {
			return nil
		}
		return s.request(ctx, pendingRequest{runID: event.RunID, kind: "approval", id: p.ID, approval: &p, taskID: p.SubAgentID, attemptID: p.AttemptID, label: p.ToolName}, map[string]any{
			"subtype": "can_use_tool", "tool_name": p.ToolName, "tool_use_id": p.CallID, "input": p.Args,
			"nekocode_subagent_id": p.SubAgentID, "nekocode_approval": p.Approval, "nekocode_run_id": event.RunID,
		})
	case rt.EventQuestionRequested:
		p, ok := event.Payload.(rt.QuestionView)
		if !ok || !s.ownsBackgroundTask(p.SubAgentID, p.SessionID, p.AttemptID) {
			return nil
		}
		return s.request(ctx, pendingRequest{runID: event.RunID, kind: "question", id: p.ID, taskID: p.SubAgentID, attemptID: p.AttemptID, label: questionLabel(p)}, map[string]any{
			"subtype": "nekocode_question", "questions": p.Questions, "nekocode_subagent_id": p.SubAgentID, "nekocode_run_id": event.RunID,
		})
	}
	return nil
}

// Automatic review runs are root actors. Bind only host-recorded task-completion
// runs whose plan belongs to this connection's session, then use ordinary turn
// routing for their output, controls, cancellation and final result.
func (s *server) ownsCoordinatorRun(id rt.RunID, source rt.SourceRef) bool {
	if source.Kind != "task_completion" || id == "" || s.backend.CurrentSessionID() != s.sessionID {
		return false
	}
	reader, ok := s.backend.(interface {
		LookupRun(rt.RunID) (rt.RunSnapshot, bool)
	})
	if !ok {
		return false
	}
	run, ok := reader.LookupRun(id)
	if !ok || run.ID != id || run.SessionID != s.sessionID || run.Source != source {
		return false
	}
	return s.ownsTaskMatching(func(task *rt.BackgroundTask) bool {
		return task.GroupID == source.ID
	})
}

func (s *server) ownsBackgroundTask(id, sessionID, attemptID string) bool {
	if id == "" || (sessionID != "" && sessionID != s.sessionID) || s.backend.CurrentSessionID() != s.sessionID {
		return false
	}
	return s.ownsTaskMatching(func(task *rt.BackgroundTask) bool {
		return task.ID == id && (attemptID == "" || attemptID == task.AttemptID)
	})
}

func (s *server) ownsTaskMatching(match func(*rt.BackgroundTask) bool) bool {
	tasks, err := s.backgroundTasks()
	if err != nil {
		return false
	}
	for i := range tasks {
		if tasks[i].SessionID == s.sessionID && match(&tasks[i]) {
			return true
		}
	}
	return false
}

func (s *server) backgroundTasks() ([]rt.BackgroundTask, error) {
	source, ok := s.backend.(backgroundTaskReader)
	if !ok {
		return nil, nil
	}
	return source.BackgroundTasks(s.sessionID)
}

// A stream has one session binding. Keep it until its workers settle so future
// interaction events cannot be orphaned by switching away before they arrive.
func (s *server) backgroundSessionBusy() error {
	if len(s.pending) > 0 {
		return errors.New("answer pending interactions before changing sessions")
	}
	tasks, err := s.backgroundTasks()
	if err != nil {
		return err
	}
	for i := range tasks {
		if protocol.TaskActive(tasks[i].Status) {
			return errors.New("wait for background tasks to settle or cancel them before changing sessions")
		}
	}
	return nil
}
