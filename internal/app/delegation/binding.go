package delegation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"

	"nekocode/agent/subagent"
	"nekocode/extension/mcp"
	skill "nekocode/extension/skills"
	"nekocode/internal/config"
	"nekocode/protocol"
	"nekocode/session"
	tools "nekocode/tools"
	"nekocode/tools/catalog"
	runner "nekocode/tools/executor"
	"nekocode/tools/permission"
)

// WorkerModels keeps execution limits and the resume digest tied to the
// same parent configuration. The worker can override only the main model.
type WorkerModels struct {
	Worker             config.ModelConfig
	Media              catalog.ToolboxConfig
	compactor          config.ModelConfig
	autoCompactPercent int
}

func ResolveWorkerModels(settings *config.Config, parent config.ModelConfig, name string) (WorkerModels, error) {
	model, err := ResolveModel(settings, parent, name)
	if err != nil {
		return WorkerModels{}, err
	}
	return WorkerModels{
		Worker: model, compactor: settings.CompactionModelFor(parent),
		autoCompactPercent: settings.EffectiveAutoCompactPercent(),
		Media:              catalog.ToolboxConfig{ImageGenModels: settings.ImageGenModels, ImageUnderstandModels: settings.ResolvedImageUnderstandModels()},
	}, nil
}

func (m *WorkerModels) Configure(cfg *subagent.RunConfig) {
	cfg.ContextWindow = m.Worker.EffectiveContextWindow()
	cfg.CompactionWindow = m.compactor.EffectiveContextWindow()
	cfg.AutoCompactPercent = m.autoCompactPercent
}

// ExecutionBinding identifies the authority that can reopen a task's
// private context. The published result has its own, independent access rules.
func (models *WorkerModels) ExecutionBinding(cfg subagent.RunConfig, registry *tools.Registry, onDemand []*skill.Skill) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	profile := cfg.Profile
	_ = enc.Encode(profile.Name)
	_ = enc.Encode(profile.SystemPrompt)
	_ = enc.Encode(profile.RequiredRole)
	toolNames := slices.Clone(profile.Tools)
	slices.Sort(toolNames)
	_ = enc.Encode(toolNames)
	_ = enc.Encode(registry.DescriptorsMatching(func(e tools.Entry) bool { return slices.Contains(toolNames, e.Tool.Name()) }))
	workflows := map[string]string{}
	for i, name := range cfg.SkillNames {
		workflows[name] = cfg.SkillContents[i]
	}
	for _, sk := range onDemand {
		workflows[sk.Name] = skill.FormatForContext(sk)
	}
	_ = enc.Encode(workflows)
	// V1 profiles can switch model/window within the same provider account.
	// Persist only a digest, including the destinations that receive history.
	for _, m := range []config.ModelConfig{models.Worker, models.compactor} {
		_ = enc.Encode([4]string{m.Provider, m.Protocol, m.BaseURL, m.APIKey})
	}
	if profile.Package != nil {
		_ = enc.Encode(profile.Package.Manifest.Path)
		_ = enc.Encode([2]string{profile.Model, models.Worker.Model})
	}
	if slices.Contains(toolNames, "image_gen") {
		_ = enc.Encode(models.Media.ImageGenModels)
	}
	if slices.Contains(toolNames, "image_understand") {
		_ = enc.Encode(models.Media.ImageUnderstandModels)
	}
	return fmt.Sprintf("v1:%x", h.Sum(nil))
}

func WorkerScope(binding string, access protocol.AccessObservation, services *mcp.ToolSnapshot) string {
	if access.StoreUnavailable {
		// Fresh work can still use normal tool approvals. Its private history
		// cannot later be assigned a scope we could not verify at creation.
		return ""
	}
	return workerScope(binding, access, services.BindingDigest())
}

// BindForegroundExecution checks the configured worker before private history
// is restored. Additional grants change only the workspace part of that scope.
func BindForegroundExecution(ctx context.Context, child *session.SubagentSession, cfg *subagent.RunConfig, registry *tools.Registry, binding string, services *mcp.ToolSnapshot) error {
	prefix := "shared-workspace/v2:"
	if cfg.IsolatedWorkspace {
		prefix = "isolated-workspace/v2:"
	}
	worker := runner.NewExecutor(registry)
	cfg.ConfigurePermissions(worker)
	access := worker.AccessObservation()
	var current string
	if digest := WorkerScope(binding, access, services); digest != "" {
		current = prefix + digest
	}
	if err := child.BindExecution(current, protocol.TaskRoleFromContext(ctx), nil); err != nil {
		return err
	}
	if current != "" {
		registry.Workspace().BindAdditionalGrants(func(hash string) error {
			next := access
			next.WorkspaceHash = hash
			return child.ExpandExecutionBinding(prefix + WorkerScope(binding, next, services))
		})
	}
	return nil
}

// BackgroundBindings samples live MCP state once per check. Only approval
// mode may differ when comparing a resumed worker with its prior authority.
func BackgroundBindings(binding string, access protocol.AccessObservation, services *mcp.ToolSnapshot, resume bool) (string, []string) {
	if access.StoreUnavailable {
		return "", nil
	}
	digest := services.BindingDigest()
	scope := func(a protocol.AccessObservation) string {
		return "worker-workspace/v2:" + workerScope(binding, a, digest)
	}
	current := scope(access)
	if !resume {
		return current, nil
	}
	for mode := permission.ModeAuto; mode <= permission.ModeFull; mode++ {
		if mode.Name() != access.Mode {
			continue
		}
		lower := make([]string, mode)
		for i := range lower {
			access.Mode = permission.Mode(i).Name()
			lower[i] = scope(access)
		}
		return current, lower
	}
	return current, nil
}

func workerScope(binding string, access protocol.AccessObservation, serviceDigest string) string {
	// The child runs under Standard tool policy and uses its own tool ceiling.
	access.PlanMode = false
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	_ = enc.Encode(binding)
	_ = enc.Encode(serviceDigest)
	_ = enc.Encode(access)
	return fmt.Sprintf("v1:%x", hash.Sum(nil))
}
