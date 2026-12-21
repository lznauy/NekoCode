package agent

import (
	"context"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr"
	"nekocode/agent/internal/llmstream"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

const deliveryPrompt = "Final delivery budget. Answer now from the available evidence in the exact requested format. No tools. Preserve verified results and identify unfinished work or missing checks. Do not claim isolated edits reached the main workspace without evidence."

// After a tool batch, avoid spending the only remaining request on another
// tool call. Keep initial requests unrestricted and run normal stop policies.
func (r *modelRunner) prepareWorkingRequest(ctx context.Context, req contextmgr.ModelRequest) (llmstream.LLMCallOptions, error) {
	a := r.agent
	a.run.deliveryOnly = false
	recovery := a.run.recovery
	firstRecovery := recovery.active() && !a.run.hasToolResults
	initial := !a.run.hasToolResults && !recovery.active()
	if !initial && (recovery.mode == ReceiptOnly || a.reserveFinalReply(ctx)) {
		return r.prepareDeliveryRequest(ctx, req, firstRecovery)
	}

	if firstRecovery {
		prompt := recoveryPrompt + " Reuse confirmed work. Do not replay side effects for a receipt. Complete only missing work or checks. Report gaps in the requested format."
		if offersTool(req.Tools, "task_submit") {
			prompt += " Reuse task IDs. Check existing tasks before delegating again."
		}
		req.ExtraMessages = append(req.ExtraMessages, types.Message{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: prompt})
	}
	messages, err := a.deps.ctxMgr.PrepareRequest(ctx, req)
	call := llmstream.LLMCallOptions{Ctx: ctx, Messages: messages, ToolDefs: req.Tools}
	// Only a direct admission failure can be retried without tool schemas.
	// Wrapped errors also describe missing evidence or failed compaction.
	_, tooLarge := err.(*contextmgr.RequestBudgetError)
	if initial || (err != nil && !tooLarge) {
		return call, err
	}
	// Compaction may have spent the last ordinary call.
	if tooLarge || a.reserveFinalReply(ctx) {
		return r.prepareDeliveryRequest(ctx, req, firstRecovery)
	}

	usage := modelbudget.Tokens(ctx)
	if usage.Limit == 0 {
		return call, nil
	}
	estimate, err := call.EstimateInput(a.deps.llmClient)
	if err != nil {
		return llmstream.LLMCallOptions{}, err
	}
	// Another call carries the conversation again, even without tools.
	if a.run.reserve.AllowsWork(usage.Limit-usage.Used, estimate.Messages, estimate.Tools, req.OutputTokens) {
		return call, nil
	}
	return r.prepareDeliveryRequest(ctx, req, firstRecovery)
}

func (a *Agent) reserveFinalReply(ctx context.Context) bool {
	if modelbudget.LastCoordinatorCall(ctx) {
		return true
	}
	if !a.run.reserve.SharedDeliveryDue(ctx) {
		return false
	}
	c := protocol.CoordinationFromContext(ctx)
	group := c.GroupID
	if group == "" {
		group, _ = a.deps.ctxMgr.ActivePlanStatus()
	}
	return !a.planBusy(c, group)
}

func (r *modelRunner) prepareDeliveryRequest(ctx context.Context, req contextmgr.ModelRequest, firstRecovery bool) (llmstream.LLMCallOptions, error) {
	a := r.agent
	a.run.deliveryOnly = true
	req.HandoffOnly = true
	req.Tools = nil
	prompt := deliveryPrompt
	if firstRecovery {
		prompt = recoveryPrompt + " " + deliveryPrompt
	}
	req.ExtraMessages = []types.Message{{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: prompt}}
	messages, opts, err := llmstream.PrepareRequest(ctx, a.deps.llmClient, a.deps.ctxMgr, req)
	return llmstream.LLMCallOptions{Ctx: ctx, Messages: messages, Request: opts}, err
}

func (s *runState) observeDelivery(results []core.ToolCallResult) {
	d := &s.delivery
	before := d.ChangedToolCalls
	for _, r := range results {
		if r.Evidence.FileChanged {
			d.ChangedToolCalls++
		}
	}
	if d.ChangedToolCalls != before {
		// Parallel results in this batch have no reliable ordering.
		d.PassedTests, d.FailedTests = 0, 0
		return
	}
	for _, r := range results {
		for _, x := range r.Evidence.Executions {
			p := x.Process
			if x.Tool != "shell" || p.NoTestsRun {
				continue
			}
			switch p.TestOutcome {
			case "pass":
				if r.Error == "" && x.Status == "success" && p.SuccessfulCheck() && x.RawComplete && !x.Artifact.Incomplete {
					d.PassedTests++
				}
			case "fail":
				d.FailedTests++
			}
		}
	}
}
