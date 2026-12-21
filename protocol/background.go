package protocol

import (
	"context"
	"errors"
	"fmt"
)

// ErrBackgroundResumeDeliveryPending marks a safe lifecycle rejection. A task
// with an unclaimed completion receipt can resume when coordination claims that attempt.
var ErrBackgroundResumeDeliveryPending = errors.New("background task notification is pending")

// PendingDelivery identifies the accepted task without parsing or hashing
// model-facing diagnostics. It never authorizes a new attempt.
type PendingDelivery struct{ TaskID string }

func (p *PendingDelivery) Error() string {
	return fmt.Sprintf("%s: task %q has finished. No new attempt started. Wait for its completion notice before resuming.", ErrBackgroundResumeDeliveryPending, p.TaskID)
}
func (*PendingDelivery) Unwrap() error { return ErrBackgroundResumeDeliveryPending }

// Explicit review policies are shared by task_submit and the scheduler.
const (
	ReviewImmediate = "immediate"
	ReviewBatch     = "batch"
	// MaxBackgroundInputs counts pinned report references and upstream tasks together.
	MaxBackgroundInputs = 8
)

// ValidReviewPolicy accepts an omitted host policy. On resume that preserves
// the stored policy. The tool rejects an explicitly supplied empty string.
func ValidReviewPolicy(value string) bool {
	return value == "" || value == ReviewImmediate || value == ReviewBatch
}

// BackgroundWork is a host-prepared execution. Model arguments never supply
// lifecycle callbacks or authority. Runtime owns the submitted execution.
type BackgroundWork struct {
	Isolation, SchedulingNote string
	// batch groups ordinary complete/continue handoffs until their stage settles.
	// Errors, blocked/decision outcomes and interaction waits bypass batching.
	// Empty means immediate for new host work and inherits on resume.
	ReviewPolicy string
	After        []string
	Prompt       string
	// UpdateSequenceFloor comes from canonical child-session metadata on resume.
	UpdateSequenceFloor                               uint64
	ID, SessionID, GroupID, Title, Profile, Workspace string
	ReadOnly                                          bool
	// Run receives the durably admitted identity in ExecutionFromContext(ctx).
	// Executors retain its AttemptID when creating their own attempt metadata.
	Run func(context.Context, BackgroundHost) (BackgroundResult, error)
	// After successful submission Runtime calls Release once, outside queue
	// locks, when the work ends or is discarded. The caller owns failed submissions.
	Release func()
}

type BackgroundUsage struct {
	TotalTokens, CacheHitTokens, CacheMissTokens, ToolUseCount int
	DurationMs                                                 int64
}
type BackgroundUsageSink interface{ Usage(BackgroundUsage) error }

type BackgroundHost interface {
	Step(StepEvent)
	Confirm(ConfirmRequest) ConfirmReply
	Ask(QuestionRequest) QuestionReply
}

// MaxBackgroundUpdateBytes bounds one instruction sent to a background task.
const MaxBackgroundUpdateBytes = 8192

// BackgroundInputSource supplies explicit user updates at model-turn boundaries.
// It is optional so existing hosts keep their execution contract.
type BackgroundUpdate struct {
	Sequence uint64
	Text     string
}

type BackgroundInputSource interface {
	ApplyUpdates(func([]BackgroundUpdate) error) error
}

type BackgroundReceipt struct {
	GroupID string `json:"plan_id,omitempty"`
	ID      string `json:"id"`
	Status  string `json:"status"`
}

type BackgroundSubmitter interface {
	SubmitBackground(context.Context, BackgroundWork) (BackgroundReceipt, error)
	CancelBackground(context.Context, string) error
}

// BackgroundPlanStatus is an optional trusted, demand-scoped activity query.
type BackgroundPlanStatus interface {
	PendingBackgroundPlan(groupID string) int
}

// BackgroundWait is a scheduler snapshot for one task in the caller's plan.
// The zero value does not authorize yielding the foreground.
type BackgroundWait struct {
	Running        bool
	ReviewPending  bool
	ReviewComplete bool
}

type BackgroundWaitStatus interface {
	BackgroundWait(groupID, taskID string) BackgroundWait
}

// BackgroundReviewStatus supports hosts that only report unclaimed reviews.
type BackgroundReviewStatus interface {
	PendingBackgroundReview(groupID, taskID string) (pending, complete bool)
}

type backgroundKey struct{}
type coordinationKey struct{}

type Coordination struct {
	PendingTasks   int
	PendingReviews int
	GroupID        string
	Notification   bool
}

// HasPending reports work or reviews still outstanding in this plan at dispatch.
func (c Coordination) HasPending() bool {
	return c.PendingTasks > 0 || c.PendingReviews > 0
}

func WithBackgroundSubmitter(ctx context.Context, host BackgroundSubmitter) context.Context {
	return context.WithValue(ctx, backgroundKey{}, host)
}
func BackgroundSubmitterFromContext(ctx context.Context) (BackgroundSubmitter, bool) {
	host, ok := ctx.Value(backgroundKey{}).(BackgroundSubmitter)
	return host, ok
}
func WithCoordination(ctx context.Context, c Coordination) context.Context {
	return context.WithValue(ctx, coordinationKey{}, c)
}
func CoordinationFromContext(ctx context.Context) Coordination {
	c, _ := ctx.Value(coordinationKey{}).(Coordination)
	return c
}

// BackgroundResult is submitted once when execution ends. Review, when present,
// is the complete report; Text is used only by text-only executors.
type BackgroundResult struct {
	Text   string      `json:"text,omitempty"`
	Review *TaskReview `json:"review,omitempty"`
}

// BackgroundResultReader reads committed reports within the current parent session.
// Tasks outside the scheduler may have child-session results. Active
// work and failed canonical commits return distinct errors.
var ErrBackgroundResultNotFound = errors.New("background result not found")

type BackgroundResultReader interface {
	ReadBackgroundResult(context.Context, string, ResultQuery) (ResultPage, error)
}

type backgroundResultReaderKey struct{}

func WithBackgroundResultReader(ctx context.Context, reader BackgroundResultReader) context.Context {
	return context.WithValue(ctx, backgroundResultReaderKey{}, reader)
}
func BackgroundResultReaderFromContext(ctx context.Context) (BackgroundResultReader, bool) {
	reader, ok := ctx.Value(backgroundResultReaderKey{}).(BackgroundResultReader)
	return reader, ok
}

// SubagentAttemptUsage is the persistable usage for a single execution attempt.
type SubagentAttemptUsage struct {
	Summary         RunSummary `json:"summary,omitzero"`
	TotalTokens     int        `json:"total_tokens,omitempty"`
	CacheHitTokens  int        `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens int        `json:"cache_miss_tokens,omitempty"`
	ToolUseCount    int        `json:"tool_use_count,omitempty"`
	DurationMs      int64      `json:"duration_ms,omitempty"`
	ContextTokens   int        `json:"context_tokens,omitempty"`
	ContextWindow   int        `json:"context_window,omitempty"`
}

// TaskQueued includes dependency waits before an attempt starts.
func TaskQueued(status string) bool {
	return status == "queued" || status == "waiting_dependencies"
}

// TaskAwaitingAttempt also covers tasks stopped before their first execution.
// In either case the latest archived attempt may belong to a prior submission.
func TaskAwaitingAttempt(status string, beforeAttempt bool) bool {
	return beforeAttempt || TaskQueued(status)
}

func TaskAwaitingInteraction(status string) bool {
	return status == "waiting_approval" || status == "waiting_question"
}

func TaskActive(status string) bool {
	return TaskQueued(status) || status == "running" || TaskAwaitingInteraction(status)
}
