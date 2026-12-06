package foreground

import (
	"context"
	"reflect"
	"slices"
	"sort"
	"sync"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
)

const metricsPublishInterval = 100 * time.Millisecond
const contextSampleInterval = time.Second

type contextView struct {
	mu           sync.Mutex
	snapshot     protocol.ContextSnapshot
	sampledAt    time.Time
	generation   uint64
	published    protocol.ContextSnapshot
	publishedRun core.RunID
}

func cloneContext(snapshot protocol.ContextSnapshot) protocol.ContextSnapshot {
	snapshot.Segments = slices.Clone(snapshot.Segments)
	return snapshot
}

func (r *Runtime) invalidateContext() {
	r.contextView.mu.Lock()
	r.contextView.sampledAt = time.Time{}
	r.contextView.generation++
	r.contextView.mu.Unlock()
}

func (r *Runtime) Capabilities() core.CapabilityManifest {
	r.mu.Lock()
	hasCommands := r.services.Commands.ExecuteCommand != nil || r.commands.Available()
	r.mu.Unlock()
	return core.CapabilityManifest{
		InteractionModes: r.services.Modes.Set != nil,
		Checkpoints:      r.services.Tools.Checkpoints != nil,
		ModelCatalog:     r.services.Models.ModelOptions != nil,
		SessionHistory:   r.services.Sessions.SessionMessagesPage != nil,
		SessionCreate:    r.services.Sessions.NewSession != nil,
		SessionResume:    r.services.Sessions.ResumeSession != nil,
		SessionDelete:    r.services.Sessions.DeleteSession != nil,
		ToolCatalog:      r.services.Tools.ToolNames != nil, Rewind: r.services.Tools.Rewind != nil, ModelSelection: r.services.Models.SwitchSessionModel != nil, PermissionControl: r.services.Permissions.SetFullAccess != nil,
		Protocol: core.ProtocolVersion, Steering: r.services.Commands.Steer != nil,
		Commands: hasCommands,
		Metrics:  r.services.Lifecycle.Metrics != nil, Models: r.services.Models.CurrentModel != nil,
		Context: r.services.Context.ContextSnapshot != nil, Extensions: r.services.Skills.SkillManagementView != nil,
		Configuration: r.services.Config.ConfigView != nil, Sessions: r.services.Sessions.ListSessions != nil,
		Connectors: len(r.connectors.View().Connectors) > 0,
	}
}

func (r *Runtime) Status() core.RuntimeStatus {
	r.mu.Lock()
	state := core.RuntimeReady
	if r.closed {
		state = core.RuntimeClosed
	} else if r.turn.status != core.RunIdle || r.mutating || r.sessionRestoreFailed {
		state = core.RuntimeBusy
	}
	activeRun := r.turn.id
	if r.turn.status == core.RunIdle {
		activeRun = ""
	}
	runStatus := r.turn.status
	r.mu.Unlock()
	return core.RuntimeStatus{
		State: state, ActiveRun: activeRun, RunStatus: runStatus,
		Capabilities: r.Capabilities(),
	}
}

// Optional read models are queried directly through Runtime. Call
// Capabilities to discover availability; unavailable or closed capabilities
// return their zero value.
func (r *Runtime) CurrentModel() api.ModelSelection {
	r.mu.Lock()
	service, closed := r.services.Models.CurrentModel, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return api.ModelSelection{}
	}
	return service()
}

// ToolNames reports the configured tool catalog without configuration secrets.
func (r *Runtime) ToolNames() []string {
	r.mu.Lock()
	service, closed := r.services.Tools.ToolNames, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return nil
	}
	return service()
}

// PermissionMode reports the permission mode ("manual"/"full"); "" when the
// runtime provides no permission service or is closed.
func (r *Runtime) PermissionMode() string {
	r.mu.Lock()
	service, closed := r.services.Permissions.PermissionMode, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return ""
	}
	return service()
}

// ExecuteLocalCommand runs a during-task-safe command without a run
// lifecycle. Unlike StartRun it never checks the busy state: local commands
// do not touch run state by definition.
func (r *Runtime) ExecuteLocalCommand(ctx context.Context, input string) (string, protocol.LocalCommandResult) {
	r.mu.Lock()
	service, closed := r.services.Commands.ExecuteLocalCommand, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return "", protocol.LocalCommandNotCommand
	}
	if id := r.goalRunToPause(input); id != "" {
		result, err := r.CancelRunWithResult(ctx, id)
		if err != nil {
			return err.Error(), protocol.LocalCommandExecuted
		}
		if result.State == CancellationStarted {
			return "Pausing the active goal.", protocol.LocalCommandExecuted
		}
	}
	return service(ctx, input)
}

func (r *Runtime) goalRunToPause(input string) core.RunID {
	goals, ok := r.runner.(interface{ ActiveSessionGoal() bool })
	if !ok || !protocol.IsGoalPauseCommand(input) {
		return ""
	}
	r.mu.Lock()
	id, active := r.turn.id, r.turn.active()
	r.mu.Unlock()
	if active && goals.ActiveSessionGoal() {
		return id
	}
	return ""
}

// ExecuteInteractiveCommandIfCurrent also permits during-task commands.
// Cancellation waits outside the selection lock and targets the captured run.
func (r *Runtime) ExecuteInteractiveCommandIfCurrent(ctx context.Context, sessionID, input string) (string, protocol.LocalCommandResult, error) {
	if err := r.mutationMu.LockContext(ctx); err != nil {
		return "", protocol.LocalCommandNotCommand, err
	}
	if err := r.checkDisplayedSession(&sessionID, "local_command"); err != nil {
		r.mutationMu.Unlock()
		return "", protocol.LocalCommandNotCommand, err
	}
	if err := r.ensureOpen(); err != nil {
		r.mutationMu.Unlock()
		return "", protocol.LocalCommandNotCommand, err
	}
	service := r.services.Commands.ExecuteLocalCommand
	if service == nil {
		r.mutationMu.Unlock()
		return "", protocol.LocalCommandNotCommand, nil
	}
	if id := r.goalRunToPause(input); id != "" {
		r.mutationMu.Unlock()
		result, err := r.CancelRunWithResult(ctx, id)
		if err == nil && result.State != CancellationStarted {
			err = api.NewError(api.ErrorConflict, "local_command", "the goal run is no longer active")
		}
		if err != nil {
			return "", protocol.LocalCommandNotCommand, err
		}
		return "Pausing the active goal.", protocol.LocalCommandExecuted, nil
	}
	defer r.mutationMu.Unlock()
	out, status := service(ctx, input)
	return out, status, nil
}

func (r *Runtime) ContextSnapshot() protocol.ContextSnapshot {
	r.mu.Lock()
	service, closed := r.services.Context.ContextSnapshot, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return protocol.ContextSnapshot{}
	}
	r.contextView.mu.Lock()
	if !r.contextView.sampledAt.IsZero() && time.Since(r.contextView.sampledAt) < contextSampleInterval {
		snapshot := cloneContext(r.contextView.snapshot)
		r.contextView.mu.Unlock()
		return snapshot
	}
	generation := r.contextView.generation
	r.contextView.mu.Unlock()

	// Service callbacks may call back into Runtime. Never hold a Runtime-owned
	// lock across them; an invalidation during sampling prevents caching the
	// potentially stale result.
	fresh := cloneContext(service())
	r.contextView.mu.Lock()
	if r.contextView.generation == generation {
		if r.contextView.sampledAt.IsZero() || time.Since(r.contextView.sampledAt) >= contextSampleInterval {
			r.contextView.snapshot = fresh
			r.contextView.sampledAt = time.Now()
		}
		fresh = cloneContext(r.contextView.snapshot)
	}
	r.contextView.mu.Unlock()
	return fresh
}

func (r *Runtime) WorkspaceChanges() protocol.WorkspaceChanges {
	r.mu.Lock()
	service, closed := r.services.Context.WorkspaceChanges, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return protocol.WorkspaceChanges{}
	}
	return service()
}

func (r *Runtime) MemoryView(scope api.MemoryScope) api.MemoryView {
	r.mu.Lock()
	service, closed := r.services.Context.MemoryView, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return api.MemoryView{}
	}
	return service(scope)
}

func (r *Runtime) SkillManagementView() api.SkillManagementView {
	r.mu.Lock()
	service, closed := r.services.Skills.SkillManagementView, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return api.SkillManagementView{}
	}
	return service()
}

func (r *Runtime) ConfigView() api.ConfigView {
	r.mu.Lock()
	service, closed := r.services.Config.ConfigView, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return api.ConfigView{}
	}
	return service()
}

func (r *Runtime) ResolveModelProfile(model api.ModelSpec) api.ModelProfile {
	r.mu.Lock()
	service, closed := r.services.Config.ResolveModelProfile, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return api.ModelProfile{}
	}
	return service(model)
}

// CurrentAssistantRole identifies the process role used for live replies.
func (r *Runtime) CurrentAssistantRole() (id, displayName string) {
	if source, ok := r.runner.(interface{ CurrentAssistantRole() (string, string) }); ok {
		return source.CurrentAssistantRole()
	}
	return "", ""
}

func (r *Runtime) CurrentSessionID() string {
	r.mu.Lock()
	service, closed := r.services.Sessions.CurrentSessionID, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return ""
	}
	return service()
}

func (r *Runtime) ListSessions() []api.SessionMeta {
	r.mu.Lock()
	service, closed := r.services.Sessions.ListSessions, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return nil
	}
	return service()
}

func (r *Runtime) SessionMessages() []api.DisplayMessage {
	r.mu.Lock()
	service, closed := r.services.Sessions.SessionMessages, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return nil
	}
	return service()
}

// ReplayMessages returns chronological messages when the provider supports them.
func (r *Runtime) ReplayMessages() []api.DisplayMessage {
	r.mu.Lock()
	service, closed := r.services.Sessions.ReplayMessages, r.closed
	if service == nil {
		service = r.services.Sessions.SessionMessages
	}
	r.mu.Unlock()
	if closed || service == nil {
		return nil
	}
	return service()
}

func (r *Runtime) publishMetrics(runID core.RunID) {
	if r.services.Lifecycle.Metrics == nil {
		return
	}
	metrics := r.services.Lifecycle.Metrics()
	r.events.Publish(core.Event{
		RunID: runID, Type: core.EventMetricsUpdated, Source: core.SourceRef{Kind: "bot"},
		Payload: metrics,
	})
}

func (r *Runtime) startMetricsUpdates(runID core.RunID, lease *runcontrol.Lease) func() {
	if r.services.Lifecycle.Metrics == nil && r.services.Context.ContextSnapshot == nil {
		return func() {}
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	lease.Guard(func() { r.publishContext(runID) })
	go func() {
		defer close(done)
		ticker := time.NewTicker(metricsPublishInterval)
		defer ticker.Stop()
		contextTicker := time.NewTicker(contextSampleInterval)
		defer contextTicker.Stop()
		for {
			select {
			case <-ticker.C:
				if !lease.Guard(func() {
					r.publishMetrics(runID)
				}) {
					return
				}
			case <-contextTicker.C:
				if !lease.Guard(func() { r.publishContext(runID) }) {
					return
				}
			case <-stop:
				return
			}
		}
	}()
	return func() {
		close(stop)
		<-done
	}
}

// publishContext reports the context window composition for live observation.
// It is separate from Metrics because it is the one place segment breakdown
// (system/tools/memory/... ) is available.
func (r *Runtime) publishContext(runID core.RunID) {
	if r.services.Context.ContextSnapshot == nil {
		return
	}
	snapshot := r.ContextSnapshot()
	r.contextView.mu.Lock()
	if r.contextView.publishedRun == runID && reflect.DeepEqual(r.contextView.published, snapshot) {
		r.contextView.mu.Unlock()
		return
	}
	r.contextView.publishedRun, r.contextView.published = runID, cloneContext(snapshot)
	r.contextView.mu.Unlock()
	r.events.Publish(core.Event{
		RunID: runID, Type: core.EventContextUpdated, Source: core.SourceRef{Kind: "bot"},
		Payload: snapshot,
	})
}

// SessionSelectionSequence is the sequence of the last selection change. It
// stays stable across unrelated events, including after event history eviction.
func (r *Runtime) SessionSelectionSequence() uint64 {
	return r.sessionSelectionSequence.Load()
}

func (r *Runtime) recordStatus(event core.Event) {
	if event.Type == core.EventSessionChanged {
		if change, ok := event.Payload.(core.SessionPayload); ok && change.CurrentChanged {
			r.sessionSelectionSequence.Store(event.Sequence)
		}
		return
	}
	if event.Type != core.EventMetricsUpdated {
		return
	}
	metrics, ok := event.Payload.(protocol.Metrics)
	if !ok {
		return
	}
	r.mu.Lock()
	r.latestMetrics = metrics
	r.mu.Unlock()
}

func (r *Runtime) CurrentRun() (core.RunSnapshot, bool) {
	r.mu.Lock()
	id := r.turn.id
	r.mu.Unlock()
	if id != "" {
		return r.LookupRun(id)
	}
	return r.history.Current()
}

func (r *Runtime) LookupRun(id core.RunID) (core.RunSnapshot, bool) { return r.history.Lookup(id) }

func (r *Runtime) Runs(limit int) []core.RunSnapshot { return r.history.List(limit) }

// Metrics returns the live context usage snapshot when the host supplies a
// metrics service, falling back to the last observed event snapshot. The
// cached value alone can go stale across session switches (it would report
// the previous session's usage after session/load).
func (r *Runtime) Metrics() protocol.Metrics {
	r.mu.Lock()
	service, cached, closed := r.services.Lifecycle.Metrics, r.latestMetrics, r.closed
	r.mu.Unlock()
	if closed || service == nil {
		return cached
	}
	return service()
}

func (r *Runtime) CommandCatalog() []string {
	seen := make(map[string]bool)
	var names []string
	for _, prefix := range []string{"/", "$"} {
		menu, ok := r.CommandMenu(context.Background(), prefix)
		if !ok {
			continue
		}
		for _, item := range menu.Items {
			if item.Value == "" || seen[item.Value] {
				continue
			}
			seen[item.Value] = true
			names = append(names, item.Value)
		}
	}
	sort.Strings(names)
	return names
}

// CommandMenuIfCurrent reads choices for the displayed session under the same
// selection lock used by StartRunIfCurrent. Menus remain available during a run.
func (r *Runtime) CommandMenuIfCurrent(ctx context.Context, sessionID, input string) (api.CommandMenu, bool) {
	if err := r.mutationMu.LockContext(ctx); err != nil {
		return api.CommandMenu{}, false
	}
	defer r.mutationMu.Unlock()
	if r.CurrentSessionID() != sessionID {
		return api.CommandMenu{}, false
	}
	menu, ok := r.CommandMenu(ctx, input)
	// A scoped run can finish and restore the foreground session during discovery.
	if r.CurrentSessionID() != sessionID {
		return api.CommandMenu{}, false
	}
	return menu, ok
}

func (r *Runtime) CommandMenu(ctx context.Context, input string) (api.CommandMenu, bool) {
	if err := ctx.Err(); err != nil {
		return api.CommandMenu{}, false
	}
	r.mu.Lock()
	service, closed := r.services.Commands.CommandMenu, r.closed
	r.mu.Unlock()
	if closed {
		return api.CommandMenu{}, false
	}
	return r.commands.Menu(ctx, input, service, r.connectors)
}

// Checkpoints returns structured rewind points and preserves lookup failures.
func (r *Runtime) Checkpoints() ([]protocol.CheckpointInfo, error) {
	r.mu.Lock()
	service, closed := r.services.Tools.Checkpoints, r.closed
	r.mu.Unlock()
	if closed {
		return nil, api.NewError(api.ErrorClosed, "checkpoints", "closed")
	}
	if service == nil {
		return nil, api.NewError(api.ErrorUnsupported, "checkpoints", "capability unavailable")
	}
	return service()
}
