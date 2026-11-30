package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/google/uuid"

	agentcore "nekocode/bot/agent"
	"nekocode/bot/agent/subagent"
	"nekocode/bot/config"
	ctxmgr "nekocode/bot/contextmgr"
	"nekocode/bot/core/internal/delegation"
	"nekocode/bot/extension/skill"
	"nekocode/bot/extension/tool/builtin/catalog"
	"nekocode/bot/extension/tool/runtime/runner"
	"nekocode/bot/extension/tool/runtime/taskbridge"
	"nekocode/bot/policy"
	"nekocode/bot/prompt"
	"nekocode/bot/provider"
	"nekocode/bot/session"
	"nekocode/bot/worktree"
	interactionmode "nekocode/mode"
	"nekocode/protocol"
	"nekocode/util/filelock"
	"nekocode/util/fs"
	"nekocode/util/modelbudget"
)

func (b *Bot) WireTaskLister(list taskbridge.TaskLister) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.taskLister = list
	b.toolbox.WireTaskLister(list)
}

func (b *Bot) wireTaskTool(parentModel config.ModelConfig, compactionModel provider.LLM, ag *agentcore.Agent) {
	b.toolbox.WireTaskResultReader(func(ctx context.Context, q taskbridge.ResultQuery) (taskbridge.ResultPage, error) {
		return delegation.ReadResult(ctx, b.sess.CurrentID(), q)
	})
	registry := b.toolbox.Registry
	ctxMgr := b.ctxMgr
	modelConfig := b.cfg.Clone()
	compactionWindow := effectiveModelWindow(compactionModelConfig(b.cfg, parentModel))
	autoCompactPercent := b.cfg.EffectiveAutoCompactPercent()

	b.toolbox.WireTaskRunner(func(ctx context.Context, spec taskbridge.TaskSpec) (taskResult *taskbridge.TaskResult, runErr error) {
		if snapshot, ok := interactionmode.FromContext(ctx); ok && snapshot.ID == interactionmode.SuperAgent {
			return b.submitBackgroundTask(ctx, spec, parentModel, modelConfig, compactionModel, ag)
		}
		if spec.ForkID != "" || spec.ReviewPolicy != "" {
			return nil, fmt.Errorf("fork_from and review_policy are available only through task_submit in Super Agent mode")
		}
		// Worker execution uses its profile ceiling, not the coordinator's
		// tool view. Permission inheritance is configured independently below.
		origin := ctx
		workerMode, _ := interactionmode.Resolve(interactionmode.Standard)
		ctx = interactionmode.WithSnapshot(ctx, workerMode.Snapshot)
		parentID := b.sess.CurrentID()
		id := taskbridge.TaskIDFromCtx(ctx)
		savedProfile := ""
		savedIsolation := "shared"
		if spec.ResumeID != "" {
			id = spec.ResumeID
			// Resolve inherited capabilities before opening can repair history.
			metadata, err := session.ReadSubagentMetadata(parentID, id)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil, fmt.Errorf("cannot resume subagent %q: no saved task with this ID in the current parent session; use task_list items[].id, not latest_attempt.id (an execution attempt ID): %w", id, err)
				}
				return nil, err
			}
			if !metadata.AllowsRole(protocol.TaskRoleFromContext(ctx)) {
				return nil, fmt.Errorf("task unavailable in the current role")
			}
			savedProfile = metadata.Profile
			if spec.Skills == nil {
				spec.Skills = metadata.Skills
			}
			if metadata.Isolation != "" {
				savedIsolation = metadata.Isolation
			}
			if spec.Profile == "" {
				spec.Profile = savedProfile
			}
		}
		profile, err := b.ext.AgentProfile(spec.Profile)
		if err != nil {
			return nil, err
		}
		profile, err = delegation.ApplyStepBudget(profile, spec, 0, modelbudget.ParallelStepLimit(ctx))
		if err != nil {
			return nil, err
		}
		if err := profile.CheckSource(origin); err != nil {
			return nil, err
		}
		if spec.ResumeID != "" && savedProfile != profile.Name {
			return nil, fmt.Errorf("cannot change subagent profile on resume: saved %q, resolved %q", savedProfile, profile.Name)
		}
		mode := spec.Isolation
		if spec.ResumeID != "" {
			if mode == "" {
				mode = savedIsolation
			}
			if mode != savedIsolation {
				return nil, fmt.Errorf("cannot change task isolation on resume")
			}
		} else if mode == "" {
			mode = profile.Isolation
		}
		if mode == "" {
			mode = "shared"
		}
		if mode != "shared" && mode != "worktree" {
			return nil, fmt.Errorf("invalid isolation mode")
		}
		if profile.Isolation == "worktree" && mode != "worktree" {
			return nil, fmt.Errorf("profile requires worktree isolation")
		}
		selectedModel, err := delegation.ResolveModel(&modelConfig, parentModel, profile.Model)
		if err != nil {
			return nil, err
		}
		if mode == "worktree" {
			probe := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{
				ImageGenModels: modelConfig.ImageGenModels, ImageUnderstandModels: modelConfig.ImageUnderstandModels,
			})
			if err := errors.Join(checkWorktreeRole(profile, probe.Registry), probe.Close()); err != nil {
				return nil, err
			}
		}
		if id == "" {
			id = uuid.NewString()
		}
		// Establish identity before permissions, callbacks and output namespaces.
		ctx = taskbridge.WithTaskID(ctx, id)
		child, err := session.OpenSubagent(parentID, id, b.cwd, spec.ResumeID != "")
		if err != nil {
			return nil, fmt.Errorf("open subagent session: %w", err)
		}
		defer child.Close()
		confirm := ag.ConfirmFn()
		if confirm != nil {
			hostConfirm := confirm
			confirm = func(request protocol.ConfirmRequest) protocol.ConfirmReply {
				request.SubAgentID = id
				return hostConfirm(request)
			}
		}
		bound, err := bindRoleFromDisk(ctx, profile, b.cwd, "delegated", confirm)
		if err != nil {
			return nil, err
		}
		defer bound.Close()
		profile = bound.Profile
		var additional []string
		for _, name := range spec.Skills {
			if slices.Contains(profile.Skills, name) {
				continue
			}
			if !profile.Package.AllowTaskSkills {
				return nil, fmt.Errorf("role %s does not permit adding workflow %q", profile.Name, name)
			}
			additional = append(additional, name)
		}
		names, contents, err := b.delegatedSkills(additional)
		if err != nil {
			return nil, err
		}
		skillNames := slices.Concat(profile.Skills, names)
		skillContents := slices.Concat(bound.Always, contents)

		runRegistry := registry.Select(profile.Tools)
		var isolated *catalog.Toolbox
		var workInfo worktree.Info
		if mode == "worktree" {
			checkout, err := fs.WorktreeCheckoutPath(parentID, id)
			if err != nil {
				return nil, err
			}
			var release func()
			ctx, release, err = filelock.UseWorkspaceWriter(ctx, b.BackgroundStatePath(parentID), []string{checkout})
			if err != nil {
				return nil, err
			}
			defer release()
			lease, err := acquireTaskWorktree(parentID, id, spec.ResumeID != "")
			if err != nil {
				return nil, err
			}
			defer lease.Close()
			workInfo, err = lease.Open(ctx, b.cwd, id, spec.ResumeID != "")
			if err != nil {
				return nil, fmt.Errorf("open isolated worktree: %w", err)
			}
			workerWorkspace, err := worktreeWorkspace(workInfo.Cwd)
			if err != nil {
				return nil, err
			}
			if err := reserveWorktreeRoots(ctx, workerWorkspace); err != nil {
				return nil, err
			}
			isolated = catalog.NewToolboxWithConfig(catalog.ToolboxConfig{
				Workspace: workerWorkspace, ImageGenModels: modelConfig.ImageGenModels, ImageUnderstandModels: modelConfig.ImageUnderstandModels,
			})
			defer func() {
				if err := isolated.Close(); err != nil {
					runErr = errors.Join(runErr, fmt.Errorf("close isolated tools: %w", err))
				}
			}()
			isolated.WireInteraction(ag.ToolInteraction())
			isolated.SetSessionID(id)
			runRegistry = isolated.Registry.Select(profile.Tools)
		} else {
			outputs := ag.ToolExecutionState().OutputStore
			if outputs == nil {
				return nil, fmt.Errorf("worker output store is unavailable")
			}
			parentDir, err := outputs.Directory()
			if err != nil {
				return nil, err
			}
			output, err := outputs.Child("subagents").Child(id).Directory()
			if err != nil {
				return nil, err
			}
			cache, err := os.UserCacheDir()
			if err != nil {
				return nil, err
			}
			manager, err := registry.Workspace().Delegate(id, output, fs.NekocodeDataDir("sessions"), fs.NekocodeDataDir("images"), filepath.Join(fs.NekocodeHome(), "tmp", "images"), filepath.Join(cache, "nekocode", "shell"), parentDir)
			if err != nil {
				return nil, err
			}
			runRegistry.SetWorkspace(manager)
		}
		selected := skill.NewWithDirs(nil, runRegistry, effectiveModelWindow(selectedModel), nil)
		bound.Install(runRegistry, selected)
		if err := child.SetIsolation(mode); err != nil {
			return nil, err
		}
		// Check the saved workspace and execution binding before creating an
		// attempt, attaching reference readers or restoring model-visible state.
		if isolated != nil {
			if err := child.PrepareHeadWorkspace(workInfo.Base, workInfo.SourceHead); err != nil {
				return nil, err
			}
		}
		binding := delegation.ExecutionBinding(subagent.RunConfig{Profile: profile, SkillNames: skillNames, SkillContents: skillContents}, runRegistry, bound.OnDemand, selectedModel, compactionModelConfig(&modelConfig, parentModel), &modelConfig)
		fingerprint := func(access protocol.AccessObservation) string {
			return delegation.WorkerScope(binding, access, bound.MCP)
		}
		prefix := "shared-workspace/v2:"
		if isolated != nil {
			prefix = "isolated-workspace/v2:"
		}
		var current string
		configureWorker := func(executor *runner.Executor) {
			ag.Executor().ConfigureChildPermissions(executor)
			if isolated != nil {
				executor.SetWorkspace(workInfo.Cwd, b.home)
			} else {
				executor.LimitPermissionMode()
			}
		}
		worker := runner.NewExecutor(runRegistry)
		configureWorker(worker)
		admittedAccess := worker.AccessObservation()
		if digest := fingerprint(admittedAccess); digest != "" {
			current = prefix + digest
		}
		if err := child.BindExecution(current, protocol.TaskRoleFromContext(ctx), nil); err != nil {
			return nil, err
		}
		if current != "" {
			runRegistry.Workspace().BindAdditionalGrants(func(hash string) error {
				access := admittedAccess
				access.WorkspaceHash = hash
				return child.ExpandExecutionBinding(prefix + fingerprint(access))
			})
		}
		var restored *ctxmgr.ManagerSnapshot
		if spec.ResumeID != "" {
			snapshot := child.Snapshot().ContextSnapshot()
			restored = &snapshot
		}
		subLLM := provider.New(provider.Config{
			APIKey: selectedModel.APIKey, BaseURL: selectedModel.BaseURL, Model: selectedModel.Model, Protocol: selectedModel.Protocol,
			Reasoning: resolvedReasoning(selectedModel), MaxTokens: selectedModel.MaxOutputTokens(32768),
		})
		engine := subagent.New(subagent.Config{
			LLM: subLLM, Tools: runRegistry, CompactionModel: compactionModel,
		})
		actor, _ := b.ctxMgr.RoleState()
		child.SetDelegator(actor)
		if err := child.Begin(profile.Name, spec.Prompt, skillNames, spec.Title); err != nil {
			return nil, err
		}
		attempt := child.Snapshot().Subagent.CurrentAttempt()
		if attempt == nil {
			return nil, fmt.Errorf("subagent attempt was not initialized")
		}
		cfg := delegation.RunConfig(ctx, spec, profile, skillContents, effectiveModelWindow(selectedModel), autoCompactPercent, ag, parentID, b.environment, attempt.ID, attempt.Seq)
		cfg.ForegroundInterval = subagent.DefaultForegroundInterval
		cfg.ConfigurePermissions = configureWorker
		cfg.SkillNames = skillNames
		cfg.SkillList = selected.Summary()
		cfg.Environment = func() prompt.Environment {
			env := workerEnvironment(runRegistry.Workspace(), b.toolbox.ManagedProcessSummaryFor(id))
			if bound.MCP != nil {
				env.MCPCapabilities = bound.MCP.ListCapabilities()
			}
			return env
		}
		if isolated != nil {
			cfg.IsolatedWorkspace = true
			cfg.ConfigurePermissions = func(executor *runner.Executor) {
				configureWorker(executor)
				isolated.SetSandboxEngine(executor.SandboxEngine())
			}
			cfg.Environment = func() prompt.Environment {
				return workerEnvironment(isolated.Workspace(), isolated.ManagedProcessSummary())
			}
			cfg.Prompt += "\n[Worktree isolation] Work only in " + workInfo.Cwd + ". This checkout starts at " + workInfo.Base + "; parent uncommitted files are excluded. Leave results here for review. Do not apply or remove this worktree yourself."
		}
		b.mu.Lock()
		if b.promptBuilder != nil {
			cfg.ProjectInstructions = b.promptBuilder.BuildProjectInstructions()
		}
		b.mu.Unlock()
		if cb, ok := taskbridge.TaskCallbackFromCtx(ctx); ok {
			cfg.OnStarted = func() {
				cb(protocol.StepEvent{
					Action:          protocol.StepActionSubAgentStart,
					SubAgentProfile: profile.Name,
					SubAgentSkills:  skillNames, SubAgentPrompt: spec.Prompt, SubAgentStatus: "running",
					SubAgentAttemptID: attempt.ID, SubAgentAttemptSeq: attempt.Seq,
				})
			}
		}
		cfg.CompactionWindow = compactionWindow
		cfg.SubagentID = id
		cfg.ResumeContext = restored
		cfg.References = child.ReferenceSource()
		cfg.References.Skill = bound.SkillContent
		cfg.SaveContext = func(snapshot ctxmgr.ManagerSnapshot, status, output string, usage subagent.AttemptUsage) error {
			return child.Checkpoint(snapshot, status, output, session.SubagentAttemptUsage{
				Summary: usage.Summary, TotalTokens: usage.TotalTokens, CacheHitTokens: usage.CacheHitTokens, CacheMissTokens: usage.CacheMissTokens,
				ToolUseCount: usage.ToolUseCount, DurationMs: usage.DurationMs, ContextTokens: usage.ContextTokens, ContextWindow: usage.ContextWindow,
			})
		}
		started := false
		originalStarted := cfg.OnStarted
		cfg.OnStarted = func() {
			started = true
			ag.Governance().Observe(ctx, policy.SubagentStart, policy.Facts{ActorID: id, Tool: policy.ToolFacts{Args: map[string]any{"profile": profile.Name, "attempt_id": attempt.ID}}})
			if originalStarted != nil {
				originalStarted()
			}
		}
		result, err := engine.Run(ctx, cfg)
		if started {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			status := "completed"
			if result != nil && result.Status == subagent.StatusPartial {
				status = "partial"
			}
			if err != nil || result == nil || result.Status == subagent.StatusFailed {
				status = "failed"
			}
			if (result == nil && ctx.Err() != nil) || (result != nil && result.Summary.StopReason == "cancelled") {
				status = "interrupted"
			}
			ag.Governance().Observe(cleanup, policy.SubagentStop, policy.Facts{ActorID: id, Tool: policy.ToolFacts{Args: map[string]any{"profile": profile.Name, "attempt_id": attempt.ID, "status": status}}})
			cancel()
		}
		if result != nil {
			ctxMgr.RecordSubagent(result.TotalTokens, result.CacheHitTokens, result.CacheMissTokens)
		}
		converted := delegation.TaskResult(result)
		if converted != nil {
			converted.ID = id
			if result.Handoff != nil && len(result.Handoff.EvidenceIDs) > 0 {
				converted.Content += b.handoffEvidence(ctx, parentID, id, attempt.ID, result.Handoff.EvidenceIDs)
			}
			if isolated != nil {
				converted.Content += fmt.Sprintf("\n[Worktree retained: %s]\nReview with /worktree diff %s; apply with /worktree apply %s", workInfo.Path, id, id)
			}
		}
		return converted, err
	})
}

func (b *Bot) delegatedSkills(names []string) ([]string, []string, error) {
	seen := make(map[string]struct{}, len(names))
	var resolved []string
	contents := make([]string, 0, len(names))
	for _, name := range names {
		if name == "" {
			return nil, nil, fmt.Errorf("delegated skill name cannot be empty")
		}
		if _, duplicate := seen[name]; duplicate {
			continue
		}
		command, err := b.ext.ModelSkill(name)
		if err != nil {
			return nil, nil, fmt.Errorf("delegated skill %q: %w", name, err)
		}
		seen[name] = struct{}{}
		resolved = append(resolved, name)
		contents = append(contents, command.Context)
	}
	return resolved, contents, nil
}
