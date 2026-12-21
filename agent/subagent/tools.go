package subagent

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"nekocode/agent/contextmgr"
	"nekocode/agent/internal/toolpolicy"
	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
	"nekocode/tools/execution"
	runner "nekocode/tools/executor"
)

func (e *Engine) newExecutor(cfg RunConfig) (*runner.Executor, func()) {
	executor := runner.NewExecutor(e.toolRegistry)
	executor.SetConfirmFn(cfg.ConfirmFn)
	if cfg.ConfigurePermissions != nil {
		cfg.ConfigurePermissions(executor)
	}
	toolpolicy.ObserveExecutor(executor, cfg.Policy, cfg.SubagentID)
	executor.SetPreviewDecisionFn(cfg.OnToolCall)

	toolState := executor.ExecutionState()
	if cfg.ToolState != nil {
		if cfg.ToolState.OutputStore != nil {
			if cfg.SubagentID != "" {
				toolState.OutputStore = cfg.ToolState.OutputStore.Child("subagents").Child(cfg.SubagentID)
			} else {
				toolState.OutputStore = cfg.ToolState.OutputStore.Child("agent-" + uuid.NewString())
			}
		}
		if !cfg.IsolatedWorkspace {
			toolState.FileCache.Seed(cfg.ToolState.FileCache)
			toolState.Checkpoints = cfg.ToolState.Checkpoints
		}
	}
	if cfg.ResumeContext != nil && cfg.SubagentID != "" && cfg.ToolState != nil && cfg.ToolState.OutputStore != nil {
		// Restore only exact, regular artifacts in this task's namespace. Other
		// persisted paths carry no authority, even when mentioned in history.
		base, baseErr := cfg.ToolState.OutputStore.Directory()
		base, resolveErr := filepath.EvalSymlinks(base)
		actorDir, actorErr := toolState.OutputStore.Directory()
		resolvedDir, dirErr := filepath.EvalSymlinks(actorDir)
		if baseErr == nil && resolveErr == nil && actorErr == nil && dirErr == nil && resolvedDir == filepath.Join(base, "subagents", cfg.SubagentID) {
			for _, msg := range cfg.ResumeContext.Messages {
				if msg.ToolOutput.Path != "" && toolState.OutputStore.CheckArtifact(msg.ToolOutput) == nil {
					_ = executor.AllowOutputFile(msg.ToolOutput.Path)
				}
			}
		}
	}
	return executor, func() {
		if !cfg.IsolatedWorkspace && cfg.ToolState != nil && cfg.ToolState.FileCache != nil {
			cfg.ToolState.FileCache.Merge(toolState.FileCache)
		}
	}
}

func (r *engineRun) executeToolBatch(calls []core.ToolCallItem) error {
	r.state.toolUseCount += len(calls)
	results := make([]core.ToolCallResult, len(calls))
	hints, terminal := r.checkToolBatch(calls, results)
	r.dispatchTools(calls, results)

	r.ctxMgr.AddToolResultsBatch(toolpolicy.Messages(calls, results, r.executor.AllowOutputFile))
	if r.cfg.StepCheckpoint > 0 {
		r.state.progress.observe(results)
	}
	if hint, _, _ := r.state.guidance.ObserveBatch(calls, results); hint != nil {
		hints = append(hints, *hint)
	}
	if len(hints) > 0 {
		r.ctxMgr.SetHints(policy.FormatHints(hints))
	}
	for i, result := range results {
		name, args := calls[i].Effective()
		r.recordModifiedFile(args, result)
		outcome := toolpolicy.Outcome(name, args, result)
		r.cfg.guard.RecordTool(outcome)
		if audit := r.cfg.Policy; audit != r.cfg.guard {
			audit.RecordAuditTool(outcome)
		}
	}
	return terminal
}

// Finish all checks before dispatch. A terminating hook blocks the whole
// batch, including calls that already passed their individual checks.
func (r *engineRun) checkToolBatch(calls []core.ToolCallItem, results []core.ToolCallResult) ([]policy.Hint, error) {
	registry := r.engine.toolRegistry
	profile := r.cfg.Profile
	allowed := workerTools(profile.Tools)
	names := make([]string, len(calls))
	for i, call := range calls {
		calls[i] = registry.EnrichCall(call)
		names[i], _ = calls[i].Effective()
	}
	r.log("tools: %v", names)

	var hints []policy.Hint
	for i, call := range calls {
		if !profileAllowsCall(allowed, call) {
			results[i] = core.NotExecuted(r.ctx, call, "profile", fmt.Sprintf("tool %q is disabled by sub-agent profile %q", names[i], profile.Name))
			continue
		}
		checkCtx := execution.WithExecutionState(r.ctx, r.executor.ExecutionState())
		decision := r.state.writeDrafts.Check(checkCtx, r.cfg.guard, registry.Workspace(), &calls[i])
		hints = append(hints, decision.Hints...)
		switch decision.Action {
		case policy.Terminate:
			err := fmt.Errorf("subagent stopped by hook: %s", decision.Reason)
			for j, c := range calls {
				results[j] = core.NotExecuted(r.ctx, c, "governance", err.Error())
			}
			return hints, err
		case policy.Reject:
			results[i] = core.NotExecuted(r.ctx, calls[i], "governance", decision.Reason)
		}
	}
	return hints, nil
}

func (r *engineRun) dispatchTools(calls []core.ToolCallItem, results []core.ToolCallResult) {
	reviewWaits := r.cfg.ForegroundInterval > 0 && !r.cfg.IsolatedWorkspace
	notify := r.cfg.OnToolCall
	// Keep the original indices across flushes. Only dispatched calls get
	// completion events, including calls refused inside the executor.
	dispatched := make([]int, 0, len(calls))
	var pending []core.ToolCallItem
	flush := func() {
		if len(pending) == 0 {
			return
		}
		indices := dispatched[len(dispatched)-len(pending):]
		for j, result := range r.executor.ExecuteBatch(r.ctx, pending) {
			i := indices[j]
			results[i] = result
			if reviewWaits {
				name, args := calls[i].Effective()
				r.state.processWait.observe(name, args, result)
			}
		}
		pending = pending[:0]
	}
	for i, call := range calls {
		name, args := call.Effective()
		// A sequential wait needs receipts from earlier calls in this message.
		if results[i].NonExecution.ID == "" && reviewWaits && isProcessWait(name, args) {
			flush()
			process, _ := r.engine.toolRegistry.Get(name)
			if r.state.processWait.deferWait(name, args, process, r.cfg.SubagentID) {
				results[i] = core.NotExecuted(r.ctx, call, "dispatch", r.state.processWait.description())
			}
		}
		r.phase("Running " + name)
		blocked := results[i].NonExecution.ID != ""
		if notify != nil {
			notify(toolpolicy.StartEvent(call, i, "", results[i]))
		}
		if !blocked {
			dispatched = append(dispatched, i)
			pending = append(pending, call)
		}
	}
	flush()

	toolpolicy.EmitResults(calls, results, dispatched, notify)
}

// Apply the same exclusions to advertised tools and resolved targets.
// The handoff tool has its own schema and never dispatches through a proxy.
func workerTools(names []string) map[string]bool {
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		switch name {
		case taskToolName, "task_batch", "compose", submitResultToolName:
			continue
		}
		allowed[name] = true
	}
	return allowed
}

func profileAllowsCall(allowed map[string]bool, call core.ToolCallItem) bool {
	name, _ := call.Effective()
	if call.Name == submitResultToolName {
		return name == call.Name
	}
	return allowed[call.Name] && allowed[name]
}

func (e *Engine) filteredToolDefs(allowed []string) []types.ToolDef {
	all := e.toolRegistry.Descriptors()
	set := workerTools(allowed)
	var filtered []core.Descriptor
	for _, d := range all {
		if set[d.Name] {
			filtered = append(filtered, d)
		}
	}
	return core.ToToolDefs(filtered)
}

func (r *engineRun) rejectToolBatch(calls []core.ToolCallItem, reason string) {
	messages := make([]contextmgr.ToolResultMsg, len(calls))
	for i, call := range calls {
		call = r.engine.toolRegistry.EnrichCall(call)
		result := core.NotExecuted(r.ctx, call, "completion_protocol", reason)
		// A rejected handoff may contain a private draft. Omit its arguments.
		messages[i] = toolpolicy.Message(result)
		if r.cfg.OnToolCall != nil {
			r.cfg.OnToolCall(protocol.StepEvent{
				Action: protocol.StepActionToolBlocked, ToolBatchIndex: i, CallID: result.ID, ToolName: result.Name,
				Output: reason, IsError: true, NonExecution: result.NonExecution,
			})
		}
	}
	r.ctxMgr.AddToolResultsBatch(messages)
}

func (r *engineRun) recordModifiedFile(args map[string]any, result core.ToolCallResult) {
	if r.cfg.IsolatedWorkspace || result.Error != "" || !result.Evidence.FileChanged {
		return
	}
	raw, _ := args["path"].(string)
	if raw == "" {
		raw, _ = args["file_path"].(string)
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	display := filepath.Clean(raw)
	if ws := r.engine.toolRegistry.Workspace(); ws != nil && filepath.IsAbs(display) {
		if rel, err := filepath.Rel(ws.Primary(), display); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			display = filepath.ToSlash(rel)
		}
	} else {
		display = filepath.ToSlash(display)
	}
	if r.state.modifiedSeen == nil {
		r.state.modifiedSeen = make(map[string]bool)
	}
	if r.state.modifiedSeen[display] {
		return
	}
	r.state.modifiedSeen[display] = true
	r.state.modifiedFiles = append(r.state.modifiedFiles, display)
}

func (r *engineRun) appendSharedModifiedFiles(res *Result) {
	if r.cfg.IsolatedWorkspace || res == nil || len(r.state.modifiedFiles) == 0 {
		return
	}
	const maxShown = 16
	shown := r.state.modifiedFiles
	extra := 0
	if len(shown) > maxShown {
		extra = len(shown) - maxShown
		shown = shown[:maxShown]
	}
	note := "[Workspace files modified: " + strings.Join(shown, ", ")
	if extra > 0 {
		note += fmt.Sprintf(" (+%d more)", extra)
	}
	note += "]"
	if strings.TrimSpace(res.Content) == "" {
		res.Content = note
	} else {
		res.Content = strings.TrimRight(res.Content, "\n") + "\n" + note
	}
}
