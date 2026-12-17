package app

import (
	"context"
	"fmt"
	"reflect"

	"nekocode/agent/contextmgr"
	"nekocode/agent/contextmgr/memory"
	"nekocode/agent/prompt"
	"nekocode/internal/command"
	"nekocode/internal/config"
	"nekocode/protocol"
	toolcore "nekocode/tools/core"
)

func (b *Bot) environment() prompt.Environment {
	if b.toolbox == nil {
		return prompt.Environment{Cwd: b.cwd}
	}
	env := workspaceEnvironment(b.toolbox.Workspace(), b.toolbox.ManagedProcessSummary())
	// Preserve the project path the caller supplied, including symlinks.
	env.Cwd = b.cwd
	return env
}

type Memory struct {
	Path    string
	Content string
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
	return b.applyConfiguration(&base, draft)
}

func (b *Bot) ApplyConfiguration(next config.Config) error {
	return b.applyConfiguration(nil, next)
}

// The reload lock keeps the merge base stable through validation and save.
func (b *Bot) applyConfiguration(base *config.Config, next config.Config) error {
	b.reload.mu.Lock()
	defer b.reload.mu.Unlock()
	ctx := b.reload.lifetime()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("bot is closed: %w", err)
	}
	previous := b.Configuration()
	if base != nil {
		merged, err := config.MergeEdits(previous, *base, next)
		if err != nil {
			return err
		}
		// An unchanged editor save can still create the default settings file.
		if previous.SameSettings(merged) {
			_, err := config.SaveChanges(ctx, previous, merged)
			return err
		}
		next = merged
	} else {
		next = next.Clone()
		next.Catalog = previous.Catalog
	}
	if err := config.Validate(&next); err != nil {
		return err
	}
	if model := b.role.pinnedModel(); model != "" {
		if _, ok := next.LookupModelConfig(model); !ok {
			return fmt.Errorf("configuration must contain the active role model %q", model)
		}
	}
	// Revoke processes launched under the old sandbox authority before the new
	// authority is persisted or installed. If termination cannot be confirmed,
	// leave the active and persisted configuration unchanged.
	var resetSession string
	authorityChanged := sandboxAuthorityChanged(&previous, next)
	if authorityChanged && b.sessions.store != nil {
		resetSession = b.sessions.store.CurrentID()
		if err := b.toolbox.StopSessionProcesses(resetSession); err != nil {
			return err
		}
	}
	next, err := config.SaveChanges(ctx, previous, next)
	if err != nil {
		return err
	}

	// Preserve live transports and unchanged connections on ordinary saves.
	// A change to execution authority must retire all previous clients first.
	if b.role.declared == nil {
		update := b.prepareReload()
		update.ext.ReloadSettings(ctx, resolveMCPServers(next.MCPServers, update.project, update.cwd), authorityChanged)
	}

	b.lockAfterReload()
	defer b.mu.Unlock()
	if resetSession != "" && b.toolbox != nil {
		b.toolbox.Workspace().DropSession(resetSession)
	}
	b.sessions.models.rebase(&previous, &next)
	b.cfg = &next
	b.rebuildRuntime()
	return nil
}

func sandboxAuthorityChanged(current *config.Config, next config.Config) bool {
	return current == nil ||
		!reflect.DeepEqual(current.Permissions, next.Permissions) ||
		!reflect.DeepEqual(current.Workspaces, next.Workspaces)
}

// Read schemas outside the bot lock. General sessions expose the full catalog.
func (b *Bot) visibleToolDescriptors() []toolcore.Descriptor {
	if b.role.declared != nil {
		return b.getAgent().Executor().ToolDescriptors()
	}
	return b.toolbox.Registry.Descriptors()
}

func (b *Bot) ContextReport() contextmgr.ContextReport {
	report := b.sessions.ctxMgr.Report()
	descriptors := b.visibleToolDescriptors()
	report.ToolDefCount = len(descriptors)
	report.ToolDefTokens = command.EstimateToolDefTokens(descriptors)
	return report
}

func (b *Bot) Memory() Memory {
	b.sessions.mu.RLock()
	defer b.sessions.mu.RUnlock()
	return Memory{Path: memory.DefaultPath(), Content: b.sessions.ctxMgr.Memory()}
}

// ToolNames is the configured public tool catalog, including extensions.
func (b *Bot) ToolNames() []string {
	if b.role.declared != nil {
		return b.getAgent().Executor().ToolNames()
	}
	return b.toolbox.Registry.Names()
}

// Rewind restores the current session's checkpoint and persists the workspace event.
func (b *Bot) Rewind(ctx context.Context, id string) (string, error) {
	ctx, release, err := b.beginCurrentWrite(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	return b.rewindCheckpoint(ctx, id)
}
