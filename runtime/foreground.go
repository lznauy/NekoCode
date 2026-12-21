package runtime

import (
	"context"
	"io"

	"nekocode/agent/mode"
	"nekocode/protocol"
	"nekocode/runtime/api"
)

// runs is the publication boundary for the foreground controller. Implementing
// a new method internally must not add a method to Runtime. Consumers should
// use the narrow contracts in capabilities.go or define their own.
type runs interface {
	Interaction
	ConnectorRuntime
	ModelReader
	SessionManagement
	SubagentReader
	SubagentAttemptReader
	SubagentOutputReader
	WorktreeManager

	// Run admission, events and cancellation
	StartRunIfCurrent(context.Context, string, Input) (RunID, error)
	StartRunInSession(context.Context, string, Input) (RunID, string, error)
	SteerRun(context.Context, RunID, Input) error
	SteerRunIfCurrent(context.Context, string, Input) error
	CancelRunWithResult(context.Context, RunID) (RunCancellation, error)
	WaitRun(context.Context, RunID) error
	CurrentRun() (RunSnapshot, bool)
	LookupRun(RunID) (RunSnapshot, bool)
	Runs(int) []RunSnapshot
	Status() RuntimeStatus
	Capabilities() CapabilityManifest
	Notify(string)
	NotifyFrom(SourceRef, string)
	EventHistory(EventFilter) []Event
	ReplayEvents(context.Context, EventFilter) (<-chan Event, error)
	Close() error

	// Commands and interaction
	CommandCatalog() []string
	IsSlashCommand(string) bool
	ExecuteLocalCommandIfCurrent(context.Context, string, string) (string, LocalCommandResult, error)
	PrepareSideQuestion(string, string) (func(context.Context) (string, error), error)
	InteractionMode() InteractionMode
	SetInteractionMode(mode.ID) error
	SetInteractionModeIfCurrent(string, mode.ID) error
	CurrentAssistantRole() (string, string)
	PermissionMode() string
	SetFullAccess(bool) error

	// Session history and recording
	SessionActivityReader() api.SessionActivityReader
	SessionHistoryWindow(int, int) (SessionHistoryWindow, error)
	SessionMessagesPage(int, int) (SessionMessagePage, error)
	ReplayMessages() []DisplayMessage
	DeleteInactiveSession(string) error
	RenameSession(string, string) error
	BindRecordedSession(string)
	EnableDefaultEventRecording() error
	EnableEventRecording(string) error
	Checkpoints() ([]CheckpointInfo, error)
	Rewind(context.Context, string) (string, error)

	// Configuration and model selection
	ApplyConfig(ConfigView) (ConfigView, error)
	ApplyConfigChanges(ConfigView, ConfigView) (ConfigView, error)
	ConfigView() ConfigView
	ApplySessionSettings(SessionSettings) error
	ResolveModelProfile(ModelSpec) ModelProfile
	SelectSessionModel(string, *string) (ModelSelection, error)
	SwitchModel(string) (ModelSelection, error)
	SetReasoningEffort(string) error
	ImageAttachmentsEnabled() bool
	VisionEnabled() bool

	// Workspace, skills and tools
	ContextSnapshot() ContextSnapshot
	MemoryView(MemoryScope) MemoryView
	Metrics() MetricsSnapshot
	WorkspaceChanges() WorkspaceChanges
	ToolNames() []string
	SelectSkill(string) error
	ClearSelectedSkill() error
	RefreshSkillManagement() (SkillManagementView, error)
	SkillManagementView() SkillManagementView
	ShellProcessPage(string, string, int, int) (protocol.ShellProcessPage, error)
	StopShellProcess(string, string) error

	// Connectors and MCP
	Connect(context.Context, string, []string) (string, error)
	ConnectView() ConnectView
	Disconnect(string) (string, error)
	DeliverConnectorFile(context.Context, string, string) ([]string, error)
	RegisterConnector(string, ConnectorFactory)
	MCPAuthorizationAction(string, string, string) error
	ReplaceMCPServers(context.Context, string, []MCPServerSpec) error

	// Subagents and queued input
	SubagentObservationAvailable() bool
	DeleteSubagent(context.Context, string, string) error
	ExportSubagentOutputs(context.Context, string, string, io.Writer) error
	SearchSubagentOutputs(context.Context, string, string, string, int, int) (TaskSearchPage, error)
	SubmitBackgroundDemand(context.Context, string, Input) (RunID, error)
	ResumeBackgroundDemand(context.Context, string, RunID) error
	TaskControlScope() protocol.TaskRoleScope
}
