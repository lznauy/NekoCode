package api

import (
	"context"
	"io"

	"nekocode/agent/mode"
	"nekocode/protocol"
)

// ServiceGroups is the canonical, domain-grouped application capability set.
// The composition root supplies it once; Runtime stores this representation directly.
type ServiceGroups struct {
	Modes       ModesServices
	Commands    CommandsServices
	Models      ModelsServices
	Permissions PermissionsServices
	Context     ContextServices
	Skills      SkillsServices
	Config      ConfigServices
	Sessions    SessionsServices
	Tools       ToolsServices
	MCP         MCPServices
	Lifecycle   LifecycleServices
}

// CommandsServices contains optional commands callbacks supplied by the application.
type CommandsServices struct {
	Worktree            func(context.Context, protocol.WorktreeRequest) (protocol.WorktreeResult, error)
	IsSlashCommand      func(string) bool
	ExecuteCommand      func(ctx context.Context, input string, host RunHost) (CommandResult, error)
	ExecuteLocalCommand func(context.Context, string) (string, protocol.LocalCommandResult)
	CommandMenu         func(context.Context, string) (CommandMenu, bool)
	Steer               func(ctx context.Context, message string) error
	// SteerImages receives validated, out-of-band attachments for file access.
	SteerImages func(context.Context, string, []protocol.ImageAttachment) error
}

// ModelsServices contains optional models callbacks supplied by the application.
type ModelsServices struct {
	CurrentModel       func() ModelSelection
	SwitchModel        func(string) (ModelSelection, error)
	ModelOptions       func() ([]ModelOption, string)
	SetReasoningEffort func(string) error
	// SelectSessionModel applies the model and effort together, leaving both
	// unchanged on error. An empty name keeps the active model. A nil effort
	// retains its setting, while an explicit empty string selects automatic.
	SelectSessionModel      func(name string, effort *string) (ModelSelection, error)
	ImageAttachmentsEnabled func() bool
	VisionEnabled           func() bool
}

// PermissionsServices contains optional permissions callbacks supplied by the application.
type PermissionsServices struct {
	PermissionMode func() string
	SetFullAccess  func(bool)
}

// ContextServices contains optional context callbacks supplied by the application.
type ContextServices struct {
	ContextSnapshot  func() protocol.ContextSnapshot
	WorkspaceChanges func() protocol.WorkspaceChanges
	MemoryView       func(MemoryScope) MemoryView
}

// SkillsServices contains optional skills callbacks supplied by the application.
type SkillsServices struct {
	SkillManagementView    func() SkillManagementView
	SelectSkill            func(string) error
	ClearSelectedSkill     func()
	RefreshSkillManagement func() SkillManagementView
}

// ConfigServices contains optional config callbacks supplied by the application.
type ConfigServices struct {
	ConfigView          func() ConfigView
	ResolveModelProfile func(ModelSpec) ModelProfile
	ApplyConfig         func(ConfigView) (ConfigView, error)
	ApplyConfigChanges  func(base, draft ConfigView) (ConfigView, error)
}

// SessionsServices contains optional sessions callbacks supplied by the application.
type SessionsServices struct {
	Activity                  SessionActivityReader
	SubagentsForAuthorization func(string) ([]SubagentSummary, error)
	SubagentUsage             func(string, string) (BackgroundUsage, error)
	SubagentDeleted           func(string, string) bool
	DeleteSubagent            func(string, string) error
	SearchSubagentOutputs     func(context.Context, string, string, string, int, int) (TaskSearchPage, error)
	ExportSubagentOutputs     func(context.Context, string, string, io.Writer) error
	BackgroundStatePath       func(sessionID string) string

	SubagentToolOutput func(sessionID, id string, sequence int, offset int64) (SubagentOutputPage, error)
	Subagents          func(sessionID string) ([]SubagentSummary, error)
	SubagentAttempts   func(sessionID, id string, before, limit int) (SubagentAttemptPage, error)
	SubagentHistory    func(sessionID, id string, before, limit int) (SubagentHistoryPage, error)

	// CaptureDraft optionally preserves an unsaved session in memory. A nil
	// callback means the current session is durable and can be resumed by ID.
	CaptureDraft func() (restore func() error, err error)

	TaskRoleScope         func() protocol.TaskRoleScope
	CurrentSessionID      func() string
	EnsureSessionIdentity func() string
	ListSessions          func() []SessionMeta
	SessionMessages       func() []DisplayMessage
	ReplayMessages        func() []DisplayMessage
	SessionMessagesPage   func(offset, limit int) (SessionMessagePage, error)
	HistoryWindow         func(before, limit int) (SessionHistoryWindow, error)
	ResumeSession         func(string) error
	NewSession            func() (SessionMeta, error)
	DeleteSession         func(string) error
	RenameSession         func(string, string) error
}

// ToolsServices contains optional tools callbacks supplied by the application.
type ToolsServices struct {
	ShellProcessPage    func(session, detail string, offset, limit int) (protocol.ShellProcessPage, error)
	StopShellProcess    func(session, id string) error
	WorkspaceRoot       func() string
	WorkspaceWriteRoots func() []string
	Checkpoints         func() ([]protocol.CheckpointInfo, error)
	ToolNames           func() []string
	Rewind              func(context.Context, string) (string, error)
}

// MCPServices contains optional mcp callbacks supplied by the application.
type MCPServices struct {
	MCPAuthorizationAction func(string, string, string) error
	ReplaceMCPServers      func(context.Context, string, []MCPServerSpec) error
}

// LifecycleServices contains optional lifecycle callbacks supplied by the application.
type LifecycleServices struct {
	// BeginShutdown must only signal cancellation. Close runs once the
	// admitted operations and workers have stopped using host resources.
	BeginShutdown func()
	Metrics       func() protocol.Metrics
	Close         func() error
}

// ModesServices keeps mode selection separate from permission and model state.
// Resolve is called only for input that will enter the agent, after commands.
type ModesServices struct {
	Current func() mode.ID
	Options func() []mode.Definition
	Set     func(mode.ID) error
	Resolve func(string) (mode.Snapshot, error)
}

// InteractionMode is a read model; it never aliases permission Mode fields.
type InteractionMode struct {
	Selected mode.ID           `json:"selected"`
	Options  []mode.Definition `json:"options"`
}
