package agent

import (
	"context"
	"sync"

	"nekocode/agent/internal/toolpolicy"
	"nekocode/agent/policy"
	"nekocode/internal/i18n"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
	"nekocode/tools/execution"
	"nekocode/tools/executor"
	"nekocode/tools/taskbridge"
)

// toolRunner orchestrates tool execution within a turn: filtering, execution,
// result feedback, and post-tool hooks.
type toolRunner struct {
	agent    *Agent
	reserved sync.Map // queued and running task IDs, released by terminal callbacks
}

func newToolRunner(agent *Agent) *toolRunner {
	return &toolRunner{agent: agent}
}

func (r *toolRunner) executeAndFeedback(calls []core.ToolCallItem, textContent string, callback RunCallback) bool {
	if textContent != "" && callback != nil {
		callback(protocol.StepEvent{Action: protocol.StepActionThink, Output: textContent})
	}

	a := r.agent
	filtered, results, policyResults := r.dispatchToolCalls(a.getCtx(), calls, callback)
	toolpolicy.EmitResults(calls, results, filtered.AllowedIdx, callback)
	r.agent.deps.ctxMgr.AddToolResultsBatch(toolpolicy.Messages(calls, results, r.agent.deps.toolExecutor.AllowOutputFile))
	r.agent.run.pendingHints = append(r.agent.run.pendingHints, filtered.PreToolHints...)
	r.agent.run.hasToolResults = true

	hint, taskID, requireComplete := a.run.guidance.ObserveBatch(calls, results)
	a.injectHint(hint)
	r.agent.run.observeDelivery(results)
	r.agent.observeTodoProgress(results)

	if r.agent.run.hookStopped || r.applyPolicyResults(policyResults) {
		return true
	}
	if taskID != "" && a.canYieldToBackground(taskID, requireComplete) {
		message := i18n.FromContext(a.getCtx(), i18n.Chinese).Text("后台任务已派发，正在等待完成通知。", "Background work dispatched. Waiting for the completion notice.")
		return a.turnRunner.handleText(&reasoningResult{Action: actionChat, ActionInput: message}, callback)
	}
	r.agent.run.step++
	return false
}

// BackgroundAccepted runs on the sequential task_submit path, once per
// admission. A batch may resume several plans or fork without switching plans.
func (a *Agent) BackgroundAccepted(receipt protocol.BackgroundReceipt, resumed bool) {
	if receipt.GroupID == "" {
		return
	}
	progress := a.run.plan(receipt.GroupID)
	if progress.dispatched == nil {
		progress.dispatched = make(map[string]bool)
	}
	progress.dispatched[receipt.ID] = true
	if resumed {
		a.deps.ctxMgr.SelectTodoGroup(receipt.GroupID)
	}
}

// Tool policy identifies the task and the scheduler checks readiness. A turn may
// yield only for its own dispatch with no corrections or user input pending.
func (a *Agent) canYieldToBackground(id string, requireComplete bool) bool {
	ctx := a.getCtx()
	coordination := protocol.CoordinationFromContext(ctx)
	plan := a.run.identity.RunID
	if coordination.Notification {
		// Follow-up work belongs to the original plan, not the notification run.
		plan = coordination.GroupID
	}
	if !a.run.dispatches(plan)[id] {
		return false
	}
	if a.goalRun() || a.run.recovery.active() || a.run.todoUpdateError != "" ||
		len(a.run.pendingHints) != 0 || len(a.life.Steering()) != 0 || ctx.Err() != nil {
		return false
	}
	group, actionable := a.deps.ctxMgr.ActivePlanStatus()
	host, _ := protocol.BackgroundSubmitterFromContext(ctx)
	if group != plan {
		return false
	}
	var state protocol.BackgroundWait
	switch h := host.(type) {
	case protocol.BackgroundWaitStatus:
		state = h.BackgroundWait(plan, id)
	case protocol.BackgroundReviewStatus:
		state.ReviewPending, state.ReviewComplete = h.PendingBackgroundReview(plan, id)
	}
	// An open checklist may track the running worker itself. Ready reports
	// still need local review when this turn owns outstanding work.
	if state.Running {
		return requireComplete
	}
	return !coordination.Notification && !actionable && state.ReviewPending && (!requireComplete || state.ReviewComplete)
}

// dispatchToolCalls applies the same policy, permissions, admission and evidence
// pipeline to provider calls and to individual members of a foreground batch.
func (r *toolRunner) dispatchToolCalls(ctx context.Context, calls []core.ToolCallItem, callback RunCallback) (filteredCalls, []core.ToolCallResult, []policy.Result) {
	for i := range calls {
		calls[i] = r.agent.deps.toolRegistry.EnrichCall(calls[i])
	}
	batch, blocked := r.agent.deps.toolExecutor.AdmitBatch(ctx, calls)
	if blocked != nil {
		filtered := filteredCalls{Blocked: make(blockedCalls, len(blocked))}
		for i, res := range blocked {
			filtered.Blocked[i] = res
		}
		emitStartCallbacks(calls, filtered.Blocked, callback)
		return filtered, blocked, r.recordToolResults(calls, filtered.Blocked, blocked)
	}
	filtered := r.filterToolCalls(ctx, calls)

	cleanupSubagents := r.admitTasks(ctx, &filtered, callback)
	defer cleanupSubagents()

	r.agent.deps.toolExecutor.PreparePreviewsContext(ctx, filtered.Allowed)
	// Filtering copies call records. Carry prepared arguments back by original
	// position so start events and execution use the same per-call previews.
	for i, original := range filtered.AllowedIdx {
		calls[original] = filtered.Allowed[i]
	}
	emitStartCallbacks(calls, filtered.Blocked, callback)
	execResults := r.executeAllowedTools(ctx, batch, filtered.Allowed, callback)
	results := filtered.mergeResults(execResults)
	policyResults := r.recordToolResults(calls, filtered.Blocked, results)

	return filtered, results, policyResults
}

const todoReminderBatches = 6

// Remind only at batch boundaries, using the existing request-only message path.
// Receipts establish tool activity, never completion of a deliverable.
func (a *Agent) observeTodoProgress(results []core.ToolCallResult) {
	executed, updated := false, false
	var failure string
	for i := range results {
		result := &results[i]
		executed = executed || len(result.Evidence.Executions) > 0
		if protocol.IsTodoTool(result.Name) {
			if result.Error == "" {
				updated = true
			} else if failure == "" {
				failure = result.Error
			}
		}
	}
	// Calls in one model response cannot react to each other's errors. Keep
	// committed progress, but only a later clean batch can clear a failure.
	if failure != "" {
		a.run.todoUpdateError = protocol.SubagentTextPreview(failure, 512)
	} else if updated {
		a.run.todoUpdateError = ""
		a.run.todoUpdateChecks = 0
	}
	a.run.todoTouched = a.run.todoTouched || updated
	if _, actionable := a.deps.ctxMgr.ActivePlanStatus(); updated || !actionable {
		a.run.todoBatches = 0
	} else if executed {
		a.run.todoBatches++
	}
}

func offersTool(tools []types.ToolDef, name string) bool {
	for i := range tools {
		if tools[i].Function.Name == name {
			return true
		}
	}
	return false
}

func (a *Agent) todoProgressReminder(tools []types.ToolDef) []types.Message {
	// A failed update already has a specific correction path.
	if a.run.todoBatches < todoReminderBatches || a.run.todoUpdateError != "" || a.advisoryTodos() || !offersTool(tools, protocol.TodoUpdateTool) {
		return nil
	}
	if _, actionable := a.checklistSnapshot(true); !actionable {
		return nil
	}
	return []types.Message{{Role: "user", Source: types.MessageSourceHint, Content: "[todo_progress] 进度有变化时用 todo_update 同步，排队项保持 pending。状态未变就继续工作。"}}
}

func (r *toolRunner) applyPolicyResults(results []policy.Result) bool {
	out := policy.Resolve(results)
	r.agent.run.pendingHints = append(r.agent.run.pendingHints, out.Hints...)
	if out.Action != policy.Terminate {
		return false
	}
	r.agent.stopByHook(out.StopReason, out.Reason)
	return true
}

type blockedCalls map[int]core.ToolCallResult

type filteredCalls struct {
	Allowed      []core.ToolCallItem
	AllowedIdx   []int // original index in the caller's calls slice, parallel to Allowed
	Blocked      blockedCalls
	PreToolHints []policy.Hint
}

func (r *toolRunner) filterToolCalls(ctx context.Context, calls []core.ToolCallItem) filteredCalls {
	out := filteredCalls{
		Allowed: make([]core.ToolCallItem, 0, len(calls)),
		Blocked: make(blockedCalls),
	}
	for i, c := range calls {
		if err := r.agent.deps.toolExecutor.CheckCallPolicy(c); err != nil {
			stage := "mode"
			if _, lookupErr := r.agent.deps.toolRegistry.Lookup(c.Name); lookupErr != nil {
				stage = "dispatch"
			}
			out.Blocked[i] = core.NotExecuted(ctx, c, stage, err.Error())
			continue
		}
		checkCtx := execution.WithExecutionState(r.agent.getCtx(), r.agent.deps.toolExecutor.ExecutionState())
		decision := r.agent.run.writeDrafts.Check(checkCtx, r.agent.deps.gov, r.agent.deps.toolRegistry.Workspace(), &c)
		out.PreToolHints = append(out.PreToolHints, decision.Hints...)
		if decision.Action == policy.Terminate {
			r.agent.stopBeforeAction(decision.StopReason, decision.Reason)
			for j := range calls {
				out.Blocked[j] = core.NotExecuted(ctx, calls[j], "governance", decision.Reason)
			}
			out.Allowed = nil
			out.AllowedIdx = nil
			break
		}
		if decision.Action == policy.Reject {
			out.Blocked[i] = core.NotExecuted(ctx, calls[i], "governance", decision.Reason)
			continue
		}
		out.Allowed = append(out.Allowed, c)
		out.AllowedIdx = append(out.AllowedIdx, i)
	}

	return out
}

func emitStartCallbacks(calls []core.ToolCallItem, blocked blockedCalls, callback RunCallback) {
	if callback == nil {
		return
	}
	for i, c := range calls {
		preview, _ := c.Args["_preview"].(string)
		callback(toolpolicy.StartEvent(c, i, preview, blocked[i]))
	}
}

func (f filteredCalls) mergeResults(execResults []core.ToolCallResult) []core.ToolCallResult {
	if len(f.Blocked) == 0 {
		return execResults
	}
	results := make([]core.ToolCallResult, len(f.Blocked)+len(f.AllowedIdx))
	for i, result := range f.Blocked {
		results[i] = result
	}
	for i, original := range f.AllowedIdx {
		results[original] = execResults[i]
	}
	return results
}

// Only the parent tool writes a message to the model context.
func (r *toolRunner) dispatchChildren(ctx context.Context, calls []core.ToolCallItem, callback RunCallback) []core.ToolCallResult {
	filtered, results, policies := r.dispatchToolCalls(ctx, calls, callback)
	toolpolicy.EmitResults(calls, results, filtered.AllowedIdx, callback)
	r.agent.run.pendingHints = append(r.agent.run.pendingHints, filtered.PreToolHints...)
	if !r.agent.run.hookStopped {
		r.applyPolicyResults(policies)
	}
	return results
}

func (r *toolRunner) executeAllowedTools(ctx context.Context, batch *executor.Batch, allowed []core.ToolCallItem, callback RunCallback) []core.ToolCallResult {
	pages := 0
	for _, c := range allowed {
		if c.Name == "task_result" {
			pages++
		}
	}
	if pages > 0 {
		status := r.agent.deps.ctxMgr.Status()
		if status.Budget > 0 {
			ctx = taskbridge.WithResultByteBudget(ctx, max(2048, (status.Budget-status.Tokens)/2/pages))
		}
	}
	r.agent.deps.toolExecutor.SetPreviewDecisionFn(callback)
	if len(allowed) == 0 {
		return nil
	}
	// Batch wrappers run in the sequential phase, after any direct foreground
	// tasks have settled. Their children therefore share the executor and its
	// configured worker limit without recursively occupying a worker slot.
	var stopDispatch context.CancelFunc
	var children map[int][]protocol.ChildToolEvidence
	var bridge *core.ComposeBridge
	for i := range allowed {
		c := &allowed[i]
		if c.Name != "task_batch" && c.Name != "compose" {
			continue
		}
		if stopDispatch == nil {
			ctx, stopDispatch = context.WithCancel(ctx)
			defer stopDispatch()
		}
		if c.Name == "compose" {
			if children == nil {
				children = make(map[int][]protocol.ChildToolEvidence)
				bridge = r.composeBridge()
			}
			bound := *bridge
			bound.Dispatch = func(childCtx context.Context, calls []core.ToolCallItem) []core.ToolCallResult {
				results := r.dispatchChildren(childCtx, calls, callback)
				for _, child := range results {
					children[i] = append(children[i], protocol.ChildToolEvidence{CallID: child.ID, Tool: child.Name, Executions: child.Evidence.Executions, NonExecution: child.NonExecution, ReturnedHash: child.Evidence.ReturnedHash})
				}
				if r.agent.run.hookStopped {
					stopDispatch()
				}
				return results
			}
			c.Hooks.Compose = &bound
			continue
		}
		c.Hooks.Batch = taskbridge.BatchDispatch(func(ctx context.Context, shared map[string]any, items []taskbridge.BatchItem) (core.ToolOutput, error) {
			result, err := r.dispatchTaskBatch(ctx, shared, items, callback)
			if r.agent.run.hookStopped {
				stopDispatch()
			}
			return result, err
		})
	}
	results := batch.Execute(ctx, allowed)
	for i, records := range children {
		results[i].Evidence.Children = records
	}
	for _, result := range results {
		if r.agent.run.evidenceErr == nil && protocol.EvidenceIncomplete(result.Cause) {
			r.agent.run.evidenceErr = result.Cause
		}
	}
	for _, call := range allowed {
		name, _ := call.Effective()
		if name == "task" || name == "task_submit" || name == "task_cancel" || name == "task_list" {
			r.agent.run.taskReferences = nil
			break
		}
	}
	return results
}

func (r *toolRunner) recordToolResults(calls []core.ToolCallItem, blocked blockedCalls, results []core.ToolCallResult) []policy.Result {
	gov := r.agent.deps.gov
	if gov == nil {
		return nil
	}
	events := make([]policy.ToolResult, 0, len(calls))
	for i, tc := range calls {
		name, args := tc.Effective()
		if result, ok := blocked[i]; ok {
			events = append(events, policy.ToolResult{
				Name:        name,
				Args:        core.PublicArgs(args),
				Blocked:     true,
				BlockReason: result.Error,
			})
			continue
		}
		events = append(events, toolpolicy.Outcome(name, args, results[i]))
	}
	return gov.RecordTools(events, r.agent.getCtx())
}
