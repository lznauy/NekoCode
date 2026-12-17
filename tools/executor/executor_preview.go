package executor

import (
	"context"

	"nekocode/protocol"
	tools "nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/permission"
	"nekocode/tools/workspace"
)

func (e *Executor) PreparePreviews(calls []core.ToolCallItem) {
	e.PreparePreviewsContext(context.Background(), calls)
}

// PreparePreviewsContext detaches each call's arguments before storing authorized
// previews. Callers must use the updated slice rather than earlier map aliases.
func (e *Executor) PreparePreviewsContext(ctx context.Context, calls []core.ToolCallItem) {
	for i := range calls {
		calls[i].Args = cloneToolArgs(calls[i].Args)
		calls[i].EffectiveArgs = cloneToolArgs(calls[i].EffectiveArgs)
		if calls[i].Args == nil {
			calls[i].Args = map[string]any{}
		}
		e.preparePreview(ctx, calls[i], "", nil)
	}
}

// Normal previews also refresh the execution arguments without an observer.
// A judge can supply a decision even when the tool has no preview text.
func (e *Executor) emitPreview(ctx context.Context, call core.ToolCallItem, decision protocol.ToolDecision) {
	e.fnMu.RLock()
	emit := e.previewFn
	e.fnMu.RUnlock()
	if emit == nil && decision != "" {
		return
	}
	e.preparePreview(ctx, call, decision, emit)
}

// An unbound _preview string is not a cache of file authority. Registered
// previews are regenerated after checks, including when arguments or policy
// changed. For non-file tools without a registered preview, retain their supplied
// display text only after the same authorization checks.
func (e *Executor) preparePreview(ctx context.Context, call core.ToolCallItem, decision protocol.ToolDecision, emit func(protocol.StepEvent)) {
	supplied, _ := call.Args["_preview"].(string)
	delete(call.Args, "_preview")
	if ctx.Err() != nil {
		return
	}
	policy := e.permissionSnapshot()
	var entry tools.Entry
	if e.registry != nil {
		var err error
		entry, err = e.registry.Lookup(call.Name)
		if err != nil {
			return
		}
		access := e.toolPolicy()
		if access.check(call.Name, entry) != nil {
			return
		}
		if (call.EffectiveName == "" || access.role != nil) && entry.ResolveTarget != nil {
			if target, ok := entry.ResolveTarget(call.Args); ok {
				call.EffectiveName = target.Name
				call.EffectiveArgs = target.Args
			}
		}
	}
	name, _ := call.Effective()
	if e.toolPolicy().checkRole(name) != nil {
		return
	}
	checked := call
	checked.Args = e.lexicalPreviewArgs(policy, call.Name, call.Args)
	if call.EffectiveName != "" {
		checked.EffectiveArgs = e.lexicalPreviewArgs(policy, call.EffectiveName, call.EffectiveArgs)
	}
	if e.previewDenied(policy, checked) {
		return
	}
	var sourceBindings []boundFileTarget
	var ok bool
	sourceBindings, ok = e.resolvePreviewFiles(checked.Name, checked.Args)
	if !ok {
		return
	}
	if checked.EffectiveName != "" {
		var effectiveBindings []boundFileTarget
		effectiveBindings, ok = e.resolvePreviewFiles(checked.EffectiveName, checked.EffectiveArgs)
		if !ok {
			return
		}
		sourceBindings = append(sourceBindings, effectiveBindings...)
	}
	policyCall, bindings, err := e.bindFilePolicyCall(checked)
	if err != nil {
		return
	}
	bindings = append(bindings, sourceBindings...)
	if checked.EffectiveName != "" {
		effectivePolicy, effectiveBindings, err := e.bindFilePolicyCall(core.ToolCallItem{Name: checked.EffectiveName, Args: checked.EffectiveArgs})
		if err != nil {
			return
		}
		policyCall.EffectiveArgs = effectivePolicy.Args
		bindings = append(bindings, effectiveBindings...)
	}
	if e.previewDenied(policy, policyCall) || !policy.current(e) {
		return
	}
	if err := validateFileTargetBinding(bindings); err != nil {
		return
	}
	preview := ""
	if entry.Preview != nil {
		preview = entry.Preview(e.toolContext(ctx), checked.Args)
	} else {
		_, directFile := fileToolAccess(call.Name)
		_, effectiveFile := fileToolAccess(call.EffectiveName)
		if !directFile && !effectiveFile {
			preview = supplied
		}
	}
	if ctx.Err() != nil || !policy.current(e) {
		return
	}
	if err := validateFileTargetBinding(bindings); err != nil {
		return
	}
	if preview != "" && call.Args != nil {
		call.Args["_preview"] = preview
	}
	if emit != nil && (preview != "" || decision != "") {
		emit(protocol.StepEvent{
			Action: protocol.StepActionToolPreview, CallID: call.ID, ToolName: name,
			Output: preview, Decision: decision,
		})
	}
}

// Normalize a policy copy while leaving the proxy's executable protocol intact.
func (e *Executor) lexicalPreviewArgs(policy permissionSnapshot, name string, args map[string]any) map[string]any {
	checked := cloneToolArgs(args)
	if targets := permission.FileToolTargets(name, args); len(targets) > 0 {
		if checked == nil {
			checked = make(map[string]any)
		}
		e.normalizeFileTargets(checked, targets, policy.home)
	}
	return checked
}

func (e *Executor) resolvePreviewFiles(name string, args map[string]any) ([]boundFileTarget, bool) {
	// Image inputs require the media tool's no-follow reader and content-bound
	// approval. There is no generic file-content preview for that entry point.
	if name == "image_understand" {
		return nil, false
	}
	access, _ := fileToolAccess(name)
	var bindings []boundFileTarget
	for _, target := range permission.FileToolTargets(name, args) {
		if target.Path == "" {
			return nil, false
		}
		var safe string
		var allowed bool
		var err error
		if access == workspace.AccessReadWrite {
			safe, _, allowed, err = e.workspace.CheckWrite(target.Path)
		} else {
			safe, _, allowed, err = e.workspace.CheckRead(target.Path)
		}
		if err != nil || !allowed {
			return nil, false
		}
		if safe != target.Path {
			bindings = append(bindings, boundFileTarget{path: target.Path, canonical: safe})
		}
		target.Set(args, safe)
	}
	return bindings, true
}

func (e *Executor) previewDenied(policy permissionSnapshot, call core.ToolCallItem) bool {
	if policy.engine == nil {
		return true
	}
	denied := func(name string, args map[string]any) bool {
		_, hit := policy.engine.DenyRule(name, permission.BuildCallInfo(name, args, policy.workspace, policy.home))
		return hit
	}
	if denied(call.Name, call.Args) {
		return true
	}
	return call.EffectiveName != "" && denied(call.EffectiveName, call.EffectiveArgs)
}
