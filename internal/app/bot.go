// Package app assembles NekoCode's transport-neutral agent foundation.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"nekocode/agent"
	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/contextmgr/memory"
	"nekocode/agent/decision"
	"nekocode/agent/policy"
	"nekocode/agent/policy/builtin"
	"nekocode/agent/prompt"
	"nekocode/extension"
	"nekocode/extension/roles"
	"nekocode/internal/app/delegation"
	"nekocode/internal/command"
	"nekocode/internal/config"
	utilfs "nekocode/internal/fs"
	"nekocode/internal/project"
	"nekocode/provider/types"
	"nekocode/tools/catalog"
	toolcore "nekocode/tools/core"
	"nekocode/tools/permission"
	"nekocode/tools/workspace"
)

type Bot struct {
	processes     processMonitor
	permissions   sessionPermissions
	reload        projectReload
	sessions      sessionState
	role          mainRole
	cwd           string
	home          string
	extraRoots    []workspace.Root
	cfg           *config.Config
	promptBuilder *prompt.Builder
	project       *project.Project
	policy        *policy.Policy
	ag            *agent.Agent
	toolbox       *catalog.Toolbox
	cmd           *command.Handler
	ext           *extension.Manager
	mu            sync.Mutex
	operations    operationGate // One mutable agent and callback scope.
}

// Options configures construction of a standard Bot instance.
type Options struct {
	Cwd           string
	RolePath      string
	ReadOnlyRoots []string
}

// New assembles the standard bot and loads its persisted configuration,
// memory, and current session.
func New() (*Bot, error) {
	return NewWithRole("")
}

func NewWithRole(rolePath string) (*Bot, error) {
	return NewWithOptions(Options{RolePath: rolePath})
}

// NewAt constructs an instance pinned to a project without changing process cwd.
func NewAt(cwd string) (*Bot, error) {
	return NewWithOptions(Options{Cwd: cwd})
}

// NewWithOptions constructs a Bot with explicit working directory, role and host read-only roots.
func NewWithOptions(opts Options) (*Bot, error) {
	cwd := opts.Cwd
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("bot: resolve working directory: %w", err)
		}
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return nil, fmt.Errorf("bot: resolve working directory: %w", err)
	}
	var extraRoots []workspace.Root
	for _, raw := range opts.ReadOnlyRoots {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if !filepath.IsAbs(raw) {
			raw = filepath.Join(abs, raw)
		}
		rootPath, err := filepath.Abs(raw)
		if err != nil {
			return nil, fmt.Errorf("bot: resolve read-only root %q: %w", raw, err)
		}
		extraRoots = append(extraRoots, workspace.Root{Path: filepath.Clean(rootPath), Access: workspace.AccessReadOnly})
	}
	b := &Bot{cwd: abs, extraRoots: extraRoots}
	if opts.RolePath != "" {
		profile, err := roles.LoadMain(abs, opts.RolePath, nil)
		if err != nil {
			return nil, fmt.Errorf("load role %s: %w", opts.RolePath, err)
		}
		b.role.declared = &profile
	}
	if b.home, err = utilfs.UserHomeDir(); err != nil {
		return nil, fmt.Errorf("bot: resolve home directory: %w", err)
	}
	if err := b.initConfig(); err != nil {
		return nil, err
	}
	if b.role.declared != nil {
		if _, err := delegation.ResolveModel(b.cfg, b.cfg.ActiveModelConfig(), b.role.declared.Model); err != nil {
			return nil, err
		}
	}
	if err := b.initSession(); err != nil {
		return nil, err
	}
	b.reload.ctx, b.reload.stop = context.WithCancel(context.Background())
	if err := b.sessions.openImageStore(); err != nil {
		_ = b.Close()
		return nil, fmt.Errorf("open session image storage: %w", err)
	}
	b.rebuildRuntime()
	if err := b.role.err; err != nil {
		_ = b.Close()
		return nil, err
	}
	b.sessions.ctxMgr.SetRole(types.MessageActor{RoleIdentity: b.historyRole()}, nil)
	b.bindSessionResources(false)
	return b, nil
}

// BeginShutdown interrupts waits for discovery and settings locks. The host
// still owns active operations and releases their resources in Close.
func (b *Bot) BeginShutdown() {
	if b.reload.stop != nil {
		b.reload.stop()
	}
}

// Close releases session, extension and tool resources.
func (b *Bot) Close() (err error) {
	b.BeginShutdown()
	b.reload.mu.Lock()
	defer b.reload.mu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sessions.imageLease != nil {
		lease := b.sessions.imageLease
		defer func() { err = errors.Join(err, lease.Close()) }()
		b.sessions.imageLease = nil
	}
	b.policy.EndSession(context.Background())
	b.role.replace(nil, nil)
	b.ext.Close()
	if b.toolbox == nil {
		return nil
	}
	return b.toolbox.Close()
}

func (b *Bot) initConfig() error {
	proj, err := project.New(b.cwd)
	if err != nil {
		return fmt.Errorf("bot: resolve project: %w", err)
	}
	projectPath, includeUser := selectedMCPFiles(proj, b.role.declared)
	cfg, files, err := config.LoadWithProjectMCP(context.Background(), projectPath, includeUser)
	if err != nil {
		return fmt.Errorf("bot: load config: %w", err)
	}
	b.cfg = cfg
	b.project = proj
	b.promptBuilder = prompt.New(b.cwd)
	b.promptBuilder.SetEnvironmentProvider(func() prompt.Environment {
		env := b.environment()
		if b.role.declared != nil {
			if bound := b.role.binding.Load(); bound != nil && bound.MCP != nil {
				env.MCPCapabilities = bound.MCP.EnvironmentSummary()
			}
		} else if b.ext != nil {
			env.MCPCapabilities = b.ext.MCPCapabilitySummary()
		}
		return env
	})
	refreshProjectFiles(proj, files)
	b.promptBuilder.SetProjectInstructions(proj.InstructionsPath(), proj.Instructions)
	return nil
}

// jevSettings maps the user-facing config onto the decision engine settings.
// An absent section uses the environment key when present; without either
// key, the optional decision engines remain disabled.
func jevSettings(cfg *config.JevConfig) decision.JevSettings {
	if cfg == nil {
		return decision.JevSettings{}
	}
	return decision.JevSettings{
		APIKey:        cfg.APIKey,
		Model:         cfg.Model,
		BaseURL:       cfg.BaseURL,
		KeepThreshold: cfg.KeepThreshold,
		Enabled:       cfg.Enabled,
	}
}

// Role returns a detached snapshot of the process role.
func (b *Bot) Role() *roles.Profile {
	profile := b.role.declared
	if profile == nil {
		return nil
	}
	if bound := b.role.binding.Load(); bound != nil {
		profile = &bound.Profile
	}
	value := roles.Clone(*profile)
	return &value
}

func (b *Bot) staticPrompt() string {
	base := b.promptBuilder.BuildStatic()
	if p := b.role.declared; p != nil {
		return base + "\n\n[Active role: " + p.DisplayName + " (" + p.Name + ")]\n" + p.SystemPrompt
	}
	return base
}

func (b *Bot) initSession() error {
	systemPrompt := b.staticPrompt()
	memFile, err := memory.Load(memory.DefaultPath())
	if err != nil {
		return fmt.Errorf("bot: load memory: %w", err)
	}
	b.initSessionState(ctxmgr.Config{
		SystemPrompt:       systemPrompt,
		ContextWindow:      b.activeRunModel().EffectiveContextWindow(),
		AutoCompactPercent: b.cfg.EffectiveAutoCompactPercent(),
		Memory:             memFile,
		RuntimePrompt:      b.promptBuilder.BuildEnvironment,
	})
	return nil
}

// Rebuild the execution policy and agent while preserving session services.
// Policy.Restore carries audit facts but excludes old read authority.
func (b *Bot) rebuildRuntime() {
	audit := b.policy.Snapshot()
	b.policy.EndSession(context.Background())
	settings := jevSettings(b.cfg.Jev)
	b.sessions.ctxMgr.SetToolPruner(decision.NewToolPruner(settings))
	b.permissions.reload(decision.NewRiskJudge(settings))
	b.initToolRegistry()

	b.policy = policy.New()
	builtin.Register(b.policy)
	b.policy.Restore(audit)

	var files *projectFiles
	if b.ext == nil {
		b.initExtensions()
		files = &projectFiles{project: b.project, userMCP: b.cfg.MCPServers}
	}
	if b.role.declared != nil {
		// Retire clients with the previous settings before starting new ones.
		b.role.replace(nil, nil)
		b.installRole(b.role.bind(b.reload.lifetime(), b.toolbox.Registry, b.cwd, files))
	}
	b.rebuildAgentLocked()
	b.initCommands()
}

func (b *Bot) configuredWorkspaceRoots(persisted []permission.WorkspaceRoot) []workspace.Root {
	var roots []workspace.Root
	if b.cfg != nil {
		for _, r := range b.cfg.Workspaces {
			access := workspace.Access(r.Access)
			if access == "" {
				access = workspace.AccessReadOnly
			}
			roots = append(roots, workspace.Root{Path: r.Path, Access: access})
		}
	}
	return appendStoredWorkspaceRoots(roots, persisted)
}

func appendStoredWorkspaceRoots(roots []workspace.Root, persisted []permission.WorkspaceRoot) []workspace.Root {
	for _, r := range persisted {
		roots = append(roots, workspace.Root{Path: r.Path, Access: workspace.Access(r.Access), Canonical: true, FileOnly: r.FileOnly != nil && *r.FileOnly})
	}
	return roots
}

func (b *Bot) initToolRegistry() {
	persisted, err := permission.NewStore(b.cwd).WorkspaceRoots()
	roots := b.configuredWorkspaceRoots(persisted)
	if len(b.extraRoots) > 0 {
		roots = append(roots, b.extraRoots...)
	}
	if err != nil {
		slog.Warn("Cannot restore saved workspace permissions", "project", b.cwd, "error", err)
	}
	vision := b.cfg.ResolvedImageUnderstandModels()
	if b.toolbox == nil {
		b.toolbox = catalog.NewToolboxWithConfig(catalog.ToolboxConfig{
			Workspace:      workspace.New(b.cwd, roots),
			ImageGenModels: b.cfg.ImageGenModels, ImageUnderstandModels: vision,
		})
		b.processes.bindMain(b.toolbox.Shell())
		b.toolbox.WireReferences(b.readContextReferences)
		b.registerWorktreeTools()
		return
	}
	b.toolbox.Workspace().Configure(b.cwd, roots)
	b.toolbox.SetMediaModels(b.cfg.ImageGenModels, vision)
}

// RegisterExtraTools adds host tools before the bot starts serving requests.
func (b *Bot) RegisterExtraTools(tools ...toolcore.Tool) {
	// Agent, executor and extensions share this registry. Replacing it here
	// discards extension tools and leaves those consumers on the old registry.
	if b.toolbox == nil {
		b.initToolRegistry()
	}
	b.toolbox.RegisterExtraTools(tools...)
	// A host can add tools after constructing a new Bot. Bind its final
	// catalog before the first manual skill is appended to the conversation.
	if b.sessions.ctxMgr != nil {
		_, end, _ := b.sessions.ctxMgr.TranscriptPosition()
		if end == 0 && b.sessions.ctxMgr.Len() == 0 {
			b.sessions.ctxMgr.SetRole(types.MessageActor{RoleIdentity: b.historyRole()}, nil)
			b.bindSessionResources(false)
		}
	}
}

func (b *Bot) initCommands() {
	deps := command.Deps{
		CtxMgr:             b.sessions.ctxMgr,
		GetInteractionMode: b.InteractionMode,
		InteractionModes:   b.InteractionModes,
		SetInteractionMode: b.setInteractionMode,
		PermissionOptions:  b.permissionOptions,
		SetPermissionMode:  b.SetPermissionMode,
		ToolRegistry:       b.toolbox.Registry,
		ToolDescriptors:    b.visibleToolDescriptors,
		CurrentModel:       b.CurrentModel,
		SelectableModels:   b.SelectableModels,
		SwitchModel:        b.SwitchModel,
		SetReasoningEffort: b.SetReasoningEffort,
		ResetConversation: func() error {
			_, err := b.NewSession()
			return err
		},
		Rewind: b.rewindCheckpoint,
	}
	if b.cmd == nil {
		b.cmd = command.New(deps)
	} else {
		b.cmd.RegisterAll(deps)
	}
	b.ext.RegisterCommands(b.cmd)
	registerHooksCommand(b.cmd.Parser, b.policy)
	b.registerSessionCommands(b.cmd.Parser)
	b.registerWorkspaceCommands(b.cmd.Parser)
	b.registerWorktreeCommands(b.cmd.Parser)
	b.registerCommandMenus(b.cmd.Parser)
}
