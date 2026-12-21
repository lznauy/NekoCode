package executor

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"nekocode/internal/filelock"
	"nekocode/protocol"
	"nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/execution"
	"nekocode/tools/permission"
	"nekocode/tools/workspace"
)

// Bound only by the executor after the proxy captures its implementation.
type mcpBindingKey struct{}

func (e *Executor) executeOne(ctx context.Context, tc core.ToolCallItem) (result core.ToolCallResult) {
	ctx = tc.InvocationContext(ctx)
	record := callRecord{call: tc, stage: "lookup", evidence: protocol.ToolEvidence{Schema: 1}}
	defer func() { record.finish(e, ctx, &result) }()
	result.ID = tc.ID
	result.Name, _ = tc.Effective()
	if err := ctx.Err(); err != nil {
		record.stage = "dispatch"
		result.Error = err.Error()
		return result
	}
	entry, err := e.registry.Lookup(tc.Name)
	if err != nil {
		result.Error = err.Error()
		return result
	}

	record.stage = "mode"
	entry = e.toolPolicy().bindEntry(entry)
	ctx, tool, err := e.bindTool(ctx, &record.call, entry)
	result.Name, _ = record.call.Effective()
	if err != nil {
		result.Error = err.Error()
		return result
	}
	record.call = e.applySandboxProfile(record.call)
	phase, confirm := e.callbacks()
	confirm = e.observeConfirm(ctx, confirm)
	if phase != nil {
		phase(protocol.PhaseRunning + " " + result.Name)
	}
	if err := e.toolPolicy().check(record.call.Name, entry); err != nil {
		result.Error = err.Error()
		return result
	}
	approval, err := e.authorizeCall(ctx, &record, entry, confirm)
	if err != nil {
		result.Error = err.Error()
		return result
	}

	record.stage = "checkpoint"
	if approval.policy != nil && !approval.policy.current(e) {
		result.Error = errApprovalContextChanged.Error()
		return result
	}
	targets := approval.fileTargets
	mutating := record.call.Name == "write" || record.call.Name == "edit"
	if (mutating || record.call.Name == "read") && len(targets) == 1 {
		release, err := filelock.LockToolPath(ctx, targets[0].canonical, mutating)
		if err != nil {
			result.Error = err.Error()
			return result
		}
		defer release()
	}
	if cp := e.state.Checkpoints; cp != nil && mutating && len(targets) == 1 {
		// Waiting for the file lock can outlive the approval.
		if err := approval.validateDispatch(ctx, e); err != nil {
			result.Error = err.Error()
			return result
		}
		path := targets[0].canonical
		if err := cp.Capture(path); err != nil {
			result.Error = err.Error()
			return result
		}
		defer func() {
			if err := cp.Finalize(path); err != nil {
				failure := fmt.Errorf("checkpoint finalization for %s failed; inspect the file before retrying: %w", path, err)
				if result.Error != "" {
					result.Error += "\n"
				}
				result.Error += failure.Error()
				record.cause = errors.Join(record.cause, failure)
			}
		}()
	}

	record.stage = "dispatch"
	if err := approval.validateDispatch(ctx, e); err != nil {
		result.Error = err.Error()
		return result
	}
	output, execErr := record.invoke(e, ctx, func() (core.ToolOutput, error) {
		toolCtx := e.toolContext(ctx)
		return tool.Execute(toolCtx, record.call.Args)
	})
	e.noteExecutedShell(record.call)
	if execErr != nil {
		retry, failure := e.tryPermissionEscalation(ctx, &record, entry.Privileged, execErr, confirm, approval)
		if failure != nil {
			switch failure.reason {
			case failRetryCancelled:
				record.cause = errors.Join(record.cause, failure.cause)
			case failRetryError:
				output = retry
			}
			result.Error = failure.Error()
			if output.Text != "" {
				result.Error += "\nOutput:\n" + output.Text
			}
			result.Artifact, result.Process = output.Artifact, output.Process
			return result
		}
		output = retry
	}
	result.Output, result.DisplayDiff = output.Text, output.DisplayDiff
	result.Artifact, result.ReadID, result.Process = output.Artifact, output.ReadID, output.Process
	return result
}

// Resolve the governance identity before checking roles, then bind the
// concrete implementation used for both the compose check and execution.
func (e *Executor) bindTool(ctx context.Context, tc *core.ToolCallItem, entry tools.Entry) (context.Context, core.Tool, error) {
	if entry.ResolveTarget != nil {
		tc.EffectiveName, tc.EffectiveArgs = "", nil
		if target, ok := entry.ResolveTarget(tc.Args); ok {
			tc.EffectiveName = target.Name
			tc.EffectiveArgs = target.Args
		}
	}
	resultName, _ := tc.Effective()
	if err := e.toolPolicy().checkRole(resultName); err != nil {
		return ctx, nil, err
	}
	if tc.FromCompose {
		if _, ok := entry.Tool.(core.Composable); !ok {
			return ctx, nil, errors.New("tool is unavailable in compose")
		}
	}
	tool := entry.Tool
	if binder, ok := tool.(interface {
		BindCall(map[string]any) (core.Tool, string)
	}); ok {
		var binding string
		tool, binding = binder.BindCall(tc.Args)
		ctx = context.WithValue(ctx, mcpBindingKey{}, binding)
	}
	if tc.FromCompose {
		if guard, ok := tool.(interface{ CheckCompose(map[string]any) error }); ok {
			if err := guard.CheckCompose(tc.Args); err != nil {
				return ctx, nil, err
			}
		}
	}
	return ctx, tool, nil
}

// Preserve the exact call used for workspace checks and both physical
// executions. Only policy evaluation sees the resolved file targets.
func (e *Executor) authorizeCall(ctx context.Context, record *callRecord, entry tools.Entry, confirm protocol.ConfirmFunc) (approval escalationApproval, err error) {
	record.stage = "permission"
	e.fnMu.RLock()
	prepareMode := e.preparePermissionMode
	e.fnMu.RUnlock()
	if prepareMode != nil {
		if err := prepareMode(); err != nil {
			return approval, fmt.Errorf("cannot update worker permission scope: %w", err)
		}
	}

	// Keep the input bound to the event as well as the resolved execution target.
	if len(permission.FileToolTargets(record.call.Name, record.call.Args)) > 0 {
		if input := core.JSONArgs(record.call.Args); input != nil {
			record.requestHash = core.EvidenceHash(input)
		}
	}
	record.call = e.normalizeFilePolicyPath(record.call)
	imageInput := record.call.Name == "image_understand"
	// Image planning hashes the file. Reject it lexically before that read.
	// Other tools must pass lexical policy before any path resolution.
	if imageInput {
		record.stage = "workspace"
		record.call, err = e.ensureWorkspaceAccess(ctx, record.call, confirm)
		if err != nil {
			return approval, err
		}
	}
	record.stage = "permission"
	predicted := e.permissionRequestFromEntry(entry, record.call.Args)
	dec := e.evaluatePermission(ctx, record.call, predicted)
	policyCall := record.call
	if !dec.block && !imageInput {
		record.stage = "workspace"
		lexical := permission.FileToolTargets(record.call.Name, record.call.Args)
		record.call, err = e.ensureWorkspaceAccess(ctx, record.call, confirm)
		if err != nil {
			return approval, err
		}
		policyCall, approval.fileTargets, err = e.bindFilePolicyCall(record.call)
		if err != nil {
			return approval, err
		}
		if !slices.Equal(lexical, permission.FileToolTargets(policyCall.Name, policyCall.Args)) {
			resolved := e.evaluatePermission(ctx, policyCall, predicted)
			dec = dec.forResolvedTarget(resolved, policyCall.Args)
		}
	}
	if dec.block {
		e.observePermissionDenial(ctx, record.call, dec.reason, predicted)
		record.denied = true
		return approval, errors.New(dec.reason)
	}

	record.stage = "permission"
	approval.policy, approval.jevSafe = dec.policy, dec.jevSafe
	if !dec.prompt {
		return approval, nil
	}
	if confirm == nil {
		record.denied = true
		return approval, errApprovalUnavailable
	}
	reply := e.promptConfirm(policyCall, confirm, predicted, dec)
	if reply.err != nil {
		return approval, reply.err
	}
	if !reply.Allowed {
		record.denied = true
		return approval, errors.New("permission denied by user; do not retry the same request — change your approach or ask the user how to proceed")
	}
	if err := ctx.Err(); err != nil {
		record.stage = "dispatch"
		return approval, err
	}
	if err := validateFileTargetBinding(approval.fileTargets); err != nil {
		return approval, err
	}
	if reply.Remember {
		if err := e.rememberApprovedRules(reply.policy, reply.rules); err != nil {
			return approval, fmt.Errorf("cannot save permanent approval; command was not executed: %w. Fix the permissions file or choose allow once; do not retry automatically", err)
		}
	}
	// Prediction confers authority only after the combined prompt was approved.
	approval.predicted, approval.remember = predicted, reply.Remember
	return approval, nil
}

func (a escalationApproval) validateDispatch(ctx context.Context, e *Executor) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateFileTargetBinding(a.fileTargets); err != nil {
		return err
	}
	if a.policy != nil && !a.policy.current(e) {
		return errApprovalContextChanged
	}
	return nil
}

func (e *Executor) callbacks() (protocol.PhaseFunc, protocol.ConfirmFunc) {
	e.fnMu.RLock()
	phase := e.phaseFn
	e.fnMu.RUnlock()
	return phase, e.ConfirmFn()
}

func (e *Executor) toolContext(ctx context.Context) context.Context {
	return workspace.WithManager(core.WithOutputStore(execution.WithExecutionState(ctx, e.state), e.state.OutputStore), e.workspace)
}

// AllowOutputFile grants access to one generated artifact, never the shared
// directory containing other sessions' results.
func (e *Executor) AllowOutputFile(path string) error {
	return e.workspace.AllowOutputFile(path)
}
