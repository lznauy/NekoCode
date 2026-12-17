package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"nekocode/extension"
	"nekocode/extension/roles"
	"nekocode/internal/command"
	"nekocode/internal/config"
	logger "nekocode/internal/logging"
	"nekocode/internal/project"
	"nekocode/tools/catalog"
)

// projectReload serializes extension replacement and shutdown. Workers
// only schedule a refresh when the last lease is returned.
type projectReload struct {
	ctx      context.Context
	stop     context.CancelFunc
	mu       sync.Mutex
	leases   atomic.Int32
	pending  atomic.Bool
	previous *extension.Snapshot // protected by Bot.mu for nonblocking status reads
}

func (r *projectReload) lifetime() context.Context {
	if r.ctx == nil {
		return context.Background()
	}
	return r.ctx
}

// An operation can be interrupted by either its caller or Bot.Close.
func (r *projectReload) withShutdown(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.lifetime(), cancel)
	return ctx, func() { stop(); cancel() }
}

func (r *projectReload) retain(schedule func()) func() {
	r.leases.Add(1)
	return sync.OnceFunc(func() {
		if r.leases.Add(-1) == 0 && r.pending.Load() {
			schedule()
		}
	})
}

// Publish the request before reading the count. If the last worker exits
// concurrently, either it schedules a refresh or the caller proceeds now.
func (r *projectReload) deferWhileLeased() bool {
	r.pending.Store(true)
	if r.leases.Load() > 0 {
		return true
	}
	r.pending.Store(false)
	return false
}

// The selected manifests are captured together for role startup and reload.
type projectFiles struct {
	project *project.Project
	userMCP map[string]config.MCPServerConfig
}

// projectUpdate owns the copies refreshed outside the Bot lock. The active
// conversation continues to use the previous settings until publication.
type projectUpdate struct {
	projectFiles
	ext            *extension.Manager
	cwd            string
	userMCPUpdated bool
}

func (b *Bot) prepareReload() projectUpdate {
	b.mu.Lock()
	defer b.mu.Unlock()

	update := projectUpdate{ext: b.ext, cwd: b.cwd}
	if b.project != nil {
		// Refresh replaces maps and slices, retaining the last valid values
		// if an individual source fails to reload.
		copy := *b.project
		update.project = &copy
	}
	if b.cfg != nil {
		// Configuration writers replace maps under reload.mu. Keep the
		// published definitions as a fallback without copying unrelated
		// provider credentials or model settings.
		update.userMCP = b.cfg.MCPServers
	}
	if update.ext != nil {
		previous := b.extensionsLocked()
		b.reload.previous = &previous
	}
	return update
}

func refreshProjectFiles(proj *project.Project, files config.MCPFiles) {
	for _, err := range proj.RefreshWithMCP(files) {
		fmt.Fprintf(os.Stderr, "project: %v (keeping previous valid configuration)\n", err)
		logger.Log("project: %v", err)
	}
}

// Default sessions see both manifests. A packaged role can only select
// sources declared in its manifest, including during startup and reload.
func selectedMCPFiles(proj *project.Project, role *roles.Profile) (projectPath string, includeUser bool) {
	if proj != nil && (role == nil || role.Package.UsesMCPSource("project")) {
		projectPath = proj.MCPPath()
	}
	return projectPath, role == nil || role.Package.UsesMCPSource("user")
}

func (u *projectUpdate) refresh(ctx context.Context, role *mainRole, box *catalog.Toolbox) (*extension.RoleBinding, error) {
	path, includeUser := selectedMCPFiles(u.project, role.declared)
	files := config.ReadMCPFiles(ctx, path, includeUser)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if u.project != nil {
		refreshProjectFiles(u.project, files)
	}
	u.userMCPUpdated = includeUser && files.UserErr == nil
	if u.userMCPUpdated {
		u.userMCP = files.User
	}
	if u.ext == nil {
		return nil, nil
	}
	if role.declared != nil {
		if files.UserErr != nil {
			return nil, files.UserErr
		}
		return role.bind(ctx, box.Registry, u.cwd, &u.projectFiles)
	}

	if files.UserErr != nil {
		logger.Log("user MCP: %v", files.UserErr)
		if u.project != nil {
			u.project.Diagnostics = append(u.project.Diagnostics, files.UserErr.Error())
		}
	}
	u.ext.Reload(resolveMCPServers(u.userMCP, u.project, u.cwd))
	return nil, nil
}

func (b *Bot) reloadProject() {
	b.reload.mu.Lock()
	defer b.reload.mu.Unlock()
	b.reloadProjectLocked()
}

func (b *Bot) reloadProjectLocked() {
	ctx := b.reload.lifetime()
	if ctx.Err() != nil {
		return
	}

	// Session switches can refresh the conversation while a worker still owns
	// the old extension generation. The last release will retry this update.
	if b.reload.deferWhileLeased() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.sessions.ctxMgr != nil && b.promptBuilder != nil {
			b.sessions.ctxMgr.SetSystemPrompt(b.staticPrompt())
		}
		return
	}
	update := b.prepareReload()
	binding, bindingErr := update.refresh(ctx, &b.role, b.toolbox)
	b.lockAfterReload()
	defer b.mu.Unlock()
	if ctx.Err() != nil {
		binding.Close()
		return
	}
	b.publishProjectLocked(update)
	if update.ext != nil && b.role.declared != nil {
		b.installRole(binding, bindingErr)
	}
	if b.promptBuilder != nil {
		if b.project != nil {
			b.promptBuilder.SetProjectInstructions(b.project.InstructionsPath(), b.project.Instructions)
		}
		if b.sessions.ctxMgr != nil {
			b.sessions.ctxMgr.SetSystemPrompt(b.staticPrompt())
		}
	}
}

// Publish files and the live extension view together. The caller holds b.mu.
func (b *Bot) publishProjectLocked(update projectUpdate) {
	b.project = update.project
	if update.userMCPUpdated && update.ext != nil {
		// Keep settings current even when a removed required server makes
		// the role unavailable.
		cfg := *b.cfg
		cfg.MCPServers = update.userMCP
		b.cfg = &cfg
	}
}

// Drop the old view in the same critical section that publishes the new
// configuration, or discards the update on error. The caller unlocks b.mu.
func (b *Bot) lockAfterReload() {
	b.mu.Lock()
	b.reload.previous = nil
}

func (b *Bot) registerWorkspaceCommands(parser *command.Parser) {
	if b.role.declared != nil {
		parser.RegisterLocalInfo("mcp", "查看当前角色绑定的 MCP 服务", func(_ context.Context, argText string) string {
			if argText != "" {
				return "角色的 MCP 由 role.yaml 选择。"
			}
			snap := b.Extensions()
			if len(snap.ConfiguredMCP) == 0 {
				return "当前角色没有已绑定的 MCP 服务。"
			}
			var out strings.Builder
			for _, def := range snap.ConfiguredMCP {
				h := snap.MCPHealth[def.Name]
				fmt.Fprintf(&out, "%s · %s · %d 个方法\n", def.Name, h.Status, h.ToolCount)
			}
			return strings.TrimSpace(out.String())
		})
	}
	parser.RegisterInfo("workspace", "Show project configuration; /workspace reload to refresh", func(ctx context.Context, argText string) string {
		if err := ctx.Err(); err != nil {
			return "Workspace command cancelled: " + err.Error()
		}
		if argText != "" && argText != "reload" {
			return "Usage: /workspace [reload]"
		}
		if argText == "reload" {
			b.RefreshExtensions()
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		p := b.project
		if p == nil {
			return "No project configuration loaded."
		}
		var out strings.Builder
		fmt.Fprintf(&out, "Workspace: %s\nSkills: %s\nInstructions: %s (%d bytes loaded)\nMCP: %s (%d project definitions)\n",
			p.Root, filepath.Join(p.Root, ".nekocode", "skills"), p.InstructionsPath(), len(p.Instructions), p.MCPPath(), len(p.Servers))
		for _, diagnostic := range p.Diagnostics {
			fmt.Fprintf(&out, "Warning: %s; keeping previous valid configuration.\n", diagnostic)
		}
		if b.role.err != nil {
			fmt.Fprintf(&out, "Role unavailable: %v\n", b.role.err)
		} else if bound := b.role.binding.Load(); bound != nil {
			for _, warning := range bound.Warnings {
				fmt.Fprintf(&out, "Role %s: %s\n", bound.Profile.Name, warning)
			}
		}
		return strings.TrimSpace(out.String())
	})
}

// Serialize the deferred refresh with foreground execution and shutdown.
func (b *Bot) scheduleProjectReload() {
	go func() {
		if err := b.operations.acquire(b.reload.lifetime(), projectRefresh); err != nil {
			return
		}
		defer b.operations.release()
		b.flushPendingProjectReload()
	}()
}

func (b *Bot) flushPendingProjectReload() {
	if !b.reload.pending.Load() || b.reload.leases.Load() != 0 {
		return
	}
	b.reload.mu.Lock()
	defer b.reload.mu.Unlock()
	// A concurrent explicit refresh may already have consumed the request.
	if b.reload.pending.Load() && b.reload.leases.Load() == 0 {
		b.reloadProjectLocked()
	}
}
