package subagent

import (
	"strings"

	modelbudget "nekocode/agent/budget"
	ctxmgr "nekocode/agent/contextmgr"
	submission "nekocode/agent/subagent/internal/handoff"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

func (r *engineRun) submit(calls []core.ToolCallItem, accompanying string, handoff Handoff, protocolErr error) bool {
	if protocolErr == nil {
		if strings.TrimSpace(accompanying) != "" && strings.TrimSpace(accompanying) != strings.TrimSpace(handoff.Summary) {
			handoff.AccompanyingText = accompanying
		}
		r.complete(handoff)
		r.ctxMgr.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{Message: types.Message{Content: "Result submitted.", ToolCallID: calls[0].ID}, ToolName: submitResultToolName}})
		return true
	}
	if repair := submission.Repair(r.correction, protocolErr, calls[0].Args, accompanying); repair != nil {
		r.correction = repair
	} else if r.correction != nil {
		// Isolated retries do not see the ordinary tool result.
		r.correction.Feedback = protocolErr.Error()
	} else if len(calls) == 1 {
		// This submission has no editable paths. Keep diagnostics out of
		// plainReport, which can supply the summary of a subsequent call.
		r.state.lastText = submission.RejectedReport(calls[0].Args, accompanying, protocolErr)
	}
	r.rejectToolBatch(calls, protocolErr.Error())
	return r.retryHandoff(protocolErr)
}

// New work invalidates the standalone answer and its correction history.
func (r *engineRun) resumeWork() {
	r.plainReport = ""
	r.handoffRetries = 0
}

// A first standalone reply can be progress. All other missed or rejected
// submissions use the same bounded, report-only retry path.
// A nil rejection means the model responded with text alone.
func (r *engineRun) retryHandoff(rejection error) bool {
	textOnly := rejection == nil
	reminder := textOnly && r.handoffPhase == handoffWorking && r.handoffRetries == 0
	if !reminder && r.handoffPhase == handoffWorking {
		r.handoffPhase = handoffCorrecting
	}
	if r.handoffPhase == handoffFinalizing {
		if budget := modelbudget.FromContext(r.ctx); budget != nil && budget.Snapshot().WorkRemaining == 0 {
			r.result = r.protocolPartial("handoff rejected with no correction budget remaining")
			return true
		}
	}
	if r.handoffRetries >= maxCompletionProtocolRetries {
		reason := "no valid handoff after correction attempts"
		if rejection != nil {
			reason += ": " + protocol.SubagentTextPreview(rejection.Error(), 512)
		}
		r.result = r.protocolPartial(reason)
		r.phase("done")
		return true
	}
	r.handoffRetries++
	label := "[Sub-agent handoff correction]\n"
	if reminder {
		label = protocol.HandoffReminder + "Your response was not submitted. "
	}
	if textOnly && r.correction != nil {
		r.correction.Feedback = "Plain text cannot update the draft. Call " + submitResultToolName + " with the requested fields."
	}
	instruction := r.submissionHint(reminder)
	r.ctxMgr.Add("user", label+instruction, types.MessageSourceRuntimeEvent)
	r.phase("Waiting")
	return false
}

func (r *engineRun) submissionHint(reminder bool) string {
	if r.correction != nil {
		return "The rejected draft is saved. Call " + submitResultToolName + " once with only the listed fields using the listed paths as literal keys."
	}
	hint := "Call " + submitResultToolName + " alone when ready. Reuse existing findings."
	if r.plainReport != "" {
		hint = "If your previous text is the answer, call " + submitResultToolName + " alone with outcome and omit summary to submit it verbatim. Supply a replacement summary if it needs correction. Include applicable checks and limitations."
	}
	if !reminder || r.state.guidance.RepeatedFailure() {
		if r.plainReport == "" {
			hint += " Put the answer or artifact path and supporting facts in summary. Use outcome=complete only if all requirements are met."
		}
		hint += " List remaining work in unfinished. For blocked or decision include next_action."
	}
	if !reminder {
		hint += " No ordinary tools."
	}
	return hint
}

func (r *engineRun) complete(handoff Handoff) {
	r.phase("done")
	r.result = buildHandoffResult(handoff, r.state.usage(r.ctxMgr.Status()))
	r.log("result: tokens=%d tools=%d duration=%dms output=%q",
		r.result.TotalTokens, r.result.ToolUseCount, r.result.DurationMs,
		r.result.Content[:min(len(r.result.Content), 300)])
}

func (r *engineRun) protocolPartial(reason string) *Result {
	var content strings.Builder
	content.WriteString(protocol.UnsubmittedResult + reason)
	if c := r.correction; c != nil {
		c.WriteDraft(&content)
	} else {
		if r.plainReport != "" && r.plainReport != r.state.lastText {
			content.WriteString("\n\nSaved standalone response:\n" + r.plainReport)
		}
		if text := r.state.lastText; strings.TrimSpace(text) != "" {
			content.WriteString("\n\nLast unsubmitted response:\n" + text)
		}
	}
	return buildPartialResult(content.String(), r.state.usage(r.ctxMgr.Status()))
}

// Use the same report contract for the advertised tool and the arguments
// committed to history. A pending repair takes priority over standalone text.
func (r *engineRun) reportOptions() submission.Options {
	return submission.Options{
		Foreground: r.cfg.ForegroundInterval > 0, ReviewOnly: r.cfg.ReviewOnly,
		SavedReport: r.plainReport, Correction: r.correction,
	}
}
