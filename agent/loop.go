package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	logger "nekocode/internal/logging"
	"nekocode/protocol"
	"nekocode/provider/types"
)

// maxAgentSteps is the default ceiling on agent loop iterations. Prevents
// infinite loops when the LLM keeps producing tool calls or Stop hooks
// keep injecting hints without progress.
const maxAgentSteps = 150

// maxConsecutiveHints is the maximum number of consecutive Stop hint
// injections without any intervening tool calls. Beyond this the agent
// is stuck in a text-only loop and should stop.
const maxConsecutiveHints = 3

const msgInterrupted = "Interrupted"

type RunResult struct {
	FinalOutput string
	Error       error
	Steps       int
	Interrupted bool
	StopReason  string
}

type RunCallback func(ev protocol.StepEvent)

type loopRunner struct {
	agent        *Agent
	stepLimitHit bool
	options      RunOptions
}

func newLoopRunner(agent *Agent) *loopRunner {
	return &loopRunner{agent: agent}
}

func (r *loopRunner) runWithOptions(ctx context.Context, input string, images []types.MessageImage, callback RunCallback, opts RunOptions) (result *RunResult) {
	a := r.agent
	r.options = opts
	defer func() { r.options = RunOptions{} }()
	r.stepLimitHit = false
	ctx = modelbudget.BeginTokens(ctx, a.maxTokens)
	a.life.SetRunContext(ctx)
	defer a.life.ClearRunContext()
	if err := a.life.Context().Err(); err != nil {
		return &RunResult{Error: err, Interrupted: true}
	}
	beforeRun := a.deps.ctxMgr.Snapshot()
	err := r.startRun(input, images)
	defer a.life.StopTiming()
	if err != nil {
		result = &RunResult{Error: err}
		r.publishSummary(result, callback)
		return result
	}
	a.run.recovery = resolveDelivery(ctx, beforeRun, images, opts.Delivery)
	defer a.setSteeringRun("")
	defer r.logGovernanceSummary()
	if a.deps.gov != nil {
		r.applyEntryOutcome(policy.Resolve(a.deps.gov.StartRun(a.getCtx(), input)))
		defer func() {
			// Include late steering and evidence persistence failures in the outcome.
			outcome := policy.TurnResult{Intent: policy.FinalIntentError}
			if result != nil && result.Error == nil && !result.Interrupted && a.getCtx().Err() == nil {
				outcome = policy.TurnResult{Intent: policy.FinalIntentFinal, Text: a.run.finalText}
				if a.run.stopReason == policy.StopFormatError {
					outcome.Intent = policy.FinalIntentFormatError
				}
			}
			a.deps.gov.EndRun(a.getCtx(), outcome)
		}()
	}
	if a.life.Context().Err() == nil && !a.life.Finished().Load() {
		r.applyUserSubmitHooks()
	}

	for !a.life.Finished().Load() && !r.stepLimitReached() {
		if r.runTurn(input, callback) {
			a.life.Finished().Store(true)
			break
		}
	}
	result = r.finishRun(callback)
	if errors.Is(result.Error, modelbudget.ErrTokenLimit) {
		result.FinalOutput = a.run.lastText
		if result.FinalOutput == "" {
			result.FinalOutput = "Partial result: insufficient token budget for another request. Remaining work is unverified."
		}
	}
	// Flush any steering messages that arrived too late to be drained during
	// the run, so they are still recorded in the context instead of being lost.
	a.setSteeringRun("")
	result.Error = errors.Join(result.Error, a.drainSteering(), a.run.evidenceErr)
	r.settleTurnHistory(beforeRun, result)
	a.life.StopTiming()
	r.publishSummary(result, callback)
	return result
}

// interruptedMarker is appended as a hint-tagged user message when an
// interrupted run is kept in the context: the tool calls above already took
// effect on disk, so the model must know where the turn stopped instead of
// being blind to its own work.
const interruptedMarker = "The user interrupted the previous run. The tool calls and results above already took effect — files on disk may have been modified. Do not assume the run finished; ask the user how to proceed."

// The transcript sequence survives compaction and acknowledgement. A shorter
// active context can still contain a new turn and its tool side effects.
func (r *loopRunner) settleTurnHistory(before contextmgr.ManagerSnapshot, result *RunResult) {
	manager := r.agent.deps.ctxMgr
	base, end, assistant := manager.TranscriptPosition()
	start := before.TranscriptBase + len(before.Transcript)
	if end <= start {
		return
	}
	if assistant > start {
		if result.Interrupted {
			manager.Add("user", interruptedMarker, types.MessageSourceHint)
		}
		return
	}
	// Pre-compaction backup can already have committed some or all of the
	// transcript. Roll back working context without rewriting durable records.
	if base > before.TranscriptBase {
		acknowledged := min(base-before.TranscriptBase, len(before.Transcript))
		before.Transcript = before.Transcript[acknowledged:]
		before.TranscriptBase = base
		before.TranscriptLazy = true
	}
	manager.Restore(before)
}

func (r *loopRunner) runTurn(input string, callback RunCallback) (finished bool) {
	a := r.agent

	a.applyTurnHints()
	defer a.deps.ctxMgr.SetHints("")

	if a.turnRunner.interruptedBeforeReasoning(callback) {
		return true
	}

	reasoning := a.modelRunner.reason(input)
	if a.turnRunner.retryAfterInterruptedReasoning(reasoning) {
		return false
	}
	if a.run.stopReason == policy.StopInterrupted {
		return true
	}
	if a.run.err != nil {
		if a.canRepairToolBatch() {
			a.run.toolBatchRepairs++
			a.run.err = nil
			a.turnRunner.retryAnswer(&policy.Hint{Type: "tool_arguments", Content: "The previous tool batch was rejected before execution because a tool call's JSON arguments were malformed or had duplicate keys. Re-send valid JSON objects with unique keys; if a large task_batch payload is error-prone, prefer separate parallel task calls."})
			return false
		}
		if a.canRetryOutputLimit() {
			a.run.outputLimitRetries++
			a.run.err = nil
			a.turnRunner.retryAnswer(&policy.Hint{Type: "output_token_limit", Content: "The previous response hit the provider output token limit before completing. Keep your reasoning concise, avoid re-verifying settled facts, and split large responses or file edits into smaller steps."})
			return false
		}
		a.clearFinalState()
		return true
	}

	if reasoning.Action == actionEmptyResponse {
		a.clearFinalState()
		if a.run.hasToolResults && !a.run.deliveryOnly {
			// finishRun will summarize the tool results without running more tools.
			a.run.partialCloseout = true
			a.run.step++
		} else {
			a.run.err = fmt.Errorf("%w: model returned no visible text or tool calls", protocol.ErrIncompleteResponse)
		}
		return true
	}

	if len(reasoning.ToolCalls) > 0 {
		return a.turnRunner.handleToolCalls(reasoning.ToolCalls, reasoning, callback)
	}

	return a.turnRunner.handleText(reasoning, callback)
}

func (r *loopRunner) startRun(input string, images []types.MessageImage) error {
	a := r.agent
	a.Reset()
	coordination := protocol.CoordinationFromContext(a.getCtx())
	runtimeInput := coordination.Notification || protocol.IsGoalContinuation(a.getCtx())
	preservationInput := input
	if runtimeInput {
		preservationInput = ""
	}
	if goal := r.options.Preservation; goal != nil {
		a.run.preserved = goal.Files
		preservationInput = goal.Criteria + "\n" + preservationInput
	}
	a.run.identity = protocol.ExecutionFromContext(a.life.Context())
	if a.run.identity.RunID == "" {
		a.run.identity.RunID = uuid.NewString()
	}
	group := coordination.GroupID
	if group == "" {
		group = a.run.identity.RunID
	}
	if err := a.capturePreservedFiles(preservationInput); err != nil {
		return err
	}
	a.deps.ctxMgr.SelectTodoGroup(group)
	a.deps.ctxMgr.BeginModelTurn()
	if coordination.Notification {
		a.deps.ctxMgr.AddReview(coordination.GroupID, input)
	} else if runtimeInput {
		a.deps.ctxMgr.Add("user", input, types.MessageSourceRuntimeEvent)
	} else {
		a.run.latestUserText = input
		a.deps.ctxMgr.AddUser(input, images)
	}
	a.setSteeringRun(a.run.identity.RunID)
	return nil
}

func (r *loopRunner) applyUserSubmitHooks() {
	a := r.agent
	if a.deps.gov == nil {
		return
	}
	r.applyEntryOutcome(policy.Resolve(a.deps.gov.OnUserSubmit(a.getCtx())))
}

func (r *loopRunner) logGovernanceSummary() {
	a := r.agent
	if a.deps.gov == nil {
		return
	}
	logger.Log("[GOVERNANCE] task complete: steps=%d, %s", a.run.step, a.deps.gov.Summary())
}

func (r *loopRunner) stepLimitReached() bool {
	a := r.agent
	if a.run.step < a.maxSteps {
		return false
	}
	r.stepLimitHit = true
	a.run.stopReason = policy.StopCompleted
	a.clearFinalState()
	return true
}

func (r *loopRunner) publishSummary(result *RunResult, callback RunCallback) {
	if result == nil {
		return
	}
	reason := "completed"
	if r.stepLimitHit {
		reason = "step_limit"
	} else if r.agent.run.partialCloseout {
		reason = "incomplete"
	}
	if result.Error != nil {
		reason = "execution_error"
		if protocol.OnlyFailure(result.Error, modelbudget.ErrTokenLimit) {
			reason = "token_limit"
		} else if protocol.OnlyFailure(result.Error, modelbudget.ErrExhausted) {
			reason = "call_budget"
		} else if protocol.OnlyIncompleteResponse(result.Error) {
			reason = "incomplete"
		}
	}
	if result.Interrupted {
		reason = "cancelled"
	}
	result.StopReason = reason
	if callback != nil {
		delivery := r.agent.run.delivery
		delivery.Finalized = true
		delivery.Reserved = r.agent.run.deliveryOnly
		delivery.Recovery = r.agent.run.recovery.active()
		delivery.AnswerAvailable = !result.Interrupted && result.Error == nil && result.FinalOutput != ""
		delivery.Partial = reason != "completed"
		callback(protocol.StepEvent{Action: protocol.StepActionRunSummary, Summary: &protocol.RunSummary{Delivery: delivery, Todos: r.agent.todoSummary(), TokenBudget: modelbudget.Tokens(r.agent.getCtx()), StepCount: result.Steps, StopReason: reason}})
	}
}

// Synthesis and its callbacks may interrupt or fail an otherwise settled run.
func (a *Agent) stoppedResult() *RunResult {
	if a.getCtx().Err() != nil || a.run.stopReason == policy.StopInterrupted {
		return &RunResult{FinalOutput: msgInterrupted, Steps: a.run.step, Interrupted: true}
	}
	if a.run.err != nil {
		return &RunResult{Error: a.run.err, Steps: a.run.step}
	}
	return nil
}

func (r *loopRunner) finishRun(callback RunCallback) *RunResult {
	a := r.agent
	if stopped := a.stoppedResult(); stopped != nil {
		return stopped
	}
	if a.run.hookStopped {
		return &RunResult{FinalOutput: a.run.finalText, Steps: a.run.step}
	}
	output := r.resolveFinalOutput(callback)
	if stopped := a.stoppedResult(); stopped != nil {
		return stopped
	}
	return &RunResult{FinalOutput: output, Steps: a.run.step}
}

// resolveFinalOutput picks the run's answer by priority: the recorded final
// text, else the latest text as display fallback, else a synthesized summary.
func (r *loopRunner) resolveFinalOutput(callback RunCallback) string {
	a := r.agent
	if a.run.stopReason == policy.StopCompleted {
		if a.run.finalText != "" {
			return a.run.finalText
		}
		if a.run.lastText != "" {
			return a.run.lastText
		}
	}
	output := a.modelRunner.synthesize()
	if callback != nil && output != "" && a.stoppedResult() == nil {
		callback(protocol.StepEvent{Action: protocol.StepActionChat, Output: output})
	}
	return output
}

func (r *loopRunner) applyEntryOutcome(out policy.Outcome) {
	r.agent.run.pendingHints = append(r.agent.run.pendingHints, out.Hints...)
	if out.Action != policy.Continue {
		r.agent.stopBeforeAction(out.StopReason, out.Reason)
		r.agent.life.Finished().Store(true)
	}
}
