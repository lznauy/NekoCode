// Package core assembles NekoCode's transport-neutral agent foundation.
package core

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"nekocode/bot/agent"
	"nekocode/bot/checkpoint"
	"nekocode/bot/command"
	"nekocode/bot/config"
	ctxmgr "nekocode/bot/contextmgr"
	"nekocode/bot/contextmgr/memory"
	"nekocode/bot/core/internal/delegation"
	"nekocode/bot/decision"
	"nekocode/bot/extension"
	"nekocode/bot/extension/roles"
	"nekocode/bot/extension/tool/builtin/catalog"
	"nekocode/bot/extension/tool/builtin/shell"
	toolcore "nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/permission"
	"nekocode/bot/extension/tool/runtime/runner"
	"nekocode/bot/extension/tool/runtime/taskbridge"
	"nekocode/bot/extension/tool/runtime/workspace"
	"nekocode/bot/policy"
	"nekocode/bot/policy/builtin"
	"nekocode/bot/project"
	"nekocode/bot/prompt"
	"nekocode/bot/provider"
	"nekocode/bot/provider/types"
	"nekocode/bot/session"
	"nekocode/logger"
	"nekocode/protocol"
	"nekocode/util/attachment"
	utilfs "nekocode/util/fs"
)

// RunHost is the synchronous boundary used by one bot run. Runtime and other
// application layers adapt this port without leaking their view models into
// the bot.
// RunTextResetter is an optional RunHost extension. The agent calls it when
// text it already streamed for the current turn turned out to be
// provider-injected (for example a retry prefix) and must be discarded.
type RunTextResetter interface {
	ResetText()
}

type RunHost interface {
	Text(string)
	Reason(string)
	Step(protocol.StepEvent)
	Phase(string)
	Todos([]protocol.TodoItem)
	Confirm(protocol.ConfirmRequest) protocol.ConfirmReply
	Ask(protocol.QuestionRequest) protocol.QuestionReply
}

type Bot struct {
	shellHistory         session.ShellHistory
	mainShell            *shell.ShellTool // stable monitor handle across registry rebuilds
	workerProcesses      sync.Map         // *processSource for live background workers
	imageStoreLease      *os.File
	role                 *roles.Profile
	roleBinding          atomic.Pointer[extension.RoleBinding]
	roleBindingErr       error
	goalRunning          atomic.Bool
	backgroundLeases     atomic.Int32
	projectReloadPending atomic.Bool
	closed               atomic.Bool
	cwd                  string
	home                 string
	cfg                  *config.Config
	promptBuilder        *prompt.Builder
	project              *project.Project
	ctxMgr               *ctxmgr.Manager
	policy               *policy.Policy
	ag                   *agent.Agent
	toolbox              *catalog.Toolbox
	taskLister           taskbridge.TaskLister
	cmd                  *command.Handler
	ext                  *extension.Manager
	sessionOutput        struct {
		id    string
		mixed bool
		dir   string
		store *toolcore.OutputStore
	}
	sess                      *session.Manager
	checkpoints               *checkpoint.Manager
	deferredCheckpointSession string // guarded by historyMu
	mcpAuthNotifier           func(server, message string)
	mu                        sync.Mutex
	historyMu                 sync.RWMutex // Binds history reads to one session across context and disk.
	projectReloadMu           sync.Mutex
	reloadView                *extension.Snapshot // Previous complete view while extensions reload.
	hostMu                    sync.RWMutex
	operations                operationGate // One mutable agent and callback scope.
	runHost                   RunHost
	// Lock-free snapshot for menu/status reads that already hold b.mu.
	interactionMode       atomic.Pointer[string]
	permissionMode        atomic.Int32
	permissionAuthority   *runner.Executor
	permissionAuthorities map[string]*runner.Executor
	permissionSessionID   string
	jevAvailable          atomic.Bool
	riskJudge             decision.RiskJudge
}

// New assembles the standard bot and loads its persisted configuration,
// memory, and current session.
func New() (*Bot, error) {
	return NewWithRole("")
}

func NewWithRole(rolePath string) (*Bot, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("bot: resolve working directory: %w", err)
	}
	return newAt(cwd, rolePath)
}

// NewAt constructs an instance pinned to a project without changing process cwd.
func NewAt(cwd string) (*Bot, error) {
	return newAt(cwd, "")
}

func newAt(cwd, rolePath string) (*Bot, error) {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return nil, fmt.Errorf("bot: resolve working directory: %w", err)
	}
	b := &Bot{cwd: abs}
	if rolePath != "" {
		profile, err := roles.LoadMain(abs, rolePath, nil)
		if err != nil {
			return nil, fmt.Errorf("load role %s: %w", rolePath, err)
		}
		b.role = &profile
	}
	if b.home, err = utilfs.UserHomeDir(); err != nil {
		return nil, fmt.Errorf("bot: resolve home directory: %w", err)
	}
	if err := b.initConfig(); err != nil {
		return nil, err
	}
	if b.role != nil {
		if _, err := delegation.ResolveModel(b.cfg, b.cfg.ActiveModelConfig(), b.role.Model); err != nil {
			return nil, err
		}
	}
	if err := b.initCtxMgr(); err != nil {
		return nil, err
	}
	b.initSession()
	b.imageStoreLease, err = attachment.OpenImageStore(func() {
		if err := attachment.ReconcileSessionImages(b.sess.OwnsAttachments); err != nil {
			logger.Log("attachment: reconcile session image storage: %v", err)
		}
	})
	if err != nil {
		b.Close()
		return nil, fmt.Errorf("open session image storage: %w", err)
	}
	b.rebuildRuntime()
	if b.role != nil {
		if err := b.refreshSystemPrompt(); err != nil {
			b.Close()
			return nil, err
		}
	}
	b.ctxMgr.SetRole(types.MessageActor{RoleIdentity: b.historyRole()}, nil)
	b.bindSessionResources()
	return b, nil
}

// Close releases lifecycle resources held by the bot (currently the
// stateful shell tool inside the toolbox).
func (b *Bot) Close() error {
	b.closed.Store(true)
	b.projectReloadMu.Lock()
	defer b.projectReloadMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.imageStoreLease != nil {
		defer b.imageStoreLease.Close()
		b.imageStoreLease = nil
	}
	if b.policy != nil {
		b.policy.EndSession(context.Background())
	}
	b.roleBinding.Swap(nil).Close()
	if b.ext != nil {
		b.ext.Close()
	}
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
	requireMCP := b.role == nil || b.role.Package.UsesMCPSource("user")
	cfg, files, err := config.LoadWithProjectMCP(proj.MCPPath(), requireMCP)
	if err != nil {
		return fmt.Errorf("bot: load config: %w", err)
	}
	b.cfg = cfg
	b.project = proj
	b.promptBuilder = prompt.New(b.cwd)
	b.promptBuilder.SetEnvironmentProvider(func() prompt.Environment {
		env := b.environment()
		if b.role != nil {
			if bound := b.roleBinding.Load(); bound != nil && bound.MCP != nil {
				env.MCPCapabilities = bound.MCP.ListCapabilities()
			}
		} else if b.ext != nil {
			env.MCPCapabilities = b.ext.MCPCapabilitySummary()
		}
		return env
	})
	b.reloadProjectWithMCP(&files)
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
	if b.role == nil {
		return nil
	}
	value := roles.Clone(*b.role)
	if bound := b.roleBinding.Load(); bound != nil {
		value = roles.Clone(bound.Profile)
	}
	return &value
}

func (b *Bot) staticPrompt() string {
	base := b.promptBuilder.BuildStatic()
	if b.role == nil {
		return base
	}
	return base + "\n\n[Active role: " + b.role.DisplayName + " (" + b.role.Name + ")]\n" + b.role.SystemPrompt
}

// refreshSystemPrompt resolves the active role against the current generation
// of skills. Drop old workflow instructions if a required skill is unavailable.
// The caller owns b.mu or is still constructing the Bot.
func (b *Bot) refreshSystemPrompt() error {
	b.ctxMgr.SetSystemPrompt(b.staticPrompt())
	return b.roleBindingErr
}

func (b *Bot) initCtxMgr() error {
	systemPrompt := b.staticPrompt()
	memFile, err := memory.Load(memory.DefaultPath())
	if err != nil {
		return fmt.Errorf("bot: load memory: %w", err)
	}
	b.ctxMgr = ctxmgr.New(ctxmgr.Config{
		SystemPrompt:       systemPrompt,
		ContextWindow:      b.activeRunModel().EffectiveContextWindow(),
		AutoCompactPercent: b.cfg.EffectiveAutoCompactPercent(),
		Memory:             memFile,
		RuntimePrompt:      b.promptBuilder.BuildEnvironment,
	})
	b.ctxMgr.SetCompactionLifecycle(func(ctx context.Context, phase string) {
		if b.policy == nil {
			return
		}
		point := policy.PostCompact
		if phase == "started" {
			point = policy.PreCompact
		}
		b.policy.Observe(ctx, point, policy.Facts{Tool: policy.ToolFacts{Args: map[string]any{"status": phase}}})
	})
	b.ctxMgr.SetCompactionObserver(func(event protocol.CompactionEvent) {
		if host := b.currentHost(); host != nil {
			host.Step(protocol.StepEvent{Action: protocol.StepActionCompaction, Compaction: &event})
		}
	})
	return nil
}

// rebuildRuntime recreates components affected by configuration changes.
// Keep this order: tools and policy are dependencies of extensions and agent;
// commands consume all of them.
func (b *Bot) rebuildRuntime() {
	if b.policy != nil {
		b.policy.EndSession(context.Background())
	}
	b.roleBinding.Swap(nil).Close()
	if b.ext != nil {
		b.ext.Close()
	}
	settings := jevSettings(b.cfg.Jev)
	b.ctxMgr.SetToolPruner(decision.NewToolPruner(settings))
	b.riskJudge = decision.NewRiskJudge(settings)
	b.jevAvailable.Store(b.riskJudge != nil)
	if !b.jevAvailable.Load() && b.BashAuto() {
		b.permissionMode.Store(int32(permission.ModeManual))
		logger.Log("permission mode changed to manual: Jev judge unavailable")
	}
	b.initToolRegistry()
	b.initPolicy()

	b.initExtensions()
	b.initAgent()
	// Full configuration rebuilds revoke full access; model-only rebuilds
	// preserve it.
	for _, authority := range b.permissionAuthorities {
		if authority.FullAccess() {
			authority.SetPermissionMode(permission.ModeManual)
		}
	}
	if b.FullAccess() {
		b.setPermissionModeLocked(permission.ModeManual)
	}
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
	if err != nil {
		slog.Warn("Cannot restore saved workspace permissions", "project", b.cwd, "error", err)
	}
	if b.toolbox == nil {
		b.toolbox = catalog.NewToolboxWithConfig(catalog.ToolboxConfig{
			Workspace:      workspace.New(b.cwd, roots),
			ImageGenModels: b.cfg.ImageGenModels, ImageUnderstandModels: b.cfg.ImageUnderstandModels,
		})
		b.mainShell = b.toolbox.Shell()
		b.mainShell.RecordProcess = session.SaveShellProcess
		b.toolbox.WireReferences(b.readContextReferences)
		return
	}
	b.toolbox.Workspace().Configure(b.cwd, roots)
	b.toolbox.RebuildRegistryWithConfig(catalog.ToolboxConfig{
		ImageGenModels: b.cfg.ImageGenModels, ImageUnderstandModels: b.cfg.ImageUnderstandModels,
	})
}

// RegisterExtraTools adds assembly-injected tools that survive registry
// rebuilds. Call before the bot starts serving requests.
func (b *Bot) RegisterExtraTools(tools ...toolcore.Tool) {
	// Agent, executor and extensions share this registry. Replacing it here
	// discards extension tools and leaves those consumers on the old registry.
	if b.toolbox == nil {
		b.initToolRegistry()
	}
	b.toolbox.SetExtraTools(tools...)
	// A host can add tools after constructing a new Bot. Bind its final
	// catalog before the first manual skill is appended to the conversation.
	if b.ctxMgr != nil {
		_, end, _ := b.ctxMgr.TranscriptPosition()
		if end == 0 && b.ctxMgr.Len() == 0 {
			b.ctxMgr.SetRole(types.MessageActor{RoleIdentity: b.historyRole()}, nil)
			b.bindSessionResources()
		}
	}
}

func (b *Bot) initPolicy() {
	b.policy = policy.New()
	builtin.Register(b.policy)
}

// effectiveModelWindow resolves one model's context window the same way the
// active model's is resolved, including its fixed catalog snapshot. It feeds
// the compaction pre-flight check.
func effectiveModelWindow(m config.ModelConfig) int {
	return m.EffectiveContextWindow()
}

// An unset compaction model follows the model running this conversation.
func compactionModelConfig(cfg *config.Config, active config.ModelConfig) config.ModelConfig {
	if cfg.CompactionModel == "" {
		return active
	}
	return cfg.ResolveModel(cfg.CompactionModel)
}

func (b *Bot) initAgent() {
	am := b.activeRunModel()
	steps := 0
	if b.role != nil {
		steps = b.role.MaxSteps
	}
	llmClient := provider.New(provider.Config{
		APIKey: am.APIKey, BaseURL: am.BaseURL, Model: am.Model, Protocol: am.Protocol,
		Reasoning: resolvedReasoning(am), Vision: am.EffectiveVision(), MaxTokens: am.MaxOutputTokens(32768),
	})

	fm := compactionModelConfig(b.cfg, am)
	// The compaction client never receives native image input: summaries are
	// text-only and the compaction model may not be multimodal, so Vision stays
	// false and image-bearing history is stripped at its wire boundary.
	compactionReasoning := resolvedReasoning(fm)
	compactionReasoning.Disabled = true
	compactionModel := provider.New(provider.Config{
		APIKey: fm.APIKey, BaseURL: fm.BaseURL, Model: fm.Model, Protocol: fm.Protocol,
		Reasoning: compactionReasoning, MaxTokens: fm.MaxOutputTokens(2000),
	})
	b.ctxMgr.ConfigureModel(ctxmgr.ModelContext{
		Window: effectiveModelWindow(am), AutoCompactPercent: b.cfg.EffectiveAutoCompactPercent(),
		CompactionModel: compactionModel, Reasoning: resolvedReasoning(am), Vision: am.EffectiveVision(),
		CompactionWindow: effectiveModelWindow(fm),
	})

	b.ag = agent.New(context.Background(), agent.Config{
		MaxSteps:               steps,
		MaxConcurrentSubagents: b.cfg.EffectiveMaxConcurrentSubagents(),
		Context:                b.ctxMgr,
		Model:                  llmClient,
		Tools:                  b.toolbox.Registry,
		Policy:                 b.policy,
		Checkpoints:            b.checkpoints,
		SessionID:              b.sess.CurrentID,
		TaskReferences:         b.taskReferences,
		PersistTodos:           b.saveSession,
		BeforeToolDispatch:     b.saveSession,
		Output: agent.Output{
			Text:      b.stream,
			Reason:    b.reasoning,
			Phase:     b.phase,
			ResetText: b.resetStream,
		},
		Interaction: agent.Interaction{
			ConfirmSource: func() protocol.ConfirmFunc {
				if host := b.currentHost(); host != nil {
					return host.Confirm
				}
				return nil
			},
			Ask: b.ask,
			Todos: func(items []protocol.TodoItem) {
				b.todos(items)
			},
		},
	})
	if b.role != nil {
		b.ag.Executor().RestrictToRole(b.boundRoleTools())
	}
	ask, todos := b.ag.ToolInteraction()
	b.toolbox.WireInteraction(ask, todos)
	b.configureAgent(b.ag)
	b.bindSessionResources()

	// Auto permission mode: re-apply the risk judge and mode flag to the
	// fresh executor (agents are rebuilt on config changes).
	b.ag.Executor().SetBashAutoJudge(bashRiskJudgeFn(b.riskJudge))
	if web, ok := b.riskJudge.(decision.URLRiskJudge); ok {
		b.ag.Executor().SetWebAutoJudge(webRiskJudgeFn(web))
	}
	if ctxAware, ok := b.riskJudge.(decision.RiskContextAware); ok {
		ctxAware.SetRiskContext(b.cwd)
		b.ag.Executor().SetShellExecutedHook(ctxAware.NoteExecuted)
	}
	// Restore the mode on the fresh executor. Full-takeover is restored on
	// purpose: agent-only rebuilds (model/effort switch) must preserve it —
	// only rebuildRuntime downgrades Full after a full configuration change.
	b.bindPermissionSessionLocked()

	// Inject the permission engine into the shell tool so builtin sandbox
	// rules (e.g. pnpm dev → network) are applied.
	b.toolbox.SetSandboxEngine(b.ag.SandboxEngine())

	b.wireTaskTool(am, compactionModel, b.ag)
}

// bashRiskJudgeFn adapts the stored RiskJudge into the executor's judge
// signature; a nil judge stays nil so auto mode fails closed to asking. ctx
// is the calling tool's context, so a slow remote judge honors cancellation.
func bashRiskJudgeFn(judge decision.RiskJudge) func(ctx context.Context, command string) (dangerous bool, ok bool) {
	if judge == nil {
		return nil
	}
	return func(ctx context.Context, command string) (dangerous bool, ok bool) {
		return judge.Dangerous(ctx, command)
	}
}

// webRiskJudgeFn adapts the URL half of the judge for the auto-mode web gate.
func webRiskJudgeFn(judge decision.URLRiskJudge) func(ctx context.Context, url string) (dangerous bool, ok bool) {
	return func(ctx context.Context, url string) (dangerous bool, ok bool) {
		return judge.DangerousURL(ctx, url)
	}
}

// FullAccess reports the current permission mode without taking b.mu, safe
// for status reads from menus and UI refresh paths.
func (b *Bot) FullAccess() bool {
	return permission.Mode(b.permissionMode.Load()) == permission.ModeFull
}

// SetFullAccess preserves auto when full was already off, but leaving full
// always returns to manual. All mode transitions synchronize the executor.
func (b *Bot) SetFullAccess(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if on {
		b.setPermissionModeLocked(permission.ModeFull)
	} else if b.FullAccess() {
		b.setPermissionModeLocked(permission.ModeManual)
	}
}

func (b *Bot) SetBashAuto(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if on {
		if !b.jevAvailable.Load() {
			return
		}
		b.setPermissionModeLocked(permission.ModeAuto)
	} else if b.BashAuto() {
		b.setPermissionModeLocked(permission.ModeManual)
	}
}

func (b *Bot) CanBashAuto() bool { return b.jevAvailable.Load() }

// bindPermissionSessionLocked restores the selected session's live approval
// source. Workers retain that source when the foreground selects another one.
// Callers own b.mu (initial construction is single-threaded).
func (b *Bot) bindPermissionSessionLocked() {
	id := ""
	if b.sess != nil {
		id = b.sess.CurrentID()
	}
	if b.permissionAuthorities == nil {
		b.permissionAuthorities = make(map[string]*runner.Executor)
	}
	authority := b.permissionAuthorities[id]
	current := b.permissionModeForSessionLocked(id)
	if authority == nil {
		// Promoting an unsaved draft must keep its selected approval mode/source.
		if b.permissionAuthority != nil && b.permissionSessionID == "" && id != "" {
			authority = b.permissionAuthority
			delete(b.permissionAuthorities, "")
		} else {
			authority = runner.NewExecutor(nil)
			authority.SetPermissionMode(current)
		}
		b.permissionAuthorities[id] = authority
	}
	authority.SetPermissionMode(current)
	b.permissionAuthority = authority
	b.permissionSessionID = id
	b.permissionMode.Store(int32(current))
	if b.ag != nil {
		b.ag.Executor().SetPermissionMode(current)
	}
}

func (b *Bot) permissionModeForSessionLocked(id string) permission.Mode {
	current := permission.Mode(b.permissionMode.Load())
	if authority := b.permissionAuthorities[id]; authority != nil && b.permissionSessionID != id {
		current = authority.PermissionMode()
	}
	if current == permission.ModeAuto && !b.jevAvailable.Load() {
		return permission.ModeManual
	}
	return current
}

// forgetPermissionSession revokes deleted-session workers and releases their
// cached authority without affecting the selected policy of another session.
func (b *Bot) forgetPermissionSession(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if authority := b.permissionAuthorities[id]; authority != nil {
		authority.SetPermissionMode(permission.ModeManual)
	}
	delete(b.permissionAuthorities, id)
	if b.permissionSessionID == id {
		b.permissionAuthority = nil
		b.permissionSessionID = ""
		b.permissionMode.Store(int32(permission.ModeManual))
		b.bindPermissionSessionLocked()
	}
}

func (b *Bot) bindPermissionSession() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.bindPermissionSessionLocked()
}

func (b *Bot) setPermissionModeLocked(mode permission.Mode) {
	b.bindPermissionSessionLocked()
	b.ag.Executor().SetPermissionMode(mode)
	if b.permissionAuthority != nil {
		b.permissionAuthority.SetPermissionMode(mode)
	}
	b.permissionMode.Store(int32(mode))
	logger.Log("permission mode changed: %d", mode)
}

func (b *Bot) BashAuto() bool { return permission.Mode(b.permissionMode.Load()) == permission.ModeAuto }

func (b *Bot) initCommands() {
	deps := command.Deps{
		CtxMgr:             b.ctxMgr,
		GetInteractionMode: b.InteractionMode,
		InteractionModes:   b.InteractionModes,
		SetInteractionMode: b.setInteractionMode,
		SetFullAccess:      b.SetFullAccess,
		GetFullAccess:      b.FullAccess,
		SetBashAuto:        b.SetBashAuto,
		GetBashAuto:        b.BashAuto,
		CanBashAuto:        b.CanBashAuto,
		ToolRegistry:       b.toolbox.Registry,
		ToolDescriptors:    func() []toolcore.Descriptor { b.mu.Lock(); defer b.mu.Unlock(); return b.visibleToolDescriptors() },
		GetConfigFn:        b.CurrentModel,
		ListModelsFn: func() []string {
			models, _ := b.SelectableModels()
			names := make([]string, len(models))
			for i, model := range models {
				names[i] = model.Name
			}
			return names
		},
		SwitchModel:        b.SwitchModel,
		SetReasoningEffort: b.SetReasoningEffort,
		ResetConversation:  b.resetConversation,
		Rewind:             b.rewindCheckpoint,
	}
	if b.cmd == nil {
		b.cmd = command.New(deps)
	} else {
		b.cmd.RegisterAll(deps)
	}
	b.ext.RegisterCommands(b.cmd)
	registerHooksCommand(b.cmd.Parser(), b.policy)
	b.registerSessionCommands(b.cmd.Parser())
	b.registerWorkspaceCommands(b.cmd.Parser())
	b.registerWorktreeCommands(b.cmd.Parser())
	b.registerCommandMenus(b.cmd.Parser())
}
