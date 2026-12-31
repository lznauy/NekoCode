package subagent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	modelbudget "nekocode/agent/budget"
	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/internal/llmstream"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
	"nekocode/tools/execution"
)

// Only retryHandoff can continue a final request. A correction keeps the
// original stop reason and must not run the scheduling checks again.
func (r *engineRun) prepareHandoff() {
	if r.handoffPhase != handoffFinalizing {
		if reason := r.handoffReason(); reason != "" {
			r.beginFinalization(reason)
		}
	}
}

func (r *engineRun) beginFinalization(reason string) {
	r.handoffPhase = handoffFinalizing
	r.finalizationReason = reason
	detail := ""
	if reason == "process_wait_review" {
		detail = r.state.processWait.description() + " Report the prerequisite, current owner if known, and what the coordinator can do next. "
	}
	r.ctxMgr.Add("user", "[Sub-agent stage handoff] "+detail+"Reason: "+reason+". Ordinary investigation is paused at a tool-batch boundary. Do not call ordinary tools. Call "+submitResultToolName+" as the only tool call. Preserve findings and decisive evidence. Put only actionable work remaining inside the delegated scope in unfinished; describe assumptions, blocked checks and limitations in the summary. Make remaining items actionable. Do not mark remaining scoped work complete just because this stage ended. The coordinator can resume this same task and workspace after reviewing the evidence.", types.MessageSourceRuntimeEvent)
	r.phase("Waiting")
}

func (r *engineRun) handoffReason() string {
	if budget := modelbudget.FromContext(r.ctx); budget != nil && budget.Snapshot().WorkRemaining == 0 {
		return "shared_budget"
	}
	if r.cfg.ForegroundInterval > 0 && r.state.processWait.reviewTask != "" {
		return "process_wait_review"
	}
	if r.handoffPhase == handoffWorking && r.cfg.YieldToPeers != nil && r.cfg.YieldToPeers(r.step) {
		return "step_limit"
	}
	limit := r.cfg.Profile.MaxSteps
	if limit == 0 {
		limit = maxSubAgentSteps
	}
	if r.step >= limit {
		return "step_limit"
	}
	interval := r.cfg.StepCheckpoint
	if r.handoffPhase == handoffWorking && interval > 0 && r.step > 0 && r.step%interval == 0 && !r.state.progress.advance() {
		return "progress_checkpoint"
	}
	return ""
}

func (r *engineRun) stepOnce() bool {
	if r.ctx.Err() != nil {
		r.log("interrupted: step=%d lastText=%q", r.step, r.state.lastText[:min(len(r.state.lastText), 200)])
		r.result = buildPartialResult(r.state.lastText, r.state.usage(r.ctxMgr.Status()))
		r.err = r.ctx.Err()
		return true
	}

	r.prepareHandoff()
	if r.cfg.PendingUpdates != nil && r.handoffPhase == handoffWorking {
		err := r.cfg.PendingUpdates(func(updates []protocol.BackgroundUpdate) error {
			for _, update := range updates {
				r.resumeWork()
				r.ctxMgr.AddTaskUpdate(update.Sequence, update.Text)
			}
			return r.checkpoint("running", nil)
		})
		if err != nil {
			r.err = fmt.Errorf("apply task updates: %w", err)
			return true
		}
	}

	ctx := r.ctx
	if r.handoffPhase == handoffFinalizing {
		ctx = modelbudget.WithRole(ctx, modelbudget.Handoff, protocol.ExecutionFromContext(ctx).TaskID+":"+r.cfg.AttemptID)
	}
	if r.executor != nil {
		ctx = execution.WithExecutionState(ctx, r.executor.ExecutionState())
		ctx = core.WithOutputStore(ctx, r.executor.ExecutionState().OutputStore)
		ctx = protocol.WithAccessObservation(ctx, r.executor.AccessObservation())
	}
	r.step++
	report := r.reportOptions()
	result, err := r.reason(ctx, report)
	r.ctxMgr.SetHints("")
	if err != nil {
		return r.handleReasonError(ctx, err)
	}

	calls, text := result.ToolCalls, result.Text
	accompanying := report.AccompanyingText(text)
	handoff, submitted, submitErr := report.Decode(calls, accompanying)
	if text != "" || len(calls) > 0 {
		r.ctxMgr.AddAssistant(types.Message{Role: "assistant", Content: text,
			ReasoningContent: result.Reasoning, ReplayBlocks: result.ReplayBlocks, SignedThinking: result.SignedThinking, ReasoningSignature: result.ReasoningSignature,
			ToolCalls: llmstream.ToLLMToolCalls(calls)})
	}
	if text != "" {
		r.state.lastText = text
	}
	if err := r.checkpoint("running", nil); err != nil {
		r.err = fmt.Errorf("save subagent: %w", err)
		return true
	}
	if submitted {
		return r.submit(calls, accompanying, handoff, submitErr)
	}
	if len(calls) == 0 {
		if r.correction == nil && strings.TrimSpace(text) != "" {
			r.plainReport = text
		}
		return r.retryHandoff(nil)
	}
	return r.handleToolCalls(calls)
}

func (r *engineRun) handleToolCalls(calls []core.ToolCallItem) bool {
	switch r.handoffPhase {
	case handoffCorrecting:
		err := errors.New("handoff correction permits only submit_result")
		r.rejectToolBatch(calls, err.Error())
		return r.retryHandoff(err)
	case handoffFinalizing:
		reason := r.finalizationReason + " reached; only submit_result is allowed"
		r.rejectToolBatch(calls, reason)
		r.result = r.protocolPartial(reason)
		r.phase("done")
		return true
	}

	r.resumeWork()
	if err := r.executeToolBatch(calls); err != nil {
		r.err = err
		r.result = buildFailedResult(err.Error(), r.state.usage(r.ctxMgr.Status()))
		return true
	}
	r.phase("Waiting")
	return false
}

func (r *engineRun) handleReasonError(ctx context.Context, err error) bool {
	// Dropping ordinary schemas can free space only after work has begun.
	// A wrapped window error can also carry a failed compaction or deferred
	// output, so only a direct size rejection permits another request.
	canShrink := r.handoffPhase == handoffWorking && r.step > 1
	window, _ := err.(*ctxmgr.RequestBudgetError)
	var reason string
	switch {
	case protocol.OnlyFailure(err, modelbudget.ErrTokenLimit):
		reason = "token_limit"
		if !canShrink || modelbudget.CheckTokens(ctx) != nil {
			detail := err.Error()
			if r.finalizationReason != "" {
				detail = r.finalizationReason + " handoff: " + detail
			}
			r.finalizationReason = reason
			r.result = r.protocolPartial(detail)
			return true
		}
	case protocol.OnlyFailure(err, modelbudget.ErrExhausted) && r.handoffPhase != handoffFinalizing:
		reason = "shared_budget"
	case canShrink && window != nil && window.Remaining() < 0:
		reason = "context_limit"
	case r.handoffPhase != handoffWorking && !protocol.EvidenceIncomplete(err) && errors.As(err, &window):
		r.result = r.protocolPartial("Final handoff could not fit or prepare its context: " + err.Error() + ". Resume this task with a narrower scope or a larger-window model.")
		return true
	case errors.Is(err, llmstream.ErrToolArguments) && protocol.OnlyIncompleteResponse(err) && ctx.Err() == nil:
		return r.rejectArguments(err)
	case errors.Is(err, protocol.ErrOutputTokenLimit) && protocol.OnlyIncompleteResponse(err) && ctx.Err() == nil:
		return r.retryOutputLimit(err)
	default:
		return r.failReason(err)
	}
	// No request was admitted. Retry directly in report-only mode.
	r.step--
	r.beginFinalization(reason)
	return false
}

func (r *engineRun) retryOutputLimit(err error) bool {
	if r.handoffPhase != handoffWorking || r.outputLimitRetry {
		return r.failReason(err)
	}
	r.outputLimitRetry = true
	r.ctxMgr.Add("user", "The previous response hit the provider output token limit before completing. Keep your reasoning concise, avoid re-verifying settled facts, and split large responses or edits into smaller steps.", types.MessageSourceRuntimeEvent)
	return false
}

// The model spent a step, but none of the malformed batch was dispatched.
// Only a standalone submission can reuse saved text as its report.
func (r *engineRun) rejectArguments(err error) bool {
	var single *llmstream.SingleCallArgumentsError
	saved := r.plainReport != "" && r.correction == nil && errors.As(err, &single) && single.Name == submitResultToolName
	if saved || r.handoffPhase != handoffWorking {
		return r.retryHandoff(err)
	}
	if r.argumentRetry {
		return r.failReason(err)
	}
	r.argumentRetry = true
	r.ctxMgr.Add("user", "The last tool batch was rejected before execution. Resend the intended call with one valid JSON object per tool. Keep arguments concise.", types.MessageSourceRuntimeEvent)
	return false
}

func (r *engineRun) failReason(err error) bool {
	r.log("error: %v", err)
	r.err = err
	if r.state.lastText == "" {
		r.result = buildFailedResult(err.Error(), r.state.usage(r.ctxMgr.Status()))
	} else {
		// finish preserves the draft or the last text without clearing err.
		r.log("partial_result: %q", r.state.lastText[:min(len(r.state.lastText), 300)])
	}
	return true
}

func (r *engineRun) finish() (*Result, error) {
	// A failed repair may leave its own message in lastText. Preserve the
	// unvalidated submission without clearing the provider or storage error.
	if r.err != nil && r.correction != nil && (r.result == nil || r.result.Handoff == nil) {
		r.result = r.protocolPartial("handoff correction interrupted")
	} else if r.result == nil {
		r.result = buildPartialResult(r.state.lastText, r.state.usage(r.ctxMgr.Status()))
	}
	reason := "completed"
	if r.result.Status != StatusCompleted {
		reason = "incomplete"
	}
	if r.finalizationReason != "" {
		reason = r.finalizationReason
	}
	if r.err != nil {
		reason = "execution_error"
	}
	if reason == "process_wait_review" {
		r.result.Content += "\n\n[Coordinator review] " + r.state.processWait.description()
	}
	r.result.Summary = protocol.RunSummary{TokenBudget: modelbudget.Tokens(r.ctx), StepCount: r.step, StopReason: reason}
	return r.result, r.err
}
