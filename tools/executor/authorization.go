package executor

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/permission"
)

// permissionDecision is the outcome of evaluating the engine for one call.
type permissionDecision struct {
	mcpBinding   string
	mandatoryAsk bool
	block        bool
	reason       string
	prompt       bool
	promptTool   string
	promptArgs   map[string]any
	approval     *protocol.ApprovalContext
	policy       *permissionSnapshot
	// jevSafe records that the auto-mode risk judge vetted this call's
	// content and no rule prompted — the same verdict that silently passes
	// the pre-execution check. The privileged escalation consults it so a
	// judge-approved command does not hit a second, redundant approval
	// dialog just for its capability grant.
	jevSafe bool
}

// A resolved deny wins. Otherwise an explicit ask on the alias still applies,
// using the actual destination and the policy that evaluated it.
func (lexical permissionDecision) forResolvedTarget(resolved permissionDecision, args map[string]any) permissionDecision {
	if resolved.block || !lexical.prompt || !lexical.mandatoryAsk {
		return resolved
	}
	lexical.promptArgs = args
	lexical.policy = resolved.policy
	return lexical
}

// CanReadWithoutApproval applies the current read policy to one path without
// prompting or granting access. The caller must still enforce workspace roots.
func (e *Executor) CanReadWithoutApproval(ctx context.Context, path string) bool {
	if !e.registry.Has("read") || e.CheckToolPolicy("read") != nil {
		return false
	}
	call := core.ToolCallItem{Name: "read", Args: map[string]any{"path": path}}
	decision := e.evaluatePermission(ctx, e.normalizeFilePolicyPath(call), nil)
	return !decision.block && !decision.prompt
}

// CheckPatchWrites never grants access implicitly. A patch may create, replace
// or delete a file, so both file mutation policies must allow every target.
func (e *Executor) CheckPatchWrites(ctx context.Context, paths []string) error {
	policy := e.permissionSnapshot()
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		args := map[string]any{"path": path}
		for _, name := range []string{"write", "edit"} {
			call := core.ToolCallItem{Name: name, Args: args}
			d := e.evaluatePermission(ctx, call, nil)
			if d.block {
				return fmt.Errorf("patch target %q: %s", path, d.reason)
			}
			if d.prompt {
				return fmt.Errorf("patch target %q requires %s approval", path, name)
			}
		}
		safe, _, allowed, err := e.workspace.CheckWrite(path)
		if err != nil {
			return err
		}
		if !allowed || safe != path {
			return fmt.Errorf("patch target is outside the writable workspace or resolves to another path: %q", path)
		}
	}
	if !policy.current(e) {
		return errApprovalContextChanged
	}
	return nil
}

// evaluatePermission runs the rule engine and either blocks, prompts, or
// allows the call. If no explicit rule matched (engine fell to its default
// effect) AND a predicted capability grant already covers the call, we skip
// the basic prompt. Explicit ask rules (rm *, git push *, ...) always win:
// they are command-level safety prompts the user opted into, orthogonal to
// capability grants, so a net.outbound grant MUST NOT silence an "ask rm *".
func (e *Executor) evaluatePermission(ctx context.Context, tc core.ToolCallItem, predictedReq *core.PermissionRequest) (decision permissionDecision) {
	policy := e.permissionSnapshot()
	defer func() { decision.policy = &policy }()
	engine, ws, home := policy.engine, policy.workspace, policy.home
	if cmd, ok := shellCommandForPolicy(tc); ok {
		if decision, hit := e.evaluateAs(ctx, engine, ws, home, "shell", map[string]any{"command": cmd}, tc, predictedReq, permission.EffectAsk); hit {
			return decision
		}
	}

	// Delegating tools are evaluated against the effective target attached to
	// their registry entry. The runner does not know concrete proxy protocols.
	if tc.EffectiveName != "" {
		if decision, hit := e.evaluateAs(ctx, engine, ws, home, tc.EffectiveName, tc.EffectiveArgs, tc, predictedReq, permission.EffectAsk); hit {
			return decision
		}
	}

	callInfo := permission.BuildCallInfo(tc.Name, tc.Args, ws, home)
	dec := engine.EvaluateContext(ctx, tc.Name, callInfo, defaultPermissionEffect(tc.Name))
	decision = e.applyAutoWebGate(ctx, e.permissionDecisionForRule(dec, tc, predictedReq), tc)
	e.annotateJevVerdict(ctx, tc, dec.Assessment.Verdict, decision)
	decision.jevSafe = jevSafeVerdict(dec.Assessment.Verdict, decision)
	return decision
}

// evaluateAs evaluates the engine under an effective tool identity (shell
// with its command, or a capability call's mcp__server__tool target). A
// block/prompt decision is annotated with that identity so the confirm
// dialog and remembered rules name the real tool, and hit is true; an
// allowed call reports hit=false so the caller can fall through.
func (e *Executor) evaluateAs(ctx context.Context, engine *permission.Engine, ws, home, name string, args map[string]any, tc core.ToolCallItem, predictedReq *core.PermissionRequest, fallback permission.Effect) (permissionDecision, bool) {
	callInfo := permission.BuildCallInfo(name, args, ws, home)
	binding, _ := ctx.Value(mcpBindingKey{}).(string)
	callInfo["mcp_binding"] = binding
	dec := engine.EvaluateContext(ctx, name, callInfo, fallback)
	decision := e.permissionDecisionForRule(dec, tc, predictedReq)
	if !decision.block && !decision.prompt {
		// A concrete allow for the delegated target is final. Falling through
		// would evaluate the proxy name as well and could re-prompt for
		// "capability" even though mcp__server__tool was explicitly allowed.
		if dec.Effect == permission.EffectAllow {
			decision = e.applyAutoWebGate(ctx, decision, tc)
			e.annotateJevVerdict(ctx, tc, dec.Assessment.Verdict, decision)
			decision.jevSafe = jevSafeVerdict(dec.Assessment.Verdict, decision)
			return decision, true
		}
		return permissionDecision{}, false
	}
	e.annotateJevVerdict(ctx, tc, dec.Assessment.Verdict, decision)
	decision.mcpBinding = binding
	decision.promptTool = name
	decision.promptArgs = args
	return decision, true
}

func (e *Executor) permissionDecisionForRule(dec permission.Decision, tc core.ToolCallItem, predictedReq *core.PermissionRequest) permissionDecision {
	switch dec.Effect {
	case permission.EffectDeny:
		reason := "denied by permission rule"
		if dec.Rule.Tool == "shell" && dec.Rule.Source == "builtin" && dec.Rule.Literal != "" && dec.Rule.Specifier == "" {
			reason = "denied by rule shell: " + permission.UnsupportedIndirectReason
		} else if dec.Rule.Tool != "" {
			reason = "denied by rule " + dec.Rule.Tool + "(" + dec.Rule.Specifier + ")"
		}
		return permissionDecision{block: true, reason: reason}
	case permission.EffectAsk:
		// Full-takeover mode: asks become silent allows. Deny rules above
		// still block — they are hard rules, not approvals.
		if e.FullAccess() {
			return permissionDecision{}
		}
		// Only skip the basic prompt when (a) the engine fell through to its
		// default effect (no explicit rule matched — dec.Rule.Tool == ""),
		// (b) no verdict reason is attached (a judge "dangerous" verdict must
		// still prompt even when a grant covers the call), and (c) a
		// predicted capability request is already covered by a grant.
		// Otherwise the user's explicit command-level ask must be honored.
		if predictedReq != nil && dec.Rule.Tool == "" && !dec.Assessment.RequiresApproval() &&
			dec.Assessment.Verdict == permission.JudgeNotRun && dec.Assessment.Reason == "" && e.permissionAllowed(tc.Name, *predictedReq) {
			return permissionDecision{}
		}
		approval := approvalContextFromAssessment(dec.Assessment)
		if approval == nil {
			approval = &protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}
		}
		switch {
		case dec.Rule.Tool != "":
			approval.Source = "user_rule"
			if dec.Rule.Source == "builtin" {
				approval.Source = "builtin_rule"
			}
			approval.Rule = dec.Rule.Tool + "(" + dec.Rule.Specifier + ")"
			if dec.Rule.Effect == permission.EffectAsk && dec.Rule.Source != "builtin" {
				approval.Scope = protocol.ApprovalScopeOnce
				approval.Reason = "explicit ask rule requires approval on every call"
			}
		case dec.Assessment.Verdict != permission.JudgeNotRun:
			approval.Source = "jev"
		case dec.Assessment.RequiresApproval():
			approval.Source = "shell_structure"
		default:
			approval.Source = "default_policy"
		}
		return permissionDecision{
			mandatoryAsk: dec.Rule.Tool != "" && dec.Rule.Effect == permission.EffectAsk && dec.Rule.Source != "builtin",
			prompt:       true,
			promptTool:   tc.Name,
			promptArgs:   tc.Args,
			approval:     approval,
		}
	default:
		return permissionDecision{}
	}
}

func approvalContextFromAssessment(assessment permission.CallAssessment) *protocol.ApprovalContext {
	// No signals and no reason means nothing to explain. A reason without
	// signals still surfaces: the auto-mode judge's verdict ("jev: judged
	// dangerous") is pure reason, and the dialog must show why it asked.
	if !assessment.RequiresApproval() && assessment.Reason == "" {
		return nil
	}
	context := &protocol.ApprovalContext{
		Risk:       assessment.Reason,
		Reason:     assessment.Reason,
		Structures: append([]string(nil), assessment.Signals...),
		Scope:      protocol.ApprovalScopeProject,
	}
	if slices.Contains(assessment.Signals, string(permission.ShellUnparseable)) {
		context.Scope = protocol.ApprovalScopeOnce
	}
	return context
}

func shellCommandForPolicy(tc core.ToolCallItem) (string, bool) {
	if tc.Name == "shell" {
		cmd, _ := tc.Args["command"].(string)
		cmd = strings.TrimSpace(cmd)
		return cmd, cmd != ""
	}
	return "", false
}

// permissionEngine returns the configured engine plus workspace/home. The
// default engine is created by NewExecutor and contains builtin rules.
func (e *Executor) permissionEngine() (*permission.Engine, string, string) {
	policy := e.permissionSnapshot()
	return policy.engine, policy.workspace, policy.home
}

// defaultPermissionEffect is the fallback effect when no rule matches. The
// Shell is evaluated through command-level shell(...) rules before this
// fallback. Process management defaults to allow because it starts no command.
// Delegated calls are evaluated separately with an ask fallback because the
// runtime cannot make a safety claim about remote capabilities. All ordinary
// non-shell tools default to allow.
func defaultPermissionEffect(toolName string) permission.Effect {
	if toolName == "shell" {
		return permission.EffectAsk
	}
	return permission.EffectAllow
}
