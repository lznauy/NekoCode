package agent

import (
	"fmt"

	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

// turnRunner orchestrates the lifecycle of a single turn: preparation,
// interruption handling, and dispatching the reasoning result to tool
// execution or text completion.
type turnRunner struct {
	agent *Agent
}

// policyBlockFinal is the default reason injected when a policy blocks the
// final answer.
const policyBlockFinal = "final answer blocked by policy"

// newTurnRunner creates the per-agent turn orchestrator.
func newTurnRunner(agent *Agent) *turnRunner {
	return &turnRunner{agent: agent}
}

// interruptedBeforeReasoning reports whether the run was interrupted before
// the LLM call starts; if so it marks the stop reason and notifies the callback.
func (r *turnRunner) interruptedBeforeReasoning(callback RunCallback) bool {
	a := r.agent
	if err := a.drainSteering(); err != nil {
		a.run.err = err
		a.clearFinalState()
		return true
	}
	if a.getCtx().Err() == nil {
		return false
	}
	a.run.stopReason = policy.StopInterrupted
	a.run.lastText = msgInterrupted
	if callback != nil {
		callback(protocol.StepEvent{Action: protocol.StepActionChat, Output: msgInterrupted})
	}
	return true
}

// retryAfterInterruptedReasoning handles an interrupted LLM response:
// it drains steering messages and signals
// the loop to retry — unless the agent is already finishing.
func (r *turnRunner) retryAfterInterruptedReasoning(reasoning *reasoningResult) bool {
	a := r.agent
	if !reasoning.Interrupted {
		return false
	}
	if a.life.Finished().Load() {
		a.run.stopReason = policy.StopInterrupted
		return false
	}
	// Count interrupted responses toward the step limit to prevent
	// unbounded loops when the LLM repeatedly produces interrupted output.
	a.run.step++
	// The model runner commits assistant messages only after a successful call.
	// Steering already admitted before this attempt must survive cancellation.
	if err := a.drainSteering(); err != nil {
		a.run.err = err
		a.clearFinalState()
		a.life.Finished().Store(true)
	}
	return true
}

// handleToolCalls executes the requested tool calls and feeds the results
// back into the context. Tool activity resets the consecutive-hint
// counters and the policy-block gate. Returns true when the run should finish.
func (r *turnRunner) handleToolCalls(calls []core.ToolCallItem, reasoning *reasoningResult, callback RunCallback) bool {
	a := r.agent
	a.run.consecutiveHints = 0
	a.gate.Reset()
	return a.toolRunner.executeAndFeedback(calls, reasoning.TextContent, callback)
}

// handleText processes a text-only response (no tool calls): it runs Stop hooks and — unless a hook took
// over — completes the run with the text as the final answer.
func (r *turnRunner) handleText(reasoning *reasoningResult, callback RunCallback) (finished bool) {
	a := r.agent
	recordable := isRecordableText(reasoning)
	if handled, finished := r.applyStopHooks(reasoning, recordable, callback); handled {
		return finished
	}

	if recordable && r.reviewAnswer(reasoning) {
		return a.run.err != nil
	}
	r.completeWithText(reasoning, recordable, callback)
	return true
}

// reviewAnswer is the only path that may reopen a normal answer. Check
// progress before committing any text to history or publishing completion.
func (r *turnRunner) reviewAnswer(reasoning *reasoningResult) bool {
	a := r.agent
	review := a.loopRunner.options.ReviewGoal
	var goal GoalDecision
	if review != nil {
		goal = ParseGoalDecision(reasoning.ActionInput)
	}
	// Forced delivery still audits all three constraints, without retrying.
	allowRetry := !a.run.deliveryOnly
	plan, checklist := r.reviewChecklist(goal, false)
	if checklist != nil {
		return r.retryAnswer(checklist)
	}
	if hint := r.reviewPreservedFiles(&reasoning.ActionInput, allowRetry); hint != nil {
		return r.retryAnswer(hint)
	}
	if review != nil {
		message := review(goal)
		if message != "" && allowRetry {
			return r.retryGoal(reasoning, message)
		}
		if message != "" {
			a.run.partialCloseout = true
		}
	}
	reasoning.ActionInput += r.todoDispositionSummary(reasoning.ActionInput, plan, false)
	return false
}

func (r *turnRunner) retryGoal(reasoning *reasoningResult, message string) bool {
	a := r.agent
	options := a.loopRunner.options
	r.recordReasoningText(reasoning, true)
	if options.OnGoalRetry != nil && a.run.step+1 < a.maxSteps && a.getCtx().Err() == nil {
		options.OnGoalRetry()
	}
	return r.retryAnswer(&policy.Hint{Type: "goal", Content: message})
}

// closeAnswer handles forced delivery, including synthesis and Stop hooks.
// Neither checklist nor preservation feedback may start another model call.
func (r *turnRunner) closeAnswer(text string) string {
	a := r.agent
	// A forced close never submits a proposal for review. Only the final
	// marker can change whether the unfinished checklist gates delivery.
	var goal GoalDecision
	if a.loopRunner.options.ReviewGoal != nil {
		goal.Marker = GoalMarker(text)
	}
	plan, _ := r.reviewChecklist(goal, true)
	r.reviewPreservedFiles(&text, false)
	return text + r.todoDispositionSummary(text, plan, true)
}

// isRecordableText reports whether the response is a clean final chat text
// (non-error, non-garbled) that should be persisted to the context.
func isRecordableText(reasoning *reasoningResult) bool {
	return !reasoning.GarbledToolCall && reasoning.Action == actionChat
}

// completeWithText finishes the run with a text answer: it records the
// text as the final output and emits the corresponding step event.
func (r *turnRunner) completeWithText(reasoning *reasoningResult, recordable bool, callback RunCallback) {
	a := r.agent
	a.run.stopReason = policy.StopCompleted
	a.run.step++
	r.recordReasoningText(reasoning, recordable)
	if callback != nil {
		callback(protocol.StepEvent{Action: stepActionForReasoning(reasoning.Action), Output: reasoning.ActionInput})
	}
}

// recordReasoningText stores the response text as lastText always, and as
// finalText only when recordable — in which case it is also appended to the
// context immediately and marked persisted.
func (r *turnRunner) recordReasoningText(reasoning *reasoningResult, recordable bool) {
	a := r.agent
	a.run.lastText = reasoning.ActionInput
	if recordable {
		a.recordAnswer(types.Message{Content: reasoning.ActionInput,
			ReasoningContent: reasoning.ReasoningContent, ReplayBlocks: reasoning.ReplayBlocks, SignedThinking: reasoning.SignedThinking, ReasoningSignature: reasoning.ReasoningSignature})
	} else {
		a.run.finalText = ""
	}
}

// Synthesis and reserved delivery have no revision round. A rejection
// must still discard the candidate and preserve the policy reason.
func (a *Agent) resolveStop(result policy.TurnResult, allowRetry bool) policy.Outcome {
	out := policy.Resolve(a.deps.gov.BeforeStop(result, a.getCtx()))
	if allowRetry {
		return out
	}
	// Advice requires a revision round. Keep the candidate on the regular
	// review path so goal checks and the final chat event still run.
	out.Hints = nil
	if out.Action == policy.Reject {
		out.Action, out.StopReason = policy.Terminate, policy.StopPolicyBlocked
	}
	return out
}

func (r *turnRunner) applyStopHooks(reasoning *reasoningResult, recordable bool, callback RunCallback) (handled, finished bool) {
	a := r.agent
	intent := policy.FinalIntentNonFinal
	if recordable {
		intent = policy.FinalIntentFinal
	} else if reasoning.GarbledToolCall {
		intent = policy.FinalIntentFormatError
	}

	out := a.resolveStop(policy.TurnResult{Intent: intent, Garbled: reasoning.GarbledToolCall, Text: reasoning.ActionInput}, !a.run.deliveryOnly)
	return r.applyStopOutcome(out, reasoning, recordable, callback)
}

// applyStopHints queues one ordered set of hints so the model revises its answer
// on the next turn. It finishes the run instead once the consecutive-hint
// ceiling is reached, preventing a text-only hint loop.
func (r *turnRunner) applyStopHints(reasoning *reasoningResult, hints []policy.Hint, recordable bool, callback RunCallback) bool {
	a := r.agent
	a.run.consecutiveHints++
	if a.run.consecutiveHints >= maxConsecutiveHints {
		a.run.step++
		a.run.stopReason = policy.StopCompleted
		if reasoning.GarbledToolCall {
			a.clearFinalState()
		} else {
			if recordable {
				reasoning.ActionInput = r.closeAnswer(reasoning.ActionInput)
			}
			r.recordReasoningText(reasoning, recordable)
		}
		return true
	}
	r.recordReasoningText(reasoning, recordable)
	if recordable && callback != nil {
		callback(protocol.StepEvent{Action: stepActionForReasoning(reasoning.Action), Output: reasoning.ActionInput})
	}
	a.run.pendingHints = append(a.run.pendingHints, hints...)
	a.run.step++
	return false
}

// stepActionForReasoning maps a reasoning action to the UI step action
// used in step events.
func stepActionForReasoning(action actionType) protocol.StepAction {
	switch action {
	case actionChat:
		return protocol.StepActionChat
	case actionExecuteTool:
		return protocol.StepActionExecuteTool
	default:
		return protocol.StepAction("")
	}
}

// A rejected answer is never committed as an accepted final response.
func (r *turnRunner) applyFinalPolicyBlock(reason string) bool {
	a := r.agent
	if reason == "" {
		reason = policyBlockFinal
	}
	if a.gate.Try() {
		return r.retryAnswer(&policy.Hint{Type: "policy_block", Severity: "critical", Content: reason})
	}
	a.stream.discardText()
	a.clearFinalState()
	a.run.stopReason = policy.StopPolicyBlocked
	a.run.err = fmt.Errorf("final answer rejected after retries: %s", reason)
	return false
}

// Before admission there is no completed action to report. Preserve explicit
// cancellation and treat other refusals as policy blocks.
func (a *Agent) stopBeforeAction(reason policy.StopReason, detail string) {
	if reason != policy.StopInterrupted {
		reason = policy.StopPolicyBlocked
	}
	a.stopByHook(reason, detail)
}

// A policy stop invalidates earlier drafts. Only a completed stop may
// subsequently commit the current candidate.
func (a *Agent) stopByHook(reason policy.StopReason, detail string) {
	a.run.hookStopped = true
	a.run.stopReason = reason
	a.clearFinalState()
	if reason != policy.StopCompleted {
		a.stream.discardText()
	}
	if reason == policy.StopPolicyBlocked {
		a.run.err = fmt.Errorf("hook stopped run: %s", detail)
	}
}

func (r *turnRunner) applyStopOutcome(out policy.Outcome, reasoning *reasoningResult, recordable bool, callback RunCallback) (bool, bool) {
	a := r.agent
	switch out.Action {
	case policy.Terminate:
		a.stopByHook(out.StopReason, out.Reason)
		if out.StopReason == policy.StopCompleted && recordable {
			reasoning.ActionInput = r.closeAnswer(reasoning.ActionInput)
			r.recordReasoningText(reasoning, true)
		}
		return true, true
	case policy.Reject:
		a.run.pendingHints = append(a.run.pendingHints, out.Hints...)
		return true, !r.applyFinalPolicyBlock(out.Reason)
	}
	if a.run.deliveryOnly && reasoning.GarbledToolCall {
		a.clearFinalState()
		a.run.err = fmt.Errorf("%w: delivery request returned malformed tool text", protocol.ErrIncompleteResponse)
		return true, true
	}
	if len(out.Hints) > 0 {
		return true, r.applyStopHints(reasoning, out.Hints, recordable, callback)
	}
	return false, false
}

func (r *turnRunner) retryAnswer(hint *policy.Hint) bool {
	a := r.agent
	a.stream.discardText()
	a.clearFinalState()
	// Discard the draft's disposition, keeping the correction budgets.
	a.run.partialCloseout = false
	a.run.step++
	a.injectHint(hint)
	return true
}
