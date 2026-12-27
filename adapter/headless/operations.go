package headless

import (
	"context"
	"encoding/json"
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
	run  func(context.Context, string, json.RawMessage) error
}

func handleTyped[T any](s *server, fn func(context.Context, string, T) error) func(context.Context, string, json.RawMessage) error {
	return func(ctx context.Context, id string, raw json.RawMessage) error {
		q, err := decodeParams[T](raw)
		if err != nil {
			return s.respond(id, nil, err)
		}
		return fn(ctx, id, q)
	}
}

// Discovery and execution use the same bindings. Check the current manifest
// on each request, since a session can change its available services.
func (s *server) operations(c rt.CapabilityManifest) []operation {
	var ops []operation
	active := func(name string, run func(context.Context, string, json.RawMessage) error) {
		ops = append(ops, operation{name: name, run: run})
	}
	idle := func(name string, run func(context.Context, string, json.RawMessage) error) {
		ops = append(ops, operation{name: name, run: run, idle: true})
	}
	active("interactions.pending", handleTyped(s, func(_ context.Context, id string, _ emptyParams) error {
		return s.respond(id, map[string]any{"session_id": s.sessionID, "items": s.pendingDecisions()}, nil)
	}))
	if m, ok := s.backend.(rt.WorktreeManager); ok && c.Worktrees {
		idle("worktrees.list", handleTyped(s, func(ctx context.Context, id string, q struct {
			SessionID string `json:"session_id"`
			All       bool   `json:"all"`
		}) error {
			result, err := m.Worktree(ctx, rt.WorktreeRequest{Action: "list", SessionID: q.SessionID, All: q.All})
			return s.respond(id, result, err)
		}))
		idle("worktrees.diff", handleTyped(s, func(ctx context.Context, id string, q struct {
			SessionID string `json:"session_id"`
			TaskID    string `json:"task_id"`
			Cursor    string `json:"cursor"`
		}) error {
			result, err := m.Worktree(ctx, rt.WorktreeRequest{Action: "diff", SessionID: q.SessionID, TaskID: q.TaskID, Cursor: q.Cursor})
			return s.respond(id, result, err)
		}))
		idle("worktrees.verify", handleTyped(s, func(ctx context.Context, id string, q struct {
			SessionID string `json:"session_id"`
			TaskID    string `json:"task_id"`
		}) error {
			result, err := m.Worktree(ctx, rt.WorktreeRequest{Action: "verify", SessionID: q.SessionID, TaskID: q.TaskID})
			return s.respond(id, result, err)
		}))
		idle("worktrees.apply", handleTyped(s, func(ctx context.Context, id string, q struct {
			SessionID string `json:"session_id"`
			TaskID    string `json:"task_id"`
			PatchID   string `json:"patch_id"`
		}) error {
			result, err := m.Worktree(ctx, rt.WorktreeRequest{Action: "apply", SessionID: q.SessionID, TaskID: q.TaskID, PatchID: q.PatchID})
			return s.respond(id, result, err)
		}))
		idle("worktrees.remove", handleTyped(s, func(ctx context.Context, id string, q struct {
			SessionID string `json:"session_id"`
			TaskID    string `json:"task_id"`
			Discard   bool   `json:"discard"`
		}) error {
			result, err := m.Worktree(ctx, rt.WorktreeRequest{Action: "remove", SessionID: q.SessionID, TaskID: q.TaskID, Discard: q.Discard})
			return s.respond(id, result, err)
		}))
		idle("worktrees.prune", handleTyped(s, func(ctx context.Context, id string, q struct {
			SessionID     string `json:"session_id"`
			Execute       bool   `json:"execute"`
			DiscardTarget string `json:"discard_target"`
		}) error {
			result, err := m.Worktree(ctx, rt.WorktreeRequest{Action: "prune", SessionID: q.SessionID, Execute: q.Execute, DiscardTarget: q.DiscardTarget})
			return s.respond(id, result, err)
		}))
	}
	tasks := s.taskMethods(c)
	if tasks.workers != nil || tasks.shell != nil {
		active("tasks.list", handleTyped(s, func(_ context.Context, id string, q taskListParams) error {
			return s.listTasks(id, tasks, q)
		}))
	}
	if tasks.cancel != nil || tasks.stop != nil {
		active("tasks.cancel", handleTyped(s, func(ctx context.Context, id string, q taskCancelParams) error {
			return s.cancelTask(ctx, id, tasks, q)
		}))
	}
	if m, ok := s.backend.(interface {
		ModelOptions() ([]rt.ModelOption, string)
	}); ok && c.ModelCatalog {
		active("models.list", handleTyped(s, func(_ context.Context, id string, _ emptyParams) error {
			models, current := m.ModelOptions()
			return s.respond(id, map[string]any{"models": models, "active": current}, nil)
		}))
	}
	if m, ok := s.backend.(interface {
		SelectSessionModel(string, *string) (rt.ModelSelection, error)
	}); ok && c.ModelSelection {
		idle("model.set", handleTyped(s, func(_ context.Context, id string, q struct {
			Model           *string `json:"model"`
			ReasoningEffort *string `json:"reasoning_effort"`
		}) error {
			if q.Model == nil && q.ReasoningEffort == nil {
				return s.respond(id, nil, errors.New("model or reasoning_effort is required"))
			}
			var modelName string
			if q.Model != nil {
				modelName = strings.TrimSpace(*q.Model)
				if modelName == "" {
					modelName = rt.SessionDefaultModel
				}
			}
			var effort *string
			if q.ReasoningEffort != nil {
				raw := strings.TrimSpace(*q.ReasoningEffort)
				switch strings.ToLower(raw) {
				case "":
					v := rt.SessionDefaultEffort
					effort = &v
				case "auto":
					v := ""
					effort = &v
				case rt.SessionDefaultEffort:
					return s.respond(id, nil, errors.New(`unsupported reasoning effort "default" (use empty string to reset to default)`))
				default:
					effort = &raw
				}
			}
			result, err := m.SelectSessionModel(modelName, effort)
			return s.respond(id, result, err)
		}))
	}
	if m, ok := s.backend.(interactionModes); ok && c.InteractionModes {
		idle("mode.set", handleTyped(s, func(_ context.Context, id string, q struct {
			SessionID string `json:"session_id"`
			Mode      string `json:"mode"`
		}) error {
			if q.SessionID == "" || q.SessionID != s.sessionID || q.Mode == "" {
				return s.respond(id, nil, errors.New("current session_id and mode are required"))
			}
			if err := m.SetInteractionModeIfCurrent(q.SessionID, mode.ID(q.Mode)); err != nil {
				return s.respond(id, nil, err)
			}
			return s.respond(id, m.InteractionMode(), nil)
		}))
	}
	if m, ok := s.backend.(interface{ SetFullAccess(bool) error }); ok && c.PermissionControl {
		idle("permissions.set", handleTyped(s, func(_ context.Context, id string, q struct {
			FullAccess *bool `json:"full_access"`
		}) error {
			if q.FullAccess == nil {
				return s.respond(id, nil, errors.New("full_access boolean is required"))
			}
			err := m.SetFullAccess(*q.FullAccess)
			return s.respond(id, map[string]any{"permission_mode": s.backend.PermissionMode()}, err)
		}))
	}
	if m, ok := s.backend.(interface{ ListSessions() []rt.SessionMeta }); ok && c.Sessions {
		active("sessions.list", handleTyped(s, func(_ context.Context, id string, _ emptyParams) error {
			return s.respond(id, map[string]any{"sessions": m.ListSessions()}, nil)
		}))
	}
	if m, ok := s.backend.(interface {
		SessionMessagesPage(int, int) (rt.SessionMessagePage, error)
	}); ok && c.SessionHistory {
		idle("session.history", handleTyped(s, func(_ context.Context, id string, q struct {
			SessionID string `json:"session_id"`
			Offset    int    `json:"offset"`
			Limit     int    `json:"limit"`
		}) error {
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
		}))
	}
	if c.SessionCreate {
		idle("session.new", handleTyped(s, func(_ context.Context, id string, _ emptyParams) error {
			return s.changeSession(id, func() (any, error) { return s.backend.NewSession() })
		}))
	}
	if c.SessionResume {
		idle("session.resume", handleTyped(s, func(_ context.Context, id string, q struct {
			SessionID string `json:"session_id"`
		}) error {
			return s.changeSession(id, func() (any, error) {
				if q.SessionID == "" {
					return nil, errors.New("session_id is required")
				}
				err := s.backend.ResumeSession(q.SessionID)
				return map[string]any{"session_id": s.backend.CurrentSessionID()}, err
			})
		}))
	}
	if m, ok := s.backend.(interface{ RenameSession(string, string) error }); ok && c.SessionRename {
		idle("session.rename", handleTyped(s, func(_ context.Context, id string, q struct {
			SessionID string  `json:"session_id"`
			Name      *string `json:"name"`
		}) error {
			if q.SessionID == "" || q.Name == nil {
				return s.respond(id, nil, errors.New("session_id and name are required"))
			}
			name := strings.TrimSpace(*q.Name)
			err := m.RenameSession(q.SessionID, name)
			return s.respond(id, map[string]any{"session_id": q.SessionID, "name": name}, err)
		}))
	}
	if m, ok := s.backend.(interface{ DeleteSession(string) error }); ok && c.SessionDelete {
		idle("session.delete", handleTyped(s, func(_ context.Context, id string, q struct {
			SessionID string `json:"session_id"`
		}) error {
			if q.SessionID == "" || q.SessionID == s.sessionID {
				return s.respond(id, nil, errors.New("a non-current session_id is required"))
			}
			err := m.DeleteSession(q.SessionID)
			return s.respond(id, map[string]any{"deleted": q.SessionID}, err)
		}))
	}
	if m, ok := s.backend.(interface{ SkillManagementView() rt.SkillManagementView }); ok && c.Extensions {
		active("extensions.list", handleTyped(s, func(_ context.Context, id string, _ emptyParams) error {
			return s.respond(id, extensionSummary(m.SkillManagementView()), nil)
		}))
	}
	if m, ok := s.backend.(interface {
		Checkpoints() ([]rt.CheckpointInfo, error)
	}); ok && c.Checkpoints {
		idle("workspace.checkpoints", handleTyped(s, func(_ context.Context, id string, _ emptyParams) error {
			points, err := m.Checkpoints()
			if points == nil {
				points = []rt.CheckpointInfo{}
			}
			return s.respond(id, map[string]any{"session_id": s.sessionID, "checkpoints": points}, err)
		}))
	}
	if m, ok := s.backend.(interface {
		Rewind(context.Context, string) (string, error)
		WorkspaceChanges() rt.WorkspaceChanges
	}); ok && c.Rewind {
		idle("workspace.rewind", handleTyped(s, func(ctx context.Context, id string, q struct {
			CheckpointID string `json:"checkpoint_id"`
		}) error {
			if q.CheckpointID == "" {
				return s.respond(id, nil, errors.New("checkpoint_id is required"))
			}
			message, err := m.Rewind(ctx, q.CheckpointID)
			return s.respond(id, map[string]any{"message": message, "workspace": m.WorkspaceChanges()}, err)
		}))
	}
	if m, ok := s.backend.(interface {
		SteerRun(context.Context, rt.RunID, rt.Input) error
	}); ok && c.Steering {
		active("run.steer", handleTyped(s, func(ctx context.Context, id string, q struct {
			Text string `json:"text"`
		}) error {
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
		}))
	}
	if m, ok := s.backend.(contextReader); ok && c.Context {
		active("context.snapshot", handleTyped(s, func(_ context.Context, id string, q struct {
			IncludeBackground bool `json:"include_background"`
		}) error {
			return s.respond(id, s.contextSnapshot(m, q.IncludeBackground), nil)
		}))
	}
	if m, ok := s.backend.(interface{ ObservedOverview() rt.ObserveOverview }); ok {
		active("observe.overview", handleTyped(s, func(_ context.Context, id string, _ emptyParams) error {
			return s.respond(id, m.ObservedOverview(), nil)
		}))
	}
	if m, ok := s.backend.(interface {
		ObservedRuns(rt.ObservedRunFilter) []rt.ObservedRunSummary
	}); ok {
		active("observe.runs", handleTyped(s, func(_ context.Context, id string, q struct {
			Limit  int    `json:"limit"`
			State  string `json:"state"`
			Source string `json:"source"`
		}) error {
			return s.respond(id, map[string]any{"runs": m.ObservedRuns(rt.ObservedRunFilter{Limit: q.Limit, State: rt.ObservedRunState(q.State), Source: q.Source})}, nil)
		}))
	}
	if m, ok := s.backend.(interface {
		ObservedRun(rt.RunID) (rt.ObservedRunDetail, bool)
	}); ok {
		active("observe.run", handleTyped(s, func(_ context.Context, id string, q struct {
			RunID string `json:"run_id"`
		}) error {
			if q.RunID == "" {
				return s.respond(id, nil, errors.New("run_id is required"))
			}
			detail, found := m.ObservedRun(rt.RunID(q.RunID))
			if !found {
				return s.respond(id, nil, errors.New("run not found"))
			}
			return s.respond(id, detail, nil)
		}))
	}
	return ops
}
