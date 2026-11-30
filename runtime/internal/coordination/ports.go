// Package coordination defines the operations that cross the foreground and
// background lifecycle boundary. Neither controller imports the other.
package coordination

import (
	"context"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/backgroundstate"
	"nekocode/runtime/internal/broker"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
	"nekocode/runtime/internal/taskview"
	"nekocode/util/filelock"
	"nekocode/util/modelbudget"
)

type Outcome uint8

const (
	Rejected Outcome = iota
	Retry
	Interrupted
	Completed
)

// TaskStorage is the session-backed data a background controller can read or update.
type TaskStorage struct {
	StatePath func(string) string
	Deleted   func(string, string) bool
	Usage     func(string, string) (api.BackgroundUsage, error)
	Delete    func(string, string) error
}

type Host struct {
	Storage             TaskStorage
	SuperAgent          func() bool
	WorkspaceRoot       func() string
	WorkspaceWriteRoots func() []string
	Gate                runcontrol.Gate
	Approvals           *broker.ApprovalBroker
	Questions           *broker.QuestionBroker
	EnsureOpen          func() error
	Idle                func() bool
	Session             func() string
	Role                func() protocol.TaskRoleScope
	Scheduling          func() (int, bool)
	Notify              func(string)
	PublishStep         func(recordingID core.RunID, step protocol.StepEvent, sessionID string)
	BeginRecording      func(core.RunID, string) func()
	RunCoordinator      func(context.Context, context.Context, core.Input, func() error) (Outcome, error)
	StopForeground      func(string) (core.RunID, func(), error)
}

// TaskControl contains only operations exposed to runtime consumers.
type TaskControl interface {
	BackgroundTasks(string) ([]backgroundstate.Task, error)
	BackgroundUsage(string) (api.BackgroundUsage, error)
	BackgroundDemands(string) ([]backgroundstate.Demand, error)
	BackgroundTaskPrompt(string, string) (string, error)
	CancelBackgroundTask(context.Context, string, string) error
	StopBackgroundTasks(context.Context, string) error
	RetryBackgroundNotification(context.Context, string, string) error
	AppendBackgroundTask(context.Context, string, string, string) error
	DiscardBackgroundDemand(context.Context, string, core.RunID) error
}

// Tasks is the background capability set used by the foreground controller.
type Tasks interface {
	CancelBackgroundTask(context.Context, string, string) error
	protocol.BackgroundResultReader
	Busy() bool
	SessionBusy(string) bool
	Signal()
	Close()
	Done() <-chan struct{}
	Submit(context.Context, protocol.BackgroundWork) (protocol.BackgroundReceipt, error)
	PendingPlan(string, string) int
	DeleteHistory(parent, id string) error
	ResumeDemand(context.Context, string, core.RunID, protocol.TaskRoleScope) error
	QueueInput(context.Context, core.Input) (core.RunID, error)
	CancelQueued(core.RunID) (bool, error)
	DemandDone(core.RunID) <-chan struct{}
	RefreshTransferred(string) (bool, error)
	ForgetBudgets(string)
	Acquire(string) (func(), error)
	HasWorkspaceWriter() bool
	WorkspaceLease(context.Context, string, string) (*filelock.WorkspaceLease, error)
	ReleaseIdleHandoffs(*modelbudget.Budget)
	RecordingTarget(string) (core.RunID, string)
	// ObserveAdmissions pins the session while the caller reads stored and live data.
	ObserveAdmissions(string) (func(int, bool) map[string]taskview.Admission, func(), error)
}

type QueuedRunKey struct{}
type DemandSessionKey struct{}
