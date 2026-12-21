package runtime

import (
	"context"
)

// Consumer-facing capability groups keep transport contracts composable.
// ServiceGroups supplies application callbacks at the composition root;
// consumers depend only on the capabilities they actually use.
type RunControl interface {
	StartRun(context.Context, Input) (RunID, error)
	CancelRun(context.Context, RunID) error
}

type RunEvents interface {
	Events(context.Context, EventFilter) (<-chan Event, error)
}

type HumanInteraction interface {
	DecideApproval(context.Context, string, ApprovalDecision) error
	AnswerQuestion(context.Context, string, QuestionReply) error
}

type SessionReader interface {
	CurrentSessionID() string
	ListSessions() []SessionMeta
	SessionMessages() []DisplayMessage
}

type SessionManagement interface {
	SessionReader
	NewSession() (SessionMeta, error)
	ResumeSession(string) error
	DeleteSession(string) error
}

type ModelReader interface {
	ModelOptions() ([]ModelOption, string)
	CurrentModel() ModelSelection
}

type ObservationReader interface {
	ObservedOverview() ObserveOverview
	ObservedRuns(ObservedRunFilter) []ObservedRunSummary
	ObservedRun(RunID) (ObservedRunDetail, bool)
	ObservedSourceKinds() []string
	ObservedToolCatalog() []string
	Prometheus() string
}

// Interaction groups run control, human replies, event streaming and command
// discovery for transports such as HTTP. Clients displaying a specific
// conversation should bind actions to that session with the IfCurrent methods.
type Interaction interface {
	RunControl
	HumanInteraction
	RunEvents
	CommandMenu(context.Context, string) (CommandMenu, bool)
}

type SubagentReader interface {
	Subagents(SubagentFilter) (SubagentPage, error)
	SubagentHistory(sessionID, id string, before, limit int) (SubagentHistoryPage, error)
}

// SubagentAttemptReader pages the attempts of a single task.
type SubagentAttemptReader interface {
	SubagentAttempts(sessionID, id string, before, limit int) (SubagentAttemptPage, error)
}

// SubagentOutputReader pages a committed tool result without accepting file paths.
type SubagentOutputReader interface {
	SubagentToolOutput(sessionID, id string, sequence int, offset int64) (SubagentOutputPage, error)
}

// WorktreeManager manages private task checkouts in the selected session.
type WorktreeManager interface {
	Worktree(context.Context, WorktreeRequest) (WorktreeResult, error)
}
