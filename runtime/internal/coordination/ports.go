// Package coordination defines the operations that cross the foreground and
// background lifecycle boundary. Neither controller imports the other.
package coordination

import (
	"context"

	modelbudget "nekocode/agent/budget"
	"nekocode/protocol"
	"nekocode/runtime/api"

	"nekocode/runtime/internal/broker"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
	"nekocode/runtime/internal/taskview"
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

// Admission binds a demand to the displayed session and Super Agent mode.
// The coordinator must also claim the work before launch. Queued demands
// keep their IDs, while reviews and fresh input get new ones.
type Admission struct {
	SessionID string
	QueuedID  core.RunID
	Claim     func() error
}

type Host struct {
	Storage        TaskStorage
	SuperAgent     func() bool
	IsSlashCommand func(string) bool
	Gate           runcontrol.Gate
	Approvals      *broker.ApprovalBroker
	Questions      *broker.QuestionBroker
	EnsureOpen     func() error
	Idle           func() bool
	Session        func() string
	Role           func() protocol.TaskRoleScope
	Scheduling     func() int
	Notify         func(string)
	PublishStep    func(recordingID core.RunID, step protocol.StepEvent, sessionID string)
	BeginRecording func(core.RunID, string) func()
	RunCoordinator func(context.Context, context.Context, core.Input, Admission) (Outcome, error)
	StopForeground func(string) (finish func(), err error)
}

// TaskControl contains only operations exposed to runtime consumers.
type TaskControl interface {
	BackgroundTasks(string) ([]core.BackgroundTask, error)
	BackgroundUsage(string) (api.BackgroundUsage, error)
	BackgroundDemands(string) ([]core.BackgroundDemand, error)
	BackgroundTaskPrompt(string, string) (string, error)
	CancelBackgroundTask(context.Context, string, string) error
	StopBackgroundTasks(context.Context, string) error
	RetryBackgroundNotification(context.Context, string, string) error
	AppendBackgroundTask(context.Context, string, string, string) error
	DiscardBackgroundDemand(context.Context, string, core.RunID) error
}

// RunTasks is the limited task capability exposed to an admitted foreground run.
type RunTasks interface {
	CancelBackgroundTask(context.Context, string, string) error
	protocol.BackgroundResultReader
	Submit(context.Context, protocol.BackgroundWork) (protocol.BackgroundReceipt, error)
	PendingPlan(string, string) int
	PendingReview(sessionID, groupID, taskID string) (pending, complete bool)
}

// Tasks includes session management and scheduling, unavailable to run callbacks.
type Tasks interface {
	RunTasks
	Busy(...string) bool
	GoalBusy(string) (bool, error)
	SessionBusy(string) bool
	Signal()
	Close()
	Done() <-chan struct{}
	DeleteHistory(ctx context.Context, parent, id string) error
	ResumeDemand(context.Context, string, core.RunID, protocol.TaskRoleScope) error
	QueueInput(context.Context, core.Input) (core.RunID, error)
	CancelQueued(core.RunID) (bool, error)
	DemandDone(core.RunID) <-chan struct{}
	RefreshTransferred(string) (bool, error)
	ForgetBudgets(string)
	Acquire(string) (func(), error)
	ReleaseIdleHandoffs(*modelbudget.Budget)
	// ObserveAdmissions pins the session while the caller reads stored and live data.
	ObserveAdmissions(string) (func() map[string]*taskview.Admission, func(), error)
}
