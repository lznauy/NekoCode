package foreground

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
)

const metricsPublishInterval = 100 * time.Millisecond
const contextSampleInterval = time.Second

// Snapshots in this cache are immutable. Give direct callers a detached
// copy, and let the event bus clone the payload for each consumer.
type contextView struct {
	mu           sync.Mutex
	snapshot     *protocol.ContextSnapshot
	sampledAt    time.Time
	generation   uint64
	published    *protocol.ContextSnapshot
	publishedRun core.RunID
}

func cloneContext(snapshot protocol.ContextSnapshot) protocol.ContextSnapshot {
	snapshot.Segments = slices.Clone(snapshot.Segments)
	return snapshot
}

func (v *contextView) invalidate() {
	v.mu.Lock()
	v.snapshot = nil
	v.sampledAt = time.Time{}
	v.generation++
	v.mu.Unlock()
}

func (v *contextView) sample(read func() protocol.ContextSnapshot) *protocol.ContextSnapshot {
	v.mu.Lock()
	previous, generation := v.snapshot, v.generation
	if previous != nil && time.Since(v.sampledAt) < contextSampleInterval {
		v.mu.Unlock()
		return previous
	}
	v.mu.Unlock()

	// A host callback can reenter the runtime or invalidate this sample.
	fresh := cloneContext(read())
	v.mu.Lock()
	defer v.mu.Unlock()
	if generation != v.generation {
		return &fresh // for the original caller only
	}
	// Prefer the first completed read when several callers missed together.
	if previous == v.snapshot {
		v.snapshot = &fresh
		v.sampledAt = time.Now()
	}
	return v.snapshot
}

// acceptUpdate skips superseded reads and repeated samples for the same run.
func (v *contextView) acceptUpdate(runID core.RunID, snapshot *protocol.ContextSnapshot) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if snapshot != v.snapshot {
		return false
	}
	changed := v.publishedRun != runID || !reflect.DeepEqual(v.published, snapshot)
	v.publishedRun, v.published = runID, snapshot
	return changed
}

func (r *Runtime) Capabilities() core.CapabilityManifest {
	connectors := r.connectors.Available()
	return core.CapabilityManifest{
		Protocol:          core.ProtocolVersion,
		SubagentList:      r.services.Sessions.Subagents != nil,
		ShellProcessList:  r.services.Tools.ShellProcessPage != nil,
		ShellProcessStop:  r.services.Tools.StopShellProcess != nil,
		InteractionModes:  r.canSetInteractionMode(),
		Checkpoints:       r.services.Tools.Checkpoints != nil,
		Rewind:            r.services.Tools.Rewind != nil,
		ToolCatalog:       r.services.Tools.ToolNames != nil,
		Models:            r.services.Models.CurrentModel != nil,
		ModelCatalog:      r.services.Models.ModelOptions != nil,
		ModelSelection:    r.services.Models.SelectSessionModel != nil,
		PermissionControl: r.services.Permissions.SetFullAccess != nil,
		Sessions:          r.services.Sessions.ListSessions != nil,
		SessionMessages:   r.services.Sessions.SessionMessages != nil,
		SessionHistory:    r.services.Sessions.SessionMessagesPage != nil,
		SessionCreate:     r.services.Sessions.NewSession != nil,
		SessionResume:     r.services.Sessions.ResumeSession != nil,
		SessionRename:     r.services.Sessions.RenameSession != nil,
		Worktrees:         r.services.Commands.Worktree != nil && r.services.Sessions.CurrentSessionID != nil,
		SessionDelete:     r.services.Sessions.DeleteSession != nil,
		Commands:          r.services.Commands.ExecuteCommand != nil || connectors,
		CommandMenu:       r.services.Commands.CommandMenu != nil || connectors,
		Steering:          r.services.Commands.Steer != nil,
		Metrics:           r.services.Lifecycle.Metrics != nil,
		Context:           r.services.Context.ContextSnapshot != nil,
		Memory:            r.services.Context.MemoryView != nil,
		Extensions:        r.services.Skills.SkillManagementView != nil,
		Configuration:     r.services.Config.ConfigView != nil,
		Connectors:        connectors,
	}
}

func (r *Runtime) Status() core.RuntimeStatus {
	r.mu.Lock()
	state := core.RuntimeReady
	if r.closed {
		state = core.RuntimeClosed
	} else if r.turn.status != core.RunIdle || r.cancelMutation != nil || r.sessionRestoreFailed {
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

// Optional reads return the zero value when unavailable or closed. A host
// may call back into Runtime, so release the lifecycle lock before dispatch.
func readService[T any](r *Runtime, service func() T) (zero T) {
	if service == nil || r.isClosed() {
		return zero
	}
	return service()
}

func (r *Runtime) CurrentModel() api.ModelSelection {
	return readService(r, r.services.Models.CurrentModel)
}

// ToolNames reports the configured tool catalog without configuration secrets.
func (r *Runtime) ToolNames() []string {
	return readService(r, r.services.Tools.ToolNames)
}

// PermissionMode reports the permission mode ("manual"/"full"); "" when the
// runtime provides no permission service or is closed.
func (r *Runtime) PermissionMode() string {
	return readService(r, r.services.Permissions.PermissionMode)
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
	service := r.services.Context.ContextSnapshot
	if service == nil || r.isClosed() {
		return protocol.ContextSnapshot{}
	}
	return cloneContext(*r.contextView.sample(service))
}

func (r *Runtime) WorkspaceChanges() protocol.WorkspaceChanges {
	return readService(r, r.services.Context.WorkspaceChanges)
}

func (r *Runtime) MemoryView(scope api.MemoryScope) api.MemoryView {
	service := r.services.Context.MemoryView
	if r.isClosed() || service == nil {
		return api.MemoryView{}
	}
	return service(scope)
}

func (r *Runtime) SkillManagementView() api.SkillManagementView {
	return readService(r, r.services.Skills.SkillManagementView)
}

func (r *Runtime) ConfigView() api.ConfigView {
	return readService(r, r.services.Config.ConfigView)
}

func (r *Runtime) ResolveModelProfile(model api.ModelSpec) api.ModelProfile {
	service := r.services.Config.ResolveModelProfile
	if r.isClosed() || service == nil {
		return api.ModelProfile{}
	}
	return service(model)
}

// CurrentAssistantRole identifies the process role used for live replies.
func (r *Runtime) CurrentAssistantRole() (id, displayName string) {
	if source, ok := r.runner.(interface{ CurrentAssistantRole() (string, string) }); ok && !r.isClosed() {
		return source.CurrentAssistantRole()
	}
	return "", ""
}

func (r *Runtime) CurrentSessionID() string {
	return readService(r, r.services.Sessions.CurrentSessionID)
}

func (r *Runtime) ListSessions() []api.SessionMeta {
	return readService(r, r.services.Sessions.ListSessions)
}

func (r *Runtime) SessionMessages() []api.DisplayMessage {
	return readService(r, r.services.Sessions.SessionMessages)
}

// ReplayMessages returns chronological messages when the provider supports them.
func (r *Runtime) ReplayMessages() []api.DisplayMessage {
	if replay := r.services.Sessions.ReplayMessages; replay != nil {
		return readService(r, replay)
	}
	return r.SessionMessages()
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
	service := r.services.Context.ContextSnapshot
	if service == nil || r.isClosed() {
		return
	}
	snapshot := r.contextView.sample(service)
	if !r.contextView.acceptUpdate(runID, snapshot) {
		return
	}
	r.events.Publish(core.Event{
		RunID: runID, Type: core.EventContextUpdated, Source: core.SourceRef{Kind: "bot"},
		Payload: *snapshot,
	})
}

func (r *Runtime) recordStatus(event core.Event) {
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
	return r.LookupRun(r.currentRunID())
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
	var names []string
	for _, prefix := range []string{"/", "$"} {
		menu, ok := r.CommandMenu(context.Background(), prefix)
		if !ok {
			continue
		}
		for _, item := range menu.Items {
			if item.Value != "" {
				names = append(names, item.Value)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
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
	if ctx.Err() != nil || r.isClosed() {
		return api.CommandMenu{}, false
	}
	input = strings.TrimSpace(input)
	var menu api.CommandMenu
	var ok bool
	if service := r.services.Commands.CommandMenu; service != nil {
		menu, ok = service(ctx, input)
		if ctx.Err() != nil || r.isClosed() {
			return api.CommandMenu{}, false
		}
	}
	if input == "/" {
		return rootMenu(menu.Items, r.connectors.Available()), true
	}
	if ok {
		return menu, true
	}
	tail, recognized := r.connectors.Command(input)
	if !recognized {
		return api.CommandMenu{}, false
	}
	menu, ok = r.connectors.Menu(ctx, tail)
	if ctx.Err() != nil || r.isClosed() {
		return api.CommandMenu{}, false
	}
	return menu, ok
}

// Keep the first host row for a command, including a host-provided /im.
func rootMenu(items []protocol.CommandMenuItem, connectors bool) protocol.CommandMenu {
	menu := protocol.CommandMenu{Title: "Commands", Empty: "No commands available"}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if item.Value != "" && !seen[item.Value] {
			seen[item.Value] = true
			menu.Items = append(menu.Items, item)
		}
	}
	if connectors && !seen["/im"] {
		menu.Items = append(menu.Items, protocol.CommandMenuItem{Value: "/im", Label: "/im", Description: "Manage messaging channels"})
	}
	slices.SortFunc(menu.Items, func(a, b protocol.CommandMenuItem) int { return strings.Compare(a.Value, b.Value) })
	return menu
}

// Checkpoints returns structured rewind points and preserves lookup failures.
func (r *Runtime) Checkpoints() ([]protocol.CheckpointInfo, error) {
	service := r.services.Tools.Checkpoints
	if r.isClosed() {
		return nil, api.NewError(api.ErrorClosed, "checkpoints", "closed")
	}
	if service == nil {
		return nil, api.NewError(api.ErrorUnsupported, "checkpoints", "capability unavailable")
	}
	return service()
}

// PrepareSideQuestion holds session selection only while capturing evidence.
// Model I/O runs independently, even if a foreground turn is in progress.
func (r *Runtime) PrepareSideQuestion(sessionID, question string) (func(context.Context) (string, error), error) {
	if !r.mutationMu.TryLock() {
		return nil, api.NewError(api.ErrorBusy, "btw", "another operation is active")
	}
	defer r.mutationMu.Unlock()
	if err := r.ensureOpen(); err != nil {
		return nil, err
	}
	if err := r.checkDisplayedSession(&sessionID, "btw"); err != nil {
		return nil, err
	}
	source, ok := r.runner.(interface {
		PrepareSideQuestion(string) (func(context.Context) (string, error), error)
	})
	if !ok {
		return nil, api.NewError(api.ErrorUnsupported, "btw", "side questions unavailable")
	}
	return source.PrepareSideQuestion(question)
}
