package app

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/subagent"
	"nekocode/extension/roles"
	"nekocode/internal/app/delegation"
	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	"nekocode/protocol"
	"nekocode/tools/catalog"
	"nekocode/tools/taskbridge"
	"nekocode/tools/workspace"
)

// Runtime takes ownership of the project lease on successful admission.
// A rejection or panic before that point must not block a later reload.
func (b *Bot) submitBackgroundTask(ctx context.Context, spec taskbridge.TaskSpec, parent *taskParent) (*taskbridge.TaskResult, error) {
	host, ok := protocol.BackgroundSubmitterFromContext(ctx)
	if !ok {
		return nil, fmt.Errorf("host does not support background tasks; use the standard runtime")
	}
	if err := spec.ValidateBackground(roles.ExecutorID); err != nil {
		return nil, err
	}
	worker, work, err := parent.background(ctx, spec, &b.processes)
	if err != nil {
		return nil, err
	}
	work.Release = b.reload.retain(b.scheduleProjectReload)
	defer func() {
		if work.Release != nil {
			work.Release()
		}
	}()
	receipt, err := host.SubmitBackground(ctx, work)
	if err != nil {
		return nil, err
	}
	work.Release = nil
	parent.agent.BackgroundAccepted(receipt, spec.ResumeID != "")
	return backgroundAcceptance(worker.spec, receipt, worker.checkout), nil
}

// Only the worker's captured dependencies cross into the execution queue.
func (p *taskParent) background(ctx context.Context, spec taskbridge.TaskSpec, processes *processMonitor) (*backgroundWorker, protocol.BackgroundWork, error) {
	requestedIsolation := spec.Isolation
	spec.Profile = roles.ExecutorID
	parentID, cwd, home := p.sessionID, p.cwd, p.home
	origin, err := resolveBackgroundOrigin(ctx, parentID, &spec)
	if err != nil {
		return nil, protocol.BackgroundWork{}, err
	}
	id := origin.id
	inputRefs, resultReader, resultContext, err := delegation.CaptureInputs(ctx, parentID, spec.InputRefs, origin.renderedRefs...)
	if err != nil {
		return nil, protocol.BackgroundWork{}, err
	}
	profile, mcpScope, err := p.ext.AgentProfileWithMCP(spec.Profile)
	if err != nil {
		return nil, protocol.BackgroundWork{}, err
	}
	if err := profile.CheckSource(ctx); err != nil {
		return nil, protocol.BackgroundWork{}, err
	}
	models, err := delegation.ResolveWorkerModels(p.settings, p.model, profile.Model)
	if err != nil {
		return nil, protocol.BackgroundWork{}, err
	}
	profile, err = delegation.ApplyBackgroundBudget(ctx, profile, spec)
	if err != nil {
		return nil, protocol.BackgroundWork{}, err
	}
	if resultReader != nil || len(spec.After) > 0 {
		profile.Tools = append(profile.Tools, "task_result")
	}
	roleIsolation := profile.Isolation
	if roleIsolation == "" && requestedIsolation == "" && roleRequiresSharedWorkspace(profile) {
		roleIsolation = "shared"
	}
	checkout, err := planBackgroundCheckout(ctx, cwd, requestedIsolation, roleIsolation, &spec)
	if err != nil {
		return nil, protocol.BackgroundWork{}, err
	}
	if len(spec.Skills) > 0 && !profile.Package.AllowTaskSkills {
		return nil, protocol.BackgroundWork{}, fmt.Errorf("role %s does not permit adding workflows", profile.Name)
	}
	names, contents, err := delegatedSkills(p.ext, append(profile.Skills, spec.Skills...))
	if err != nil {
		return nil, protocol.BackgroundWork{}, err
	}

	cfg := subagent.RunConfig{
		ReviewOnly: spec.Inspect || spec.ReadOnly, Profile: profile,
		Prompt:     spec.Prompt + origin.handoff + resultContext,
		SkillNames: names, SkillContents: contents, ProjectInstructions: p.instructions,
		SessionID: parentID, SubagentID: id,
		ConfigurePermissions: p.agent.Executor().ChildPermissions(),
	}
	models.Configure(&cfg)
	if spec.MaxSteps == 0 && profile.MaxSteps > taskbridge.DefaultBackgroundSteps {
		cfg.StepCheckpoint = taskbridge.DefaultBackgroundSteps
	}
	group, err := backgroundGroup(ctx, origin.group, p.ctxMgr.ActiveTodoPlanID())
	if err != nil {
		return nil, protocol.BackgroundWork{}, err
	}

	worker := &backgroundWorker{
		spec: spec, cfg: cfg, cwd: cwd,
		inputRefs: inputRefs, resultReader: resultReader,
		checkout: checkout, media: models.Media, services: mcpScope, home: home,
		processes: processes, parentOutputs: p.agent.ToolExecutionState().OutputStore, selected: models.Worker, compaction: p.compaction,
		group: group, taskRole: protocol.TaskRoleFromContext(ctx), inheritTokens: modelbudget.InheritTokens(ctx),
	}
	worker.delegator, _ = p.ctxMgr.RoleState()
	work, err := worker.prepareSubmission(ctx, origin, models)
	return worker, work, err
}

func (w *backgroundWorker) prepareSubmission(ctx context.Context, origin backgroundOrigin, models delegation.WorkerModels) (protocol.BackgroundWork, error) {
	spec := w.spec
	probeConfig := models.Media
	probeConfig.Workspace = workspace.New(w.cwd, nil)
	probe := catalog.NewToolboxWithConfig(probeConfig)
	defer cleanup.Close(probe)
	probe.Shell().InspectOnly = spec.Inspect
	probeReader := w.resultReader
	if probeReader == nil && len(spec.After) > 0 {
		probeReader = func(context.Context, taskbridge.ResultQuery) (taskbridge.ResultPage, error) {
			return taskbridge.ResultPage{}, fmt.Errorf("dependencies are not ready")
		}
	}
	delegation.BindResultReader(probe, probeReader)
	services, readOnly, err := resolveBackgroundTools(&w.cfg.Profile, spec, origin.ceiling, probe.Registry, w.services)
	if err != nil {
		return protocol.BackgroundWork{}, err
	}
	w.services = services
	w.binding = models.ExecutionBinding(w.cfg, probe.Registry, nil)
	if spec.ResumeID != "" {
		if err := w.checkResume(ctx, probe.Registry, origin.saved); err != nil {
			return protocol.BackgroundWork{}, err
		}
	}
	work := protocol.BackgroundWork{
		ID: w.cfg.SubagentID, SessionID: w.cfg.SessionID, GroupID: w.group, Run: w.run,
		Title: spec.Title, Prompt: spec.Prompt, Profile: w.cfg.Profile.Name,
		After: slices.Clone(spec.After), UpdateSequenceFloor: origin.saved.TaskUpdateSequence,
		ReadOnly: readOnly, Workspace: w.cwd, Isolation: spec.Isolation,
		SchedulingNote: w.checkout.note, ReviewPolicy: spec.ReviewPolicy,
	}
	if spec.Isolation == "worktree" {
		work.Workspace, err = fs.WorktreeCheckoutPath(work.SessionID, work.ID)
		if err != nil {
			return protocol.BackgroundWork{}, err
		}
	}

	return work, nil
}

func backgroundGroup(ctx context.Context, saved, plan string) (string, error) {
	c := protocol.CoordinationFromContext(ctx)
	if saved != "" {
		if c.Notification && saved != c.GroupID {
			return "", fmt.Errorf("completion notification cannot resume task from another plan %q", saved)
		}
		return saved, nil
	}
	if !c.Notification && plan != "" {
		return plan, nil
	}
	if c.GroupID != "" {
		return c.GroupID, nil
	}
	return protocol.ExecutionFromContext(ctx).RunID, nil
}

func backgroundAcceptance(spec taskbridge.TaskSpec, receipt protocol.BackgroundReceipt, checkout taskCheckout) *taskbridge.TaskResult {
	workspaceNote := " Isolation: " + spec.Isolation + "."
	if checkout.note != "" && spec.Isolation == "shared" {
		workspaceNote += " Shared workspace reason: " + checkout.note + "; coordinate shared file changes with other workers."
	}
	if checkout.snapshot {
		workspaceNote += " Private snapshot includes staged, unstaged and non-ignored untracked files; the original working copy and its index remain unchanged."
	}
	if spec.ForkID != "" {
		workspaceNote += " Continues evidence from " + spec.ForkID + " in a new task; source workspace and history are unchanged."
	}
	if spec.ReviewPolicy == protocol.ReviewBatch {
		workspaceNote += " Batch results arrive automatically."
	}
	return &taskbridge.TaskResult{ID: receipt.ID, Status: taskbridge.TaskStatusAccepted, Content: "[Background task accepted] plan_id=" + receipt.GroupID + ". Status: " + receipt.Status + "." + workspaceNote}
}

// BackgroundStatePath returns a trusted per-session sidecar location.
func (b *Bot) BackgroundStatePath(sessionID string) string {
	if fs.ValidateSessionID(sessionID) != nil {
		return ""
	}
	if b.home == "" {
		return filepath.Join(fs.NekocodeDataDir("sessions"), sessionID, "background.json")
	}
	return filepath.Join(b.home, ".nekocode", "sessions", sessionID, "background.json")
}
