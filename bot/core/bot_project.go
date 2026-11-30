package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"nekocode/bot/command"
	"nekocode/bot/config"
	"nekocode/bot/extension"
	"nekocode/bot/project"
	"nekocode/logger"
)

// reloadStart is a consistent snapshot captured under b.mu before the reload
// work runs. Copying the config and project keeps the lock-free phase
// independent from later mutations.
type reloadStart struct {
	project *project.Project
	config  config.Config
	ext     *extension.Manager
	cwd     string
}

// prepareReload captures the starting point for a project reload. It always
// releases b.mu via defer, so a panic while reading extension state cannot
// leave the lock held.
func (b *Bot) prepareReload() reloadStart {
	b.mu.Lock()
	defer b.mu.Unlock()

	var start reloadStart
	if b.project != nil {
		// Refresh replaces maps/slices rather than mutating their contents;
		// retaining the last good values on errors is safe in this copy.
		copy := *b.project
		start.project = &copy
	}
	if b.cfg != nil {
		start.config = b.cfg.Clone()
	}
	start.ext, start.cwd = b.ext, b.cwd
	if start.ext != nil {
		previous := b.extensionsLocked()
		b.reloadView = &previous
	}
	return start
}

// reloadProject prepares configuration and extensions without holding the Bot
// state lock. Readers keep the previous complete view until publication.
// Runtime still serializes these mutations with agent runs and other settings.
func (b *Bot) reloadProject() { b.reloadProjectWithMCP(nil) }

func (b *Bot) reloadProjectWithMCP(initial *config.MCPFiles) {
	b.projectReloadMu.Lock()
	defer b.projectReloadMu.Unlock()
	if b.closed.Load() {
		return
	}

	// Session switches can refresh conversation instructions while workers own
	// captured services. Preserve live extension/MCP generations until the final
	// accepted task releases its lease; explicit destructive mutations are also
	// guarded by Runtime.
	if b.backgroundLeases.Load() > 0 {
		b.projectReloadPending.Store(true)
		b.mu.Lock()
		if b.ctxMgr != nil && b.promptBuilder != nil {
			b.refreshSystemPrompt()
		}
		b.mu.Unlock()
		return
	}
	b.projectReloadPending.Store(false)
	start := b.prepareReload()
	if start.ext != nil {
		// Views serve the previous snapshot until publication below. Clear the
		// guard even if the refresh panics, so reads never stay stuck on it.
		defer b.clearReloadView()
	}

	roleActive := b.role != nil
	includeUser := !roleActive || b.role.Package.UsesMCPSource("user")
	var files config.MCPFiles
	if initial != nil {
		files = *initial
	} else {
		var projectPath string
		if start.project != nil {
			projectPath = start.project.MCPPath()
		}
		files = config.ReadMCPFiles(projectPath, includeUser)
	}
	if start.project != nil {
		for _, err := range start.project.RefreshWithMCP(files) {
			fmt.Fprintf(os.Stderr, "project: %v (keeping previous valid configuration)\n", err)
			logger.Log("project: %v", err)
		}
	}
	var binding *extension.RoleBinding
	var bindingErr error
	var refreshedUserMCP bool
	if includeUser {
		servers, err := files.User, files.UserErr
		if err == nil {
			start.config.MCPServers = servers
			refreshedUserMCP = true
		} else if roleActive {
			bindingErr = err
		} else {
			logger.Log("user MCP: %v", err)
			if start.project != nil {
				start.project.Diagnostics = append(start.project.Diagnostics, err.Error())
			}
		}
	}
	if start.ext != nil && roleActive {
		start.ext.Reload()
		if bindingErr == nil {
			bindingErr = b.role.Package.CheckManifest()
		}
		if bindingErr == nil {
			binding, bindingErr = bindRole(context.Background(), *b.role, &start.config, start.project, start.cwd, "main", nil)
		}
	} else if start.ext != nil {
		start.ext.ReloadWithMCPDefinitions(
			resolveMCPServers(&start.config, start.project, start.cwd),
			configuredMCPDefinitions(&start.config, start.project),
		)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.project = start.project
	if refreshedUserMCP && start.ext != nil {
		// Publish the same definitions to the settings view, even when a
		// removed required server makes the new role binding unavailable.
		cfg := *b.cfg
		cfg.MCPServers = start.config.MCPServers
		b.cfg = &cfg
	}
	if start.ext != nil && roleActive {
		b.installRole(binding, bindingErr)
	}
	if b.promptBuilder != nil {
		if start.project != nil {
			b.promptBuilder.SetProjectInstructions(start.project.InstructionsPath(), start.project.Instructions)
		}
		if b.ctxMgr != nil {
			b.refreshSystemPrompt()
		}
	}
	b.reloadView = nil
}

// clearReloadView drops the stale-view guard. It is idempotent and only
// unlocks b.mu briefly, so it is safe as a deferred safety net.
func (b *Bot) clearReloadView() {
	b.mu.Lock()
	b.reloadView = nil
	b.mu.Unlock()
}

func (b *Bot) registerWorkspaceCommands(parser *command.Parser) {
	if b.role != nil {
		parser.RegisterLocalInfo("mcp", "查看当前角色绑定的 MCP 服务", func(_ context.Context, cmd *command.Command) (string, bool) {
			if len(cmd.Args) > 0 {
				return "角色的 MCP 由 role.yaml 选择。", true
			}
			snap := b.Extensions()
			if len(snap.ConfiguredMCP) == 0 {
				return "当前角色没有已绑定的 MCP 服务。", true
			}
			var out strings.Builder
			for _, def := range snap.ConfiguredMCP {
				h := snap.MCPHealth[def.Name]
				fmt.Fprintf(&out, "%s · %s · %d 个方法\n", def.Name, h.Status, h.ToolCount)
			}
			return strings.TrimSpace(out.String()), true
		})
	}
	parser.RegisterInfo("workspace", "Show project configuration; /workspace reload to refresh", func(ctx context.Context, cmd *command.Command) (string, bool) {
		if err := ctx.Err(); err != nil {
			return "Workspace command cancelled: " + err.Error(), true
		}
		if len(cmd.Args) > 1 || len(cmd.Args) == 1 && cmd.Args[0] != "reload" {
			return "Usage: /workspace [reload]", true
		}
		if len(cmd.Args) == 1 {
			b.RefreshExtensions()
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		p := b.project
		if p == nil {
			return "No project configuration loaded.", true
		}
		var out strings.Builder
		fmt.Fprintf(&out, "Workspace: %s\nSkills: %s\nInstructions: %s (%d bytes loaded)\nMCP: %s (%d project definitions)\n",
			p.Root, filepath.Join(p.Root, ".nekocode", "skills"), p.InstructionsPath(), len(p.Instructions), p.MCPPath(), len(p.Servers))
		for _, diagnostic := range p.Diagnostics {
			fmt.Fprintf(&out, "Warning: %s; keeping previous valid configuration.\n", diagnostic)
		}
		if b.roleBindingErr != nil {
			fmt.Fprintf(&out, "Role unavailable: %v\n", b.roleBindingErr)
		} else if bound := b.roleBinding.Load(); bound != nil {
			for _, warning := range bound.Warnings {
				fmt.Fprintf(&out, "Role %s: %s\n", bound.Profile.Name, warning)
			}
		}
		return strings.TrimSpace(out.String()), true
	})
}

// Worker release never refreshes services while holding Runtime queue locks.
// Serialize the deferred refresh with foreground execution and shutdown.
func (b *Bot) releaseBackgroundLease() {
	if b.backgroundLeases.Add(-1) != 0 || !b.projectReloadPending.Load() {
		return
	}
	go func() {
		_ = b.operations.acquire(context.Background(), projectRefresh)
		defer b.operations.release()
		b.flushPendingProjectReload()
	}()
}
func (b *Bot) flushPendingProjectReload() {
	if b.projectReloadPending.Load() && b.backgroundLeases.Load() == 0 && !b.closed.Load() {
		b.reloadProject()
	}
}
