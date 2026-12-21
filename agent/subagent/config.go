package subagent

import (
	_ "embed"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/agent/prompt"
	"nekocode/extension/roles"
	"nekocode/protocol"
	providertypes "nekocode/provider/types"
	"nekocode/tools/execution"
	runner "nekocode/tools/executor"
	"nekocode/tools/refbridge"
)

//go:embed prompts/subagent.md
var workerPrompt string

type Profile = roles.Profile

type AttemptUsage = protocol.SubagentAttemptUsage

// OutputEvent identifies the pending transcript record so observers can replace
// a live preview with its committed message without duplicating it.
type OutputEvent struct {
	Action          protocol.StepAction
	Text, Reasoning string
	MessageSeq      int
}

// RunConfig carries owner-resolved dependencies; the engine does not discover
// profiles or selected skills during a run. References may check the live skill
// version on inspect, without changing the selected workflow or tool ceiling.
type RunConfig struct {
	YieldToPeers   func(step int) bool // Optional shared-call limit for background work.
	StepCheckpoint int                 // Zero for explicit hard limits and foreground tasks.
	ReviewOnly     bool                // Read-only background assignment. Selects the report schema, grants no permissions.
	// ForegroundInterval bounds one synchronous attempt. Background workers have
	// their own coordinator and leave this zero.
	ForegroundInterval time.Duration
	// PendingUpdates is read only between model turns, never during a tool call.
	PendingUpdates func(func([]protocol.BackgroundUpdate) error) error
	// ResumeContext restores a task; persistence remains owned by the assembly layer.
	ResumeContext *ctxmgr.ManagerSnapshot
	// References supplies only this task's durable source; Run owns the live tail and actor binding.
	References        refbridge.Source
	IsolatedWorkspace bool
	Isolation         string
	SubagentID        string
	// AttemptID is assigned by the application that owns durable attempts.
	// An empty value means no durable attempt, never an inherited parent attempt.
	AttemptID   string
	SaveContext func(ctxmgr.ManagerSnapshot, string, string, AttemptUsage) error

	Prompt        string
	Profile       Profile
	SkillContents []string
	SkillList     string
	// SkillNames are resolved by the owner in the same order as SkillContents.
	SkillNames          []string
	onRequestPrepared   func()
	visibleReads        *readPreviews
	ProjectInstructions string
	ContextWindow       int
	CompactionWindow    int
	AutoCompactPercent  int
	OnStarted           func()
	OnText              func(string)
	OnReasoning         func(string)
	OnOutput            func(OutputEvent)
	// OnMessage receives non-empty complete model text, not a per-step end marker.
	OnMessage func(string)
	OnPhase   func(string)
	// AddTokens receives live estimates followed by signed corrections when
	// provider usage arrives. Summing the deltas yields the per-run usage.
	AddTokens            func(int, int)
	RecordLLMUsage       func(providertypes.StreamUsage)
	SessionID            string
	ConfirmFn            protocol.ConfirmFunc
	ConfigurePermissions func(*runner.Executor)
	Handoff              string // unverified prior-agent evidence, not instructions
	OnToolCall           func(protocol.StepEvent)
	ToolState            *execution.ExecutionState
	// Evaluated per model call so newly approved roots become visible.
	Environment prompt.EnvironmentProvider
	// Audit only; authorization uses the actor-local guard created by Run.
	Policy *policy.Policy
	guard  *policy.Policy
}
