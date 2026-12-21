package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/google/uuid"

	agentcore "nekocode/agent"
	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr"
	interactionmode "nekocode/agent/mode"
	"nekocode/agent/prompt"
	"nekocode/agent/subagent"
	"nekocode/extension"
	"nekocode/extension/roles"
	skill "nekocode/extension/skills"
	"nekocode/internal/app/delegation"
	"nekocode/internal/cleanup"
	"nekocode/internal/config"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/provider"
	"nekocode/session"
	tools "nekocode/tools"
	"nekocode/tools/catalog"
	runner "nekocode/tools/executor"
	"nekocode/tools/taskbridge"
)

func (b *Bot) WireTaskLister(list taskbridge.TaskLister) {
	b.toolbox.WireTaskLister(list)
}

// taskParent belongs to one invocation. Session identity and project
// instructions can change between calls to the same registered task tool.
type taskParent struct {
	sessionID, cwd, home, instructions string

	toolbox *catalog.Toolbox
	handoff func(context.Context, string, string, string, []string) string
	agent   *agentcore.Agent
	ctxMgr  *contextmgr.Manager
	ext     *extension.Manager

	model      config.ModelConfig
	settings   *config.Config
	compaction provider.LLM
}

func (b *Bot) taskParent(model config.ModelConfig, settings *config.Config, compaction provider.LLM, ag *agentcore.Agent) *taskParent {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := &taskParent{
		sessionID: b.sessions.store.CurrentID(), cwd: b.cwd, home: b.home,
		ext: b.ext, toolbox: b.toolbox, handoff: b.handoffEvidence,
		agent: ag, ctxMgr: b.sessions.ctxMgr, model: model, settings: settings, compaction: compaction,
	}
	if b.promptBuilder != nil {
		p.instructions = b.promptBuilder.BuildProjectInstructions()
	}
	return p
}

func (b *Bot) wireTaskTool(parentModel config.ModelConfig, compactionModel provider.LLM, ag *agentcore.Agent) {
	b.toolbox.WireTaskResultReader(func(ctx context.Context, q taskbridge.ResultQuery) (taskbridge.ResultPage, error) {
		return delegation.ReadResult(ctx, b.sessions.store.CurrentID(), q)
	})
	settings := b.sessions.models.snapshot(b.cfg)
	b.toolbox.WireTaskRunner(func(ctx context.Context, spec taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
		parent := b.taskParent(parentModel, &settings, compactionModel, ag)
		if snapshot, ok := interactionmode.FromContext(ctx); ok && snapshot.ID == interactionmode.SuperAgent {
			return b.submitBackgroundTask(ctx, spec, parent)
		}
		return parent.foreground(ctx, spec)
	})
}

func (p *taskParent) foreground(ctx context.Context, spec taskbridge.TaskSpec) (taskResult *taskbridge.TaskResult, runErr error) {
	explicitIsolation := spec.Isolation
	snapshot := spec.Isolation == "snapshot"
	profile, err := foregroundProfile(ctx, p.ext, p.sessionID, &spec)
	if err != nil {
		return nil, err
	}
	if explicitIsolation == "" && profile.Isolation == "" && spec.ResumeID == "" && foregroundRoleWrites(profile.Tools) && !roleRequiresSharedWorkspace(profile) {
		note, autoSnapshot := automaticWorkspace(ctx, p.cwd, spec.RequiredTools)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch {
		case autoSnapshot:
			if worktree.SnapshotIsolationReason(ctx, p.cwd) == "" && ctx.Err() == nil {
				snapshot, spec.Isolation = true, "worktree"
			}
		case note == "":
			if worktree.HeadIsolationReason(ctx, p.cwd) == "" && ctx.Err() == nil {
				spec.Isolation = "worktree"
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if snapshot && explicitIsolation == "snapshot" && spec.ResumeID == "" {
		reason := worktree.SnapshotIsolationReason(ctx, p.cwd)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if reason != "" {
			if reason == "repository_unavailable" {
				return nil, fmt.Errorf("isolation=snapshot requires an accessible Git working tree with a committed HEAD. No task was started")
			}
			return nil, fmt.Errorf("isolation=snapshot unavailable: %s. No task was started", reason)
		}
	}
	models, err := delegation.ResolveWorkerModels(p.settings, p.model, profile.Model)
	if err != nil {
		return nil, err
	}
	if spec.Isolation == "worktree" {
		probe := catalog.NewToolboxWithConfig(models.Media)
		if err := errors.Join(checkWorktreeRole(profile, probe.Registry), probe.Close()); err != nil {
			return nil, err
		}
	}
	workerMode, _ := interactionmode.Resolve(interactionmode.Standard)
	ctx = interactionmode.WithSnapshot(ctx, workerMode.Snapshot)
	id := cmp.Or(spec.ResumeID, taskbridge.TaskIDFromCtx(ctx))
	if id == "" {
		id = uuid.NewString()
	}
	// Establish identity before permissions, callbacks and output namespaces.
	ctx = taskbridge.WithTaskID(ctx, id)
	child, err := session.OpenSubagent(p.sessionID, id, p.cwd, spec.ResumeID != "")
	if err != nil {
		return nil, fmt.Errorf("open subagent session: %w", err)
	}
	defer cleanup.Close(child)
	cfg := delegation.ForegroundConfig(p.agent, id)
	cfg.Isolation = spec.Isolation
	if snapshot {
		cfg.Isolation = "snapshot"
	} else if cfg.Isolation == "" {
		cfg.Isolation = "shared"
	}
	bound, err := bindRoleFromDisk(ctx, profile, p.cwd, "delegated", cfg.ConfirmFn)
	if err != nil {
		return nil, err
	}
	defer bound.Close()
	if err := configureForegroundRole(p.ext, bound, spec, &cfg); err != nil {
		return nil, err
	}
	cfg.SessionID = p.sessionID
	runRegistry, isolated, err := openForegroundTools(ctx, p.toolbox.Registry, &cfg, spec, snapshot, p.cwd, models.Media)
	if err != nil {
		return nil, err
	}
	if isolated != nil {
		defer func() {
			if err := isolated.Close(); err != nil {
				runErr = errors.Join(runErr, fmt.Errorf("close isolated tools: %w", err))
			}
		}()
		isolated.box.WireInteraction(p.agent.ToolInteraction())
	}
	models.Configure(&cfg)
	selected := skill.NewWithDirs(nil, runRegistry, cfg.ContextWindow, nil)
	bound.Install(runRegistry, selected)
	if err := prepareForegroundWorkspace(child, &cfg, runRegistry, isolated, p.home); err != nil {
		return nil, err
	}
	binding := models.ExecutionBinding(cfg, runRegistry, bound.OnDemand)
	if err := delegation.BindForegroundExecution(ctx, child, &cfg, runRegistry, binding, bound.MCP); err != nil {
		return nil, err
	}
	actor, _ := p.ctxMgr.RoleState()
	child.SetDelegator(actor)
	if err := delegation.BeginForeground(ctx, child, &cfg, spec); err != nil {
		return nil, err
	}
	cfg.SkillList = selected.Summary()
	cfg.ProjectInstructions = p.instructions
	cfg.References.Skill = bound.SkillContent
	if isolated != nil {
		isolated.bind(&cfg)
	} else {
		cfg.Environment = func() prompt.Environment {
			env := workspaceEnvironment(runRegistry.Workspace(), p.toolbox.ManagedProcessSummaryFor(id))
			if bound.MCP != nil {
				env.MCPCapabilities = bound.MCP.EnvironmentSummary()
			}
			return env
		}
	}
	engine := subagent.New(subagent.Config{LLM: workerModel(models.Worker), Tools: runRegistry, CompactionModel: p.compaction})
	result, err := delegation.RunForeground(ctx, engine, cfg)
	return p.foregroundResult(ctx, result, &cfg, isolated), err
}

func (p *taskParent) foregroundResult(ctx context.Context, result *subagent.Result, cfg *subagent.RunConfig, isolated *workerTools) *taskbridge.TaskResult {
	if result == nil {
		return nil
	}
	p.ctxMgr.RecordSubagent(result.TotalTokens, result.CacheHitTokens, result.CacheMissTokens)
	id := cfg.SubagentID
	converted := delegation.TaskResult(result)
	converted.ID = id
	if result.Handoff != nil && len(result.Handoff.EvidenceIDs) > 0 {
		converted.Content += p.handoff(ctx, p.sessionID, id, cfg.AttemptID, result.Handoff.EvidenceIDs)
	}
	if isolated != nil {
		_, summary := isolated.handoff(ctx)
		converted.Content += summary
	}
	return converted
}

// Validate against the caller's role before switching the child to Standard mode.
func foregroundProfile(ctx context.Context, ext *extension.Manager, parentID string, spec *taskbridge.TaskSpec) (roles.Profile, error) {
	if spec.ForkID != "" || spec.ReviewPolicy != "" {
		return roles.Profile{}, fmt.Errorf("fork_from and review_policy are available only through task_submit in Super Agent mode")
	}
	var saved string
	if spec.ResumeID != "" {
		var err error
		saved, err = resumeForegroundSpec(ctx, parentID, spec)
		if err != nil {
			return roles.Profile{}, err
		}
	}
	profile, err := ext.AgentProfile(spec.Profile)
	if err != nil {
		return roles.Profile{}, err
	}
	profile, err = delegation.ApplyStepBudget(profile, *spec, 0, modelbudget.ParallelStepLimit(ctx))
	if err != nil {
		return roles.Profile{}, err
	}
	if err := profile.CheckSource(ctx); err != nil {
		return roles.Profile{}, err
	}
	if spec.ResumeID != "" && saved != profile.Name {
		return roles.Profile{}, fmt.Errorf("cannot change subagent profile on resume: saved %q, resolved %q", saved, profile.Name)
	}
	if spec.Isolation == "snapshot" {
		spec.Isolation = "worktree"
	}
	spec.Isolation, err = taskIsolation(spec.Isolation, profile.Isolation)
	return profile, err
}

func foregroundRoleWrites(toolNames []string) bool {
	for _, name := range toolNames {
		switch name {
		case "write", "edit", "shell":
			return true
		}
	}
	return false
}

// Resolve task additions against the bound role before creating a checkout.
func configureForegroundRole(ext *extension.Manager, bound *extension.RoleBinding, spec taskbridge.TaskSpec, cfg *subagent.RunConfig) error {
	profile := bound.Profile
	for _, name := range spec.RequiredTools {
		if !slices.Contains(profile.Tools, name) {
			return fmt.Errorf("role %s cannot use required tool %q; supply its output as evidence or select a role with that tool", profile.Name, name)
		}
	}
	var additional []string
	for _, name := range spec.Skills {
		if slices.Contains(profile.Skills, name) {
			continue
		}
		if !profile.Package.AllowTaskSkills {
			return fmt.Errorf("role %s does not permit adding workflow %q", profile.Name, name)
		}
		additional = append(additional, name)
	}
	names, contents, err := delegatedSkills(ext, additional)
	if err != nil {
		return err
	}
	cfg.Profile = profile
	cfg.SkillNames = slices.Concat(profile.Skills, names)
	cfg.SkillContents = slices.Concat(bound.Always, contents)
	return nil
}

func openForegroundTools(ctx context.Context, parent *tools.Registry, cfg *subagent.RunConfig, spec taskbridge.TaskSpec, snapshot bool, cwd string, media catalog.ToolboxConfig) (*tools.Registry, *workerTools, error) {
	if spec.Isolation == "worktree" {
		isolated, err := openWorkerTools(ctx, cwd, cfg.SessionID, cfg.SubagentID, media, &taskCheckout{resume: spec.ResumeID != "", snapshot: snapshot})
		if err != nil {
			return nil, nil, fmt.Errorf("open isolated worktree: %w", err)
		}
		return isolated.box.Registry.Select(cfg.Profile.Tools), isolated, nil
	}
	manager, err := sharedWorkerWorkspace(parent.Workspace(), cfg.ToolState.OutputStore, cfg.SubagentID)
	if err != nil {
		return nil, nil, err
	}
	registry := parent.Select(cfg.Profile.Tools)
	registry.SetWorkspace(manager)
	return registry, nil, nil
}

// Verify the saved workspace and prepare the permissions used both for
// resume authorization and execution before restoring model-visible state.
func prepareForegroundWorkspace(child *session.SubagentSession, cfg *subagent.RunConfig, registry *tools.Registry, isolated *workerTools, home string) error {
	mode := "shared"
	if isolated != nil {
		mode = "worktree"
	}
	if err := child.SetIsolation(mode); err != nil {
		return err
	}
	if isolated != nil {
		kind := "head"
		if isolated.info.Snapshot {
			kind = "snapshot"
		}
		if err := child.PreparePrivateWorkspace(kind, isolated.info.Base, isolated.info.SourceHead); err != nil {
			return err
		}
	}
	cfg.IsolatedWorkspace = isolated != nil
	inherit := cfg.ConfigurePermissions
	cfg.ConfigurePermissions = func(executor *runner.Executor) {
		inherit(executor)
		if isolated != nil {
			executor.SetWorkspace(registry.Workspace().Primary(), home)
		} else {
			executor.LimitPermissionMode()
		}
	}
	return nil
}

// Resolve inherited capabilities before opening can repair history.
func resumeForegroundSpec(ctx context.Context, parentID string, spec *taskbridge.TaskSpec) (string, error) {
	saved, err := session.ReadSubagentMetadata(parentID, spec.ResumeID)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("cannot resume subagent %q: no saved task with this ID in the current parent session; use task_list items[].id, not latest_attempt.id (an execution attempt ID): %w", spec.ResumeID, err)
	}
	if err != nil {
		return "", err
	}
	if !saved.AllowsRole(protocol.TaskRoleFromContext(ctx)) {
		return "", fmt.Errorf("task unavailable in the current role")
	}
	isolation := cmp.Or(saved.Isolation, "shared")
	if spec.Isolation != "" && spec.Isolation != isolation {
		return "", fmt.Errorf("cannot change task isolation on resume")
	}
	spec.Isolation = isolation
	spec.Profile = cmp.Or(spec.Profile, saved.Profile)
	if spec.Skills == nil {
		spec.Skills = saved.Skills
	}
	return saved.Profile, nil
}

func delegatedSkills(ext *extension.Manager, names []string) ([]string, []string, error) {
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
		command, err := ext.ModelSkill(name)
		if err != nil {
			return nil, nil, fmt.Errorf("delegated skill %q: %w", name, err)
		}
		seen[name] = struct{}{}
		resolved = append(resolved, name)
		contents = append(contents, command.Context)
	}
	return resolved, contents, nil
}
