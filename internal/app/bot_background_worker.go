package app

import (
	"context"
	"errors"
	"fmt"
	"slices"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/mode"
	"nekocode/agent/subagent"
	"nekocode/extension/mcp"
	"nekocode/internal/app/delegation"
	"nekocode/internal/cleanup"
	"nekocode/internal/config"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/provider"
	"nekocode/provider/types"
	"nekocode/session"
	tools "nekocode/tools"
	"nekocode/tools/capability"
	"nekocode/tools/catalog"
	toolcore "nekocode/tools/core"
	"nekocode/tools/execution"
	"nekocode/tools/taskbridge"
)

// backgroundWorker captures the dependencies of an admitted task. Keep parent
// Bot and Agent state out of this value, including their turn callbacks.
type backgroundWorker struct {
	cfg          subagent.RunConfig
	spec         taskbridge.TaskSpec
	cwd, group   string
	inputRefs    []string
	resultReader taskbridge.ResultReader

	checkout      taskCheckout
	media         catalog.ToolboxConfig
	binding       string
	services      *mcp.ToolSnapshot
	home          string
	taskRole      protocol.TaskRoleScope
	delegator     types.MessageActor
	inheritTokens func(context.Context) context.Context
	processes     *processMonitor
	parentOutputs *toolcore.OutputStore
	selected      config.ModelConfig
	compaction    provider.LLM
}

func (w *backgroundWorker) run(taskCtx context.Context, background protocol.BackgroundHost) (submitted protocol.BackgroundResult, runErr error) {
	spec, parentID, id := w.spec, w.cfg.SessionID, w.cfg.SubagentID
	taskCtx = protocol.WithTaskRole(w.inheritTokens(taskCtx), w.taskRole)
	// Dependencies are resolved only after admission to an execution slot. The
	// scheduler pins upstream attempts until this task has captured their results.
	local := w.cfg
	taskRefs, taskReader := w.inputRefs, w.resultReader
	if len(spec.After) > 0 {
		var err error
		var taskContext string
		taskRefs, taskReader, taskContext, err = delegation.CaptureDependencies(taskCtx, parentID, spec)
		if err != nil {
			return protocol.BackgroundResult{}, err
		}
		local.Prompt = spec.Prompt + taskContext
	}
	standard, _ := mode.Resolve(mode.Standard)
	taskCtx = mode.WithSnapshot(taskbridge.WithTaskID(taskCtx, id), standard.Snapshot)
	taskCtx = protocol.WithExecutionIdentity(taskCtx, protocol.ExecutionIdentity{RunID: protocol.TaskRunPrefix + id, TaskID: id, AttemptID: protocol.ExecutionFromContext(taskCtx).AttemptID})
	child, err := session.OpenSubagent(parentID, id, w.cwd, spec.ResumeID != "")
	if err != nil {
		return protocol.BackgroundResult{}, err
	}
	defer cleanup.Close(child)
	taskGroup := protocol.CoordinationFromContext(taskCtx).GroupID
	if taskGroup == "" {
		taskGroup = w.group
	}
	if spec.ResumeID == "" {
		// Retain a diagnostic record if checkout setup fails before binding.
		defer func() {
			if runErr != nil {
				runErr = errors.Join(runErr, child.SetGroupID(taskGroup))
			}
		}()
	}
	local.YieldToPeers = backgroundStepYield(taskCtx, background, local.StepCheckpoint)

	if spec.Inspect {
		local.Prompt += `
[Offline verification] Each verify=true command has a fresh cache and scratch directory. Keep fixtures and checks together under $TMPDIR and retain the offline dependency environment.`
	}
	if source, ok := background.(protocol.BackgroundInputSource); ok {
		local.PendingUpdates = source.ApplyUpdates
	}
	var checkout *taskCheckout
	if spec.Isolation == "worktree" {
		checkout = &w.checkout
		local.IsolatedWorkspace = true
	}
	owned, err := openWorkerTools(taskCtx, w.cwd, parentID, id, w.media, checkout)
	if err != nil {
		return protocol.BackgroundResult{}, err
	}
	defer func() { runErr = errors.Join(runErr, owned.Close()) }()
	box, info := owned.box, owned.info
	box.Shell().InspectOnly = spec.Inspect
	delegation.BindResultReader(box, taskReader)
	if slices.Contains(local.Profile.Tools, capability.ToolName) {
		box.Registry.RegisterWithOptions(capability.New(w.services), tools.RegistrationOptions{ResolveTarget: capability.ResolveTarget, DelegationAllowed: true})
	}
	untrack := w.processes.track(parentID, id, box.Shell())
	defer untrack()
	box.WireInteraction(background.Ask, nil)
	local.ConfirmFn = background.Confirm
	if err := w.bindExecution(child, box.Registry, taskRefs, &local); err != nil {
		return protocol.BackgroundResult{}, err
	}
	owned.bind(&local)
	if spec.ResumeID != "" {
		snapshot := child.Snapshot().ContextSnapshot()
		local.ResumeContext = &snapshot
	}
	// Only the immutable output namespace is shared; caches/checkpoints and
	// parent model-usage callbacks belong to the foreground turn.
	local.ToolState = execution.NewExecutionState()
	local.ToolState.OutputStore = w.parentOutputs
	setup := workerSetup(taskGroup, &local, spec, info, taskRefs)
	child.SetDelegator(w.delegator)
	if err := child.BeginBackgroundWithSetup(setup, protocol.ExecutionFromContext(taskCtx).AttemptID, local.Profile.Name, spec.Prompt, local.SkillNames, spec.Title); err != nil {
		return protocol.BackgroundResult{}, err
	}
	return runBackgroundWorker(taskCtx, background, child, local, spec.Prompt, info, setup.WorkspaceKind, subagent.Config{LLM: workerModel(w.selected), Tools: box.Registry, CompactionModel: w.compaction})
}

func runBackgroundWorker(taskCtx context.Context, background protocol.BackgroundHost, child *session.SubagentSession, local subagent.RunConfig, promptText string, info worktree.Info, workspaceKind string, engine subagent.Config) (protocol.BackgroundResult, error) {
	id := local.SubagentID
	var submitted protocol.BackgroundResult
	sink, _ := background.(protocol.BackgroundUsageSink)
	seq, err := delegation.BindAttempt(&local, child, sink)
	if err != nil {
		return protocol.BackgroundResult{}, err
	}
	local.References.Skill = func(name string) (string, bool) {
		for i, n := range local.SkillNames {
			if n == name {
				return local.SkillContents[i], true
			}
		}
		return "", false
	}

	emit := delegation.BindEvents(&local, seq, promptText, background.Step)
	result, err := subagent.New(engine).Run(taskCtx, local)
	if result == nil {
		return protocol.BackgroundResult{}, errors.Join(err, fmt.Errorf("subagent returned no result"))
	}
	output := subagent.FormatResult(result)
	if result.Handoff != nil {
		submitted.Review = &protocol.TaskReview{TaskReport: *result.Handoff, WorkspaceKind: workspaceKind, WorkspacePath: info.Path, WorkspaceBase: info.Base, SourceHead: info.SourceHead}
	}

	if info.Path != "" {
		output += fmt.Sprintf("\n[Worktree retained: %s; workspace_base=%s; source_head=%s; review and apply explicitly for task %s]", info.Path, info.Base, info.SourceHead, id)
	}
	status := result.TerminalStatus(taskCtx, err)
	emit(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentStatus: status, Output: output, Summary: &result.Summary})
	if result.Status == subagent.StatusFailed && err == nil {
		err = fmt.Errorf("subagent failed")
	}
	submitted.Text = output
	return submitted, err
}

// Snapshot the share once. Recomputing it each turn would shrink it as
// the worker spends calls. Only peer presence changes live.
func backgroundStepYield(ctx context.Context, host protocol.BackgroundHost, checkpoint int) func(int) bool {
	budget := modelbudget.FromContext(ctx)
	if budget == nil || checkpoint == 0 {
		return nil
	}
	share := max(checkpoint, budget.Snapshot().WorkRemaining/2)
	peers, known := host.(interface{ HasBudgetPeer() bool })
	return func(step int) bool {
		return step >= share && (!known || peers.HasBudgetPeer())
	}
}
