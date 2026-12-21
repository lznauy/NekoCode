package core

// CapabilityManifest lets an interaction surface discover optional features
// without probing methods or depending on a concrete bot.
type CapabilityManifest struct {
	Worktrees         bool   `json:"worktrees,omitempty"`
	SubagentList      bool   `json:"subagent_list,omitempty"`
	ShellProcessList  bool   `json:"shell_process_list,omitempty"`
	ShellProcessStop  bool   `json:"shell_process_stop,omitempty"`
	Memory            bool   `json:"memory"`
	CommandMenu       bool   `json:"command_menu"`
	SessionMessages   bool   `json:"session_messages"`
	InteractionModes  bool   `json:"interaction_modes"`
	Checkpoints       bool   `json:"checkpoints"`
	ModelCatalog      bool   `json:"model_catalog"`
	SessionCreate     bool   `json:"session_create"`
	SessionResume     bool   `json:"session_resume"`
	SessionRename     bool   `json:"session_rename"`
	SessionDelete     bool   `json:"session_delete"`
	Protocol          string `json:"protocol"`
	ToolCatalog       bool   `json:"tool_catalog"`
	Rewind            bool   `json:"rewind"`
	ModelSelection    bool   `json:"model_selection"`
	PermissionControl bool   `json:"permission_control"`
	Steering          bool   `json:"steering"`
	Commands          bool   `json:"commands"`
	Metrics           bool   `json:"metrics"`
	Models            bool   `json:"models"`
	Context           bool   `json:"context"`
	Extensions        bool   `json:"extensions"`
	Configuration     bool   `json:"configuration"`
	SessionHistory    bool   `json:"session_history"`
	Sessions          bool   `json:"sessions"`
	Connectors        bool   `json:"connectors"`
}

type RuntimeState string

const (
	RuntimeReady  RuntimeState = "ready"
	RuntimeBusy   RuntimeState = "busy"
	RuntimeClosed RuntimeState = "closed"
)

// RuntimeStatus is the small, stable health and lifecycle snapshot.
type RuntimeStatus struct {
	State        RuntimeState       `json:"state"`
	ActiveRun    RunID              `json:"active_run,omitempty"`
	RunStatus    RunStatus          `json:"run_status"`
	Capabilities CapabilityManifest `json:"capabilities"`
}
