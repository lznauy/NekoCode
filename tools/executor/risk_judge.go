package executor

import (
	"context"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/permission"
)

// jevSafeVerdict reports whether the auto-mode risk judge explicitly passed
// this call and no rule prompt/block overrode it — the condition the
// privileged escalation consults to skip a redundant capability dialog.
func jevSafeVerdict(verdict permission.JudgeVerdict, decision permissionDecision) bool {
	return verdict == permission.JudgeSafe && !decision.prompt && !decision.block
}

// annotateJevVerdict surfaces the judge result independently of tool output.
func (e *Executor) annotateJevVerdict(ctx context.Context, tc core.ToolCallItem, verdict permission.JudgeVerdict, decision permissionDecision) {
	if decision.block {
		return
	}
	if verdict == permission.JudgeSafe && !decision.prompt {
		e.emitPreview(ctx, tc, protocol.ToolDecisionJevSafe)
	} else if verdict == permission.JudgeDangerous && decision.prompt {
		e.emitPreview(ctx, tc, protocol.ToolDecisionJevDangerous)
	} else if verdict == permission.JudgeFailed {
		e.emitPreview(ctx, tc, protocol.ToolDecisionJevFailed)
	}
}

// noteExecutedShell reports executed shell commands to the registered hook so
// the risk judge's later verdicts carry session context.
func (e *Executor) noteExecutedShell(tc core.ToolCallItem) {
	if tc.Name != "shell" {
		return
	}
	e.fnMu.RLock()
	hook := e.shellExecutedHook
	e.fnMu.RUnlock()
	if hook == nil {
		return
	}
	if cmd, _ := tc.Args["command"].(string); cmd != "" {
		hook(cmd)
	}
}

// webGateReason is the approval-dialog reason shown when the auto-mode URL
// gate forces a fetch back to the normal ask.
const webGateReason = "jev: URL judged risky by the risk judge"

// applyAutoWebGate is the auto-mode safety net for web fetches: a fetch the
// rules allow is still judged once, and a confidently-suspicious URL drops
// back to the normal ask. Judge unavailable or undecided keeps the rule's
// decision (fail open to the rule, fail closed to prompting only on a clear
// dangerous verdict). Full-takeover mode is untouched.
func (e *Executor) applyAutoWebGate(ctx context.Context, decision permissionDecision, tc core.ToolCallItem) permissionDecision {
	if decision.block || decision.prompt {
		return decision
	}
	e.fnMu.RLock()
	judge := e.webAutoJudge
	e.fnMu.RUnlock()
	if e.PermissionMode() != permission.ModeAuto || judge == nil {
		return decision
	}
	if !isWebFetchTool(tc.Name) {
		return decision
	}
	url, _ := tc.Args["url"].(string)
	if url == "" {
		return decision
	}
	dangerous, ok := judge(ctx, url)
	if !ok {
		e.emitPreview(ctx, tc, protocol.ToolDecisionJevURLUnavailable)
		return decision
	}
	if dangerous {
		e.emitPreview(ctx, tc, protocol.ToolDecisionJevURLRisky)
		return permissionDecision{
			prompt:     true,
			promptTool: tc.Name,
			promptArgs: tc.Args,
			approval:   &protocol.ApprovalContext{Risk: webGateReason, Reason: webGateReason, Scope: protocol.ApprovalScopeOnce},
		}
	}
	// The gate consulted the judge and the URL passed: surface that too,
	// otherwise auto-mode URL approvals are indistinguishable from rule
	// allows.
	e.emitPreview(ctx, tc, protocol.ToolDecisionJevURLSafe)
	return decision
}
