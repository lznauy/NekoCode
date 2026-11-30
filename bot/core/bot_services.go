package core

import (
	"context"
	"fmt"
	"reflect"

	"nekocode/bot/command"
	"nekocode/bot/config"
	"nekocode/bot/contextmgr"
	"nekocode/bot/contextmgr/memory"
	"nekocode/bot/extension"
	toolcore "nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/prompt"
	providertypes "nekocode/bot/provider/types"
	"nekocode/protocol"
)

func resolvedReasoning(model config.ModelConfig) providertypes.ReasoningSettings {
	settings, _ := config.ResolveReasoning(model)
	return settings
}

func (b *Bot) environment() prompt.Environment {
	env := prompt.Environment{Cwd: b.cwd}
	if b.toolbox == nil {
		return env
	}
	for _, root := range b.toolbox.Workspace().Snapshot() {
		env.Roots = append(env.Roots, prompt.Root{Path: root.Path, Access: string(root.Access), FileOnly: root.FileOnly})
	}
	env.ManagedProcesses = b.toolbox.ManagedProcessSummary()
	return env
}

type Memory struct {
	Path    string
	Content string
}

func (b *Bot) CurrentModel() config.ModelConfig {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.activeRunModel()
}

func (b *Bot) activeRunModel() config.ModelConfig {
	if b.role != nil && b.role.Model != "" {
		model, _ := b.cfg.LookupModelConfig(b.role.Model)
		return model
	}
	return b.cfg.ActiveModelConfig()
}

// SelectableModels returns the active role's model choices and current selection.
func (b *Bot) SelectableModels() ([]config.ModelConfig, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.selectableModelsLocked()
}

func (b *Bot) selectableModelsLocked() ([]config.ModelConfig, string) {
	active := b.activeRunModel()
	if b.role != nil && b.role.Model != "" {
		return []config.ModelConfig{active}, active.Name
	}
	return b.cfg.AllModels(), active.Name
}

func (b *Bot) SwitchModel(name string) error {
	return b.switchModel(name, true)
}

// SwitchModelRuntime changes the active model without writing the user's
// persisted configuration. Interaction transports use it for session-scoped
// selections that must not leak into later processes.
func (b *Bot) SwitchModelRuntime(name string) error {
	return b.switchModel(name, false)
}

func (b *Bot) switchModel(name string, persist bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.role != nil && b.role.Model != "" {
		if name == b.role.Model {
			return nil
		}
		return fmt.Errorf("active role selects model %q", b.role.Model)
	}
	next := b.cfg.Clone()
	if !next.SwitchModel(name) {
		return fmt.Errorf("model %q not found. Available: %v", name, b.cfg.AllModelNames())
	}

	if persist {
		if err := config.SaveChanges(*b.cfg, next); err != nil {
			return fmt.Errorf("persist model %q: %w", name, err)
		}
	}
	b.cfg = &next
	b.rebuildAgentLocked()
	return nil
}

// SetReasoningEffort changes and persists the active model's effort. An empty
// value restores the provider/model default ("Auto").
func (b *Bot) SetReasoningEffort(effort string) error {
	return b.setReasoningEffort(effort, true)
}

// SetReasoningEffortRuntime changes reasoning depth without persisting it.
func (b *Bot) SetReasoningEffortRuntime(effort string) error {
	return b.setReasoningEffort(effort, false)
}

func (b *Bot) setReasoningEffort(effort string, persist bool) error {
	var ok bool
	effort, ok = config.ParseReasoningEffort(effort)
	if !ok {
		return fmt.Errorf("unsupported reasoning effort %q", effort)
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	next := b.cfg.Clone()
	active := b.activeRunModel().Name
	model, exists := next.LookupModelConfig(active)
	if exists {
		capability := config.ReasoningCapabilityFor(model)
		if !capability.Supports(effort) {
			return fmt.Errorf("model %q supports reasoning effort: %v", model.Model, capability.Values())
		}
		next.SetModelReasoning(active, effort)
		if persist {
			if err := config.SaveChanges(*b.cfg, next); err != nil {
				return fmt.Errorf("persist reasoning effort %q: %w", effort, err)
			}
		}
		b.cfg = &next
		b.rebuildAgentLocked()
		return nil
	}

	return fmt.Errorf("active model %q not found", active)
}

func (b *Bot) rebuildAgentLocked() {
	_, completion := b.ag.TokenUsage()
	b.initAgent()
	b.ag.RestoreSessionUsage(completion)
}

func (b *Bot) Metrics() protocol.Metrics {
	agent := b.getAgent()
	return agent.Metrics()
}

func (b *Bot) Configuration() config.Config {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cfg.Clone()
}

// ApplyConfigurationChanges saves an editor's changes against its original snapshot.
func (b *Bot) ApplyConfigurationChanges(base, draft config.Config) error {
	current := b.Configuration()
	next, err := config.MergeEdits(current, base, draft)
	if err != nil {
		return err
	}
	if current.SameSettings(next) {
		// Saving defaults can create the configuration file. Live connections
		// and conversation state already have the requested settings.
		return config.SaveChanges(current, next)
	}
	return b.ApplyConfiguration(next)
}

func (b *Bot) ApplyConfiguration(next config.Config) error {
	next = next.Clone()
	b.mu.Lock()
	next.Catalog = b.cfg.Catalog
	b.mu.Unlock()
	if err := config.Validate(&next); err != nil {
		return err
	}

	b.mu.Lock()
	if b.role != nil && b.role.Model != "" {
		if _, ok := next.LookupModelConfig(b.role.Model); !ok {
			b.mu.Unlock()
			return fmt.Errorf("configuration must contain the active role model %q", b.role.Model)
		}
	}
	previous := b.cfg.Clone()
	authorityChanged := sandboxAuthorityChanged(&previous, next)
	b.mu.Unlock()

	// Revoke processes launched under the old sandbox authority before the new
	// authority is persisted or installed. If termination cannot be confirmed,
	// leave the active and persisted configuration unchanged.
	if authorityChanged && b.sess != nil {
		if err := b.closeSessionRuntime(b.sess.CurrentID()); err != nil {
			return err
		}
	}
	next, err := config.SaveMergedChanges(previous, next)
	if err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	completion := 0
	if b.ag != nil {
		_, completion = b.ag.TokenUsage()
	}
	// Configuration owns runtime services; the conversation still owns its
	// loaded skills, audit facts, and completion total across their rebuild.
	var extensions extension.Snapshot
	if b.ext != nil {
		extensions = b.ext.Snapshot()
	}
	audit := b.policy.Snapshot()
	b.cfg = &next
	b.rebuildRuntime()
	b.ext.RestoreLoadedSkills(extensions)
	b.policy.Restore(audit)
	if b.ag != nil {
		b.ag.RestoreSessionUsage(completion)
	}
	return nil
}

func sandboxAuthorityChanged(current *config.Config, next config.Config) bool {
	return current == nil ||
		!reflect.DeepEqual(current.Permissions, next.Permissions) ||
		!reflect.DeepEqual(current.Workspaces, next.Workspaces)
}

// Caller owns b.mu. The standard catalog view remains available to general sessions.
func (b *Bot) visibleToolDescriptors() []toolcore.Descriptor {
	if b.role != nil {
		return b.ag.Executor().ToolDescriptors()
	}
	return b.toolbox.Registry.Descriptors()
}

func (b *Bot) ContextReport() contextmgr.ContextReport {
	b.mu.Lock()
	defer b.mu.Unlock()

	report := b.ctxMgr.Report()
	descriptors := b.visibleToolDescriptors()
	report.ToolDefCount = len(descriptors)
	report.ToolDefTokens = command.EstimateToolDefTokens(descriptors)
	return report
}

func (b *Bot) Memory() Memory {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Memory{Path: memory.DefaultPath(), Content: b.ctxMgr.Snapshot().Memory}
}

// ToolNames is the configured public tool catalog, including extensions.
func (b *Bot) ToolNames() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	descriptors := b.visibleToolDescriptors()
	names := make([]string, 0, len(descriptors))
	for _, d := range descriptors {
		names = append(names, d.Name)
	}
	return names
}

// Rewind restores the current session's checkpoint and persists the workspace event.
func (b *Bot) Rewind(ctx context.Context, id string) (string, error) {
	_, release, err := b.beginCurrentWrite(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	return b.rewindCheckpoint(ctx, id)
}
