package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"nekocode/protocol"
	tools "nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/netpolicy"
	"nekocode/tools/permission"
)

type escalationFailReason int

const (
	failOriginal        escalationFailReason = iota // no privileged retry is applicable
	failDeniedByRule                                // an explicit deny rule blocks this capability
	failNoConfirmFn                                 // no UI callback wired (subagent / headless)
	failUserDenied                                  // user dismissed the confirm dialog
	failRetryCancelled                              // context ended before the privileged retry
	failRetryError                                  // ExecuteWithPermission ran but returned an error
	failSaveApproval                                // permanent capability approval could not be saved
	failPermissionStore                             // capability rules could not be read
	failApprovalContext                             // project or policy changed during approval
	failFileTarget                                  // approved file target changed before dispatch
)

// A failed retry keeps the physical cause separate from the explanation
// returned to the model. A nil failure always means a completed invocation.
type escalationFailure struct {
	reason escalationFailReason
	cause  error
}

func (e *Executor) tryPermissionEscalation(ctx context.Context, record *callRecord, privileged tools.PrivilegedFunc, execErr error, confirm protocol.ConfirmFunc, approved escalationApproval) (core.ToolOutput, *escalationFailure) {
	var permErr core.PermissionError
	if privileged == nil || !errors.As(execErr, &permErr) {
		return core.ToolOutput{}, &escalationFailure{failOriginal, execErr}
	}
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, &escalationFailure{failRetryCancelled, err}
	}

	tc := record.call
	req := permErr.PermissionRequest()
	policy := e.permissionSnapshot()
	if approved.policy != nil && !approved.policy.current(e) {
		return core.ToolOutput{}, &escalationFailure{failApprovalContext, errApprovalContextChanged}
	}
	if approved.fileTargets == nil {
		var err error
		_, approved.fileTargets, err = e.bindFilePolicyCall(tc)
		if err != nil {
			return core.ToolOutput{}, &escalationFailure{failFileTarget, err}
		}
	}
	// An explicit deny or an unreadable store blocks every approval path.
	checkGrant := func() (bool, *escalationFailure) {
		if policy.store == nil {
			return false, nil
		}
		decision := policy.store.Decide(tc.Name, req)
		if decision.Err != nil {
			return false, &escalationFailure{failPermissionStore, decision.Err}
		}
		if decision.Deny {
			e.observePermissionDenial(ctx, tc, "denied by capability rule", &req)
			return false, &escalationFailure{failDeniedByRule, execErr}
		}
		return decision.Allow, nil
	}
	allowed, failure := checkGrant()
	if failure != nil {
		return core.ToolOutput{}, failure
	}

	remember := false
	switch {
	case policy.mode == permission.ModeFull || allowed:
		// Existing authority needs no new grant.
	case approved.requestCoveredBy(req):
		remember = approved.remember
	case approved.jevSafe && e.PermissionMode() == permission.ModeAuto:
		// The earlier verdict only applies while auto mode remains active.
	default:
		if confirm == nil {
			return core.ToolOutput{}, &escalationFailure{failNoConfirmFn, execErr}
		}
		approval := approvalContextFromPermission(req)
		if approval.CanRemember() {
			approval.RememberWorkspace = policy.workspace
		}
		prompt := protocol.NewApprovalRequest(tc.Name, protocol.ApprovalArgs(tc.Args), protocol.ConfirmKindPermission, approval)
		prompt.CallID = tc.ID
		canRemember := prompt.Approval.CanRemember()
		reply := confirm(prompt)
		if err := ctx.Err(); err != nil {
			return core.ToolOutput{}, &escalationFailure{failRetryCancelled, err}
		}
		if !reply.Allowed {
			return core.ToolOutput{}, &escalationFailure{failUserDenied, execErr}
		}
		if !policy.current(e) {
			return core.ToolOutput{}, &escalationFailure{failApprovalContext, errApprovalContextChanged}
		}
		remember = canRemember && reply.Remember
		// A denial or revocation may arrive while the approval is open.
		if _, failure := checkGrant(); failure != nil {
			if remember && failure.reason == failPermissionStore {
				failure.reason = failSaveApproval
			}
			return core.ToolOutput{}, failure
		}
	}

	// A prompt or a grant write may outlive the call. Recheck before saving
	// authority and again immediately before dispatch.
	checkRetry := func() *escalationFailure {
		if err := ctx.Err(); err != nil {
			return &escalationFailure{failRetryCancelled, err}
		}
		if !policy.current(e) {
			return &escalationFailure{failApprovalContext, errApprovalContextChanged}
		}
		if err := validateFileTargetBinding(approved.fileTargets); err != nil {
			return &escalationFailure{failFileTarget, err}
		}
		if approved.policy != nil && !approved.policy.current(e) {
			return &escalationFailure{failApprovalContext, errApprovalContextChanged}
		}
		return nil
	}
	if failure := checkRetry(); failure != nil {
		return core.ToolOutput{}, failure
	}
	if remember {
		if err := e.rememberPermissionFor(policy, tc.Name, req); err != nil {
			return core.ToolOutput{}, &escalationFailure{failSaveApproval, err}
		}
		if failure := checkRetry(); failure != nil {
			return core.ToolOutput{}, failure
		}
	}
	callCtx := e.toolContext(ctx)
	out, err := record.invoke(e, callCtx, func() (core.ToolOutput, error) {
		return privileged(callCtx, tc.Args, req)
	})
	if err != nil {
		return out, &escalationFailure{failRetryError, err}
	}
	return out, nil
}

// Report the actual retry error after execution. Never ask the model to
// reopen a confirmation that the user has already answered.
func (f *escalationFailure) Error() string {
	var caps string
	switch f.reason {
	case failDeniedByRule, failUserDenied, failNoConfirmFn:
		var permissionErr core.PermissionError
		if errors.As(f.cause, &permissionErr) {
			caps = strings.Join(permissionErr.PermissionRequest().Capabilities, `", "`)
		}
	}
	switch f.reason {
	case failUserDenied:
		if caps != "" {
			return fmt.Sprintf("permission denied by user (capabilities: %s); do not retry the same capability request without a change in approach.", caps)
		}
		return "permission denied by user"
	case failNoConfirmFn:
		if caps != "" {
			return fmt.Sprintf("no approval available in this runtime for capabilities [%s]; retry without those capabilities or skip the action.", caps)
		}
		return errApprovalUnavailable.Error()
	case failDeniedByRule:
		return fmt.Sprintf("denied by permission rule for capabilities [%s]", caps)
	case failApprovalContext:
		return "approval context changed; privileged execution was not started; do not retry automatically"
	case failRetryCancelled:
		return f.cause.Error()
	case failFileTarget:
		return "privileged execution was not started: " + f.cause.Error()
	case failPermissionStore:
		return fmt.Sprintf("cannot read capability permission rules; privileged execution was not started: %v; do not retry automatically", f.cause)
	case failSaveApproval:
		return fmt.Sprintf("cannot save permanent capability approval; privileged execution was not started: %v. Fix the permissions file or choose allow once; do not retry automatically.", f.cause)
	case failRetryError:
		return fmt.Sprintf("sandbox/privileged execution failed: %s. Pick a different approach (e.g. drop the capability, run a read-only alternative, or skip).", f.cause.Error())
	}
	return f.cause.Error()
}

func (e *Executor) permissionAllowed(toolName string, req core.PermissionRequest) bool {
	e.fnMu.RLock()
	store := e.permStore
	e.fnMu.RUnlock()
	if store == nil {
		return false
	}
	decision := store.Decide(toolName, req)
	return decision.Err == nil && decision.Allow && !decision.Deny
}

// rememberPermissionFor persists a capability grant only for an explicit
// remembered approval. One-time approvals remain bound to the current call.
// Host execution is persistable too: jev-safe can grant it automatically, so
// refusing to remember an explicit user "always allow" trusted the machine
// more than its owner. Deny rules and jev verdicts still apply on top of any
// remembered grant.
func (e *Executor) rememberPermissionFor(policy permissionSnapshot, toolName string, req core.PermissionRequest) error {
	e.fnMu.Lock()
	defer e.fnMu.Unlock()
	if !policy.currentLocked(e) {
		return errApprovalContextChanged
	}
	if policy.store == nil || req.Scope == string(protocol.ApprovalScopeOnce) {
		return nil
	}
	if err := policy.store.Allow(toolName, req); err != nil {
		return fmt.Errorf("persist capability approval: %w", err)
	}
	return nil
}

func approvalContextFromPermission(req core.PermissionRequest) *protocol.ApprovalContext {
	domains, _ := netpolicy.FromDetails(req.Details)
	denied, _ := netpolicy.DeniedFromDetails(req.Details)
	context := &protocol.ApprovalContext{
		Source:          "capability",
		OutboundDomains: domains,
		DeniedDomains:   denied,
		Reason:          req.Reason,
		Capabilities:    append([]string(nil), req.Capabilities...),
		Scope:           protocol.ApprovalScope(req.Scope),
		WritePaths:      permission.NormalizeWritePaths(req.WritePaths),
	}
	if workspace, ok := req.Details["workspace"].(string); ok {
		context.Workspace = workspace
	}
	if sandbox, ok := req.Details["sandbox"].(string); ok {
		context.Sandbox = sandbox
	}
	return context
}
