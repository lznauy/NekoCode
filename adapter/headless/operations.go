package headless

import (
	"context"
	"errors"
	"strings"

	"nekocode/agent/mode"
	rt "nekocode/runtime"
)

type interactionModes interface {
	InteractionMode() rt.InteractionMode
	SetInteractionModeIfCurrent(string, mode.ID) error
}

type operation struct {
	name string
	idle bool
	run  func(context.Context, string, managementRequest) error
}

// Discovery and execution use the same bindings. Check the current manifest
// on each request, since a session can change its available services.
func (s *server) operations(c rt.CapabilityManifest) []operation {
	var ops []operation
	active := func(name string, run func(context.Context, string, managementRequest) error) {
		ops = append(ops, operation{name: name, run: run})
	}
	idle := func(name string, run func(context.Context, string, managementRequest) error) {
		ops = append(ops, operation{name: name, run: run, idle: true})
	}
	active("interactions.pending", func(_ context.Context, id string, _ managementRequest) error {
		return s.respond(id, map[string]any{"session_id": s.sessionID, "items": s.pendingDecisions()}, nil)
	})
	if m, ok := s.backend.(rt.WorktreeManager); ok && c.Worktrees {
		for _, action := range []string{"list", "diff", "verify", "apply", "remove", "prune"} {
			idle("worktrees."+action, func(ctx context.Context, id string, q managementRequest) error {
				result, err := m.Worktree(ctx, rt.WorktreeRequest{Execute: q.Execute, DiscardTarget: q.DiscardTarget, Action: action, SessionID: q.SessionID, TaskID: q.TaskID, All: q.All, Cursor: q.Cursor, PatchID: q.PatchID, Discard: q.Discard})
				return s.respond(id, result, err)
			})
		}
	}
	tasks := s.taskMethods(c)
	if tasks.workers != nil || tasks.shell != nil {
		active("tasks.list", func(ctx context.Context, id string, q managementRequest) error {
			return s.taskRequest(ctx, id, tasks, false, q)
		})
	}
	if tasks.cancel != nil || tasks.stop != nil {
		active("tasks.cancel", func(ctx context.Context, id string, q managementRequest) error {
			return s.taskRequest(ctx, id, tasks, true, q)
		})
	}
	if m, ok := s.backend.(interface {
		ModelOptions() ([]rt.ModelOption, string)
	}); ok && c.ModelCatalog {
		active("models.list", func(_ context.Context, id string, _ managementRequest) error {
			models, current := m.ModelOptions()
			return s.respond(id, map[string]any{"models": models, "active": current}, nil)
		})
	}
	if m, ok := s.backend.(interface {
		SelectSessionModel(string, *string) (rt.ModelSelection, error)
	}); ok && c.ModelSelection {
		idle("model.set", func(_ context.Context, id string, q managementRequest) error {
			if strings.TrimSpace(q.Model) == "" {
				return s.respond(id, nil, errors.New("model is required"))
			}
			result, err := m.SelectSessionModel(q.Model, nil)
			return s.respond(id, result, err)
		})
	}
	if m, ok := s.backend.(interactionModes); ok && c.InteractionModes {
		idle("mode.set", func(_ context.Context, id string, q managementRequest) error {
			if q.SessionID == "" || q.SessionID != s.sessionID || q.Mode == "" {
				return s.respond(id, nil, errors.New("current session_id and mode are required"))
			}
			if err := m.SetInteractionModeIfCurrent(q.SessionID, mode.ID(q.Mode)); err != nil {
				return s.respond(id, nil, err)
			}
			return s.respond(id, m.InteractionMode(), nil)
		})
	}
	if m, ok := s.backend.(interface{ SetFullAccess(bool) error }); ok && c.PermissionControl {
		idle("permissions.set", func(_ context.Context, id string, q managementRequest) error {
			if q.FullAccess == nil {
				return s.respond(id, nil, errors.New("full_access boolean is required"))
			}
			err := m.SetFullAccess(*q.FullAccess)
			return s.respond(id, map[string]any{"permission_mode": s.backend.PermissionMode()}, err)
		})
	}
	if m, ok := s.backend.(interface{ ListSessions() []rt.SessionMeta }); ok && c.Sessions {
		active("sessions.list", func(_ context.Context, id string, _ managementRequest) error {
			return s.respond(id, map[string]any{"sessions": m.ListSessions()}, nil)
		})
	}
	if m, ok := s.backend.(interface {
		SessionMessagesPage(int, int) (rt.SessionMessagePage, error)
	}); ok && c.SessionHistory {
		idle("session.history", func(_ context.Context, id string, q managementRequest) error {
			if q.SessionID != "" && q.SessionID != s.sessionID {
				return s.respond(id, nil, errors.New("resume the requested session before reading its history"))
			}
			if q.Limit == 0 {
				q.Limit = 100
			}
			if q.Offset < 0 || q.Limit < 1 || q.Limit > 1000 {
				return s.respond(id, nil, errors.New("offset must be within history; limit must be 1..1000"))
			}
			page, err := m.SessionMessagesPage(q.Offset, q.Limit)
			return s.respond(id, map[string]any{"session_id": s.sessionID, "messages": page.Messages, "next_offset": page.NextOffset, "has_more": page.HasMore, "total": page.Total}, err)
		})
	}
	if c.SessionCreate {
		idle("session.new", func(_ context.Context, id string, _ managementRequest) error {
			return s.changeSession(id, func() (any, error) { return s.backend.NewSession() })
		})
	}
	if c.SessionResume {
		idle("session.resume", func(_ context.Context, id string, q managementRequest) error {
			return s.changeSession(id, func() (any, error) {
				if q.SessionID == "" {
					return nil, errors.New("session_id is required")
				}
				err := s.backend.ResumeSession(q.SessionID)
				return map[string]any{"session_id": s.backend.CurrentSessionID()}, err
			})
		})
	}
	if m, ok := s.backend.(interface{ RenameSession(string, string) error }); ok && c.SessionRename {
		idle("session.rename", func(_ context.Context, id string, q managementRequest) error {
			if q.SessionID == "" || q.Name == nil {
				return s.respond(id, nil, errors.New("session_id and name are required"))
			}
			name := strings.TrimSpace(*q.Name)
			err := m.RenameSession(q.SessionID, name)
			return s.respond(id, map[string]any{"session_id": q.SessionID, "name": name}, err)
		})
	}
	if m, ok := s.backend.(interface{ DeleteSession(string) error }); ok && c.SessionDelete {
		idle("session.delete", func(_ context.Context, id string, q managementRequest) error {
			if q.SessionID == "" || q.SessionID == s.sessionID {
				return s.respond(id, nil, errors.New("a non-current session_id is required"))
			}
			err := m.DeleteSession(q.SessionID)
			return s.respond(id, map[string]any{"deleted": q.SessionID}, err)
		})
	}
	if m, ok := s.backend.(interface{ SkillManagementView() rt.SkillManagementView }); ok && c.Extensions {
		active("extensions.list", func(_ context.Context, id string, _ managementRequest) error {
			return s.respond(id, extensionSummary(m.SkillManagementView()), nil)
		})
	}
	if m, ok := s.backend.(interface {
		Checkpoints() ([]rt.CheckpointInfo, error)
	}); ok && c.Checkpoints {
		idle("workspace.checkpoints", func(_ context.Context, id string, _ managementRequest) error {
			points, err := m.Checkpoints()
			if points == nil {
				points = []rt.CheckpointInfo{}
			}
			return s.respond(id, map[string]any{"session_id": s.sessionID, "checkpoints": points}, err)
		})
	}
	if m, ok := s.backend.(interface {
		Rewind(context.Context, string) (string, error)
		WorkspaceChanges() rt.WorkspaceChanges
	}); ok && c.Rewind {
		idle("workspace.rewind", func(ctx context.Context, id string, q managementRequest) error {
			if q.CheckpointID == "" {
				return s.respond(id, nil, errors.New("checkpoint_id is required"))
			}
			message, err := m.Rewind(ctx, q.CheckpointID)
			return s.respond(id, map[string]any{"message": message, "workspace": m.WorkspaceChanges()}, err)
		})
	}
	if m, ok := s.backend.(interface {
		SteerRun(context.Context, rt.RunID, rt.Input) error
	}); ok && c.Steering {
		active("run.steer", func(ctx context.Context, id string, q managementRequest) error {
			if s.active == nil {
				return s.respond(id, nil, errors.New("no active turn"))
			}
			if s.shuttingDown {
				return s.respond(id, nil, errors.New("connection is shutting down"))
			}
			if strings.TrimSpace(q.Text) == "" {
				return s.respond(id, nil, errors.New("text is required"))
			}
			err := m.SteerRun(ctx, s.active.runID, rt.Input{Source: rt.SourceRef{Kind: "headless", ID: id}, Text: q.Text})
			return s.respond(id, map[string]any{"run_id": s.active.runID, "accepted": err == nil}, err)
		})
	}
	if m, ok := s.backend.(contextReader); ok && c.Context {
		active("context.snapshot", func(_ context.Context, id string, q managementRequest) error {
			return s.respond(id, s.contextSnapshot(m, q.IncludeBackground), nil)
		})
	}
	if m, ok := s.backend.(interface{ ObservedOverview() rt.ObserveOverview }); ok {
		active("observe.overview", func(_ context.Context, id string, _ managementRequest) error {
			return s.respond(id, m.ObservedOverview(), nil)
		})
	}
	if m, ok := s.backend.(interface {
		ObservedRuns(rt.ObservedRunFilter) []rt.ObservedRunSummary
	}); ok {
		active("observe.runs", func(_ context.Context, id string, q managementRequest) error {
			return s.respond(id, map[string]any{"runs": m.ObservedRuns(rt.ObservedRunFilter{Limit: q.Limit, State: rt.ObservedRunState(q.State), Source: q.Source})}, nil)
		})
	}
	if m, ok := s.backend.(interface {
		ObservedRun(rt.RunID) (rt.ObservedRunDetail, bool)
	}); ok {
		active("observe.run", func(_ context.Context, id string, q managementRequest) error {
			if q.RunID == "" {
				return s.respond(id, nil, errors.New("run_id is required"))
			}
			detail, found := m.ObservedRun(rt.RunID(q.RunID))
			if !found {
				return s.respond(id, nil, errors.New("run not found"))
			}
			return s.respond(id, detail, nil)
		})
	}
	return ops
}
