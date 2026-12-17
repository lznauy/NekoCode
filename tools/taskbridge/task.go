package taskbridge

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"nekocode/protocol"
	"nekocode/tools/core"
)

// DefaultMaxConcurrentTasks is used when no delegated execution limit is configured.
const DefaultMaxConcurrentTasks = 8

// MaxRequestedSteps bounds model-selected budgets, independently of a host
// profile's larger allowed ceiling. Zero in TaskSpec means omitted.
const MaxRequestedSteps = 150
const DefaultBackgroundSteps = 12

// TaskStatus is the tool-layer view of delegated task completion.
type TaskStatus int

const (
	TaskStatusCompleted TaskStatus = iota
	TaskStatusFailed
	TaskStatusPartial
	TaskStatusAccepted
)

// TaskResult is returned by a delegated task runner.
type TaskResult struct {
	Summary protocol.RunSummary
	ID      string
	Status  TaskStatus
	Content string
}

// TaskSpec describes one delegated task without coupling the task tool to a
// concrete sub-agent implementation. Profile defines the capability ceiling;
// Skills supply task-scoped workflows and cannot grant additional tools.
type TaskSpec struct {
	RequiredTools []string
	After         []string
	InputRefs     []string
	ReadOnly      bool
	Inspect       bool
	Isolation     string
	ResumeID      string
	ForkID        string
	MaxSteps      int
	ReviewPolicy  string
	Title         string
	Prompt        string
	Profile       string
	Skills        []string
}

// ValidateBackground applies the same constraints to tool and host submissions
// before inheriting any workspace, input or capability from a saved task.
func (spec TaskSpec) ValidateBackground(executor string) error {
	if spec.Profile != "" && spec.Profile != executor {
		return fmt.Errorf("only dedicated executor tasks can be submitted by Super Agent")
	}
	if !protocol.ValidReviewPolicy(spec.ReviewPolicy) {
		return fmt.Errorf("review_policy must be immediate or batch")
	}
	if len(spec.After)+len(spec.InputRefs) > protocol.MaxBackgroundInputs {
		return fmt.Errorf("at most %d dependencies and result references combined", protocol.MaxBackgroundInputs)
	}
	if spec.ForkID != "" {
		if err := validateFork(spec.ResumeID, spec.Isolation, spec.After != nil); err != nil {
			return err
		}
	}
	if spec.ResumeID != "" && spec.Isolation == "snapshot" {
		return fmt.Errorf("snapshot is for new tasks; omit isolation on resume to reuse the saved workspace")
	}
	if spec.ResumeID != "" && len(spec.After) > 0 {
		return fmt.Errorf("new dependencies require a new task; resume uses the previously shared result inputs")
	}
	if spec.ResumeID == "" && spec.Isolation == "" && (len(spec.After) > 0 || len(spec.InputRefs) > 0) {
		return fmt.Errorf("after/inputs share reports only, not workspace files. Choose isolation=shared, worktree or snapshot explicitly for a new report-processing task; use resume_id of the upstream task to inspect or verify its actual saved code. No task was started")
	}
	return validateRequiredTools(spec.RequiredTools, spec.ReadOnly)
}

func validateRequiredTools(names []string, readOnly bool) error {
	if len(names) > 32 {
		return fmt.Errorf("at most 32 required tools")
	}
	for _, name := range names {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("required_tools must contain non-empty tool names")
		}
		if readOnly && (name == "shell" || strings.HasPrefix(name, "mcp__") || name == "capability") {
			return fmt.Errorf("tool_scope=read_tools_only excludes required tool %q; use general. No task was started", name)
		}
	}
	return nil
}

// A non-nil dependency list is explicit even when empty.
func validateFork(resumeID, isolation string, hasAfter bool) error {
	switch {
	case resumeID != "":
		return errors.New("fork_from and resume_id are mutually exclusive")
	case isolation == "":
		return errors.New("fork_from requires explicit isolation for the new workspace")
	case hasAfter:
		return errors.New("fork_from cannot combine with after; pass completed inputs explicitly")
	}
	return nil
}

// TaskRunner executes a delegated task without exposing the concrete sub-agent
// implementation to builtin tools.
type TaskRunner func(ctx context.Context, spec TaskSpec) (*TaskResult, error)

type TaskListFilter struct {
	AttentionOnly bool   `json:"attention_only,omitempty"`
	GroupID       string `json:"plan_id,omitempty"`
	// Trusted assembly controls scope and ordering, never model arguments.
	SessionID        string `json:"-"`
	PrioritizeActive bool   `json:"-"`
	Query            string `json:"query,omitempty"`
	Status           string `json:"status,omitempty"`
	Offset           int    `json:"offset"`
	Limit            int    `json:"limit"`
}

// The model needs the attempt identity to read evidence or an archived result.
// Transcript bounds, usage and timings stay on the runtime API.
type TaskAttemptSummary struct {
	ID     string `json:"id"`
	Seq    int    `json:"seq"`
	Status string `json:"status"`
	Result string `json:"result,omitempty"`
}

type TaskSummary struct {
	protocol.AttemptReport
	Attention      string              `json:"attention,omitempty"`
	GroupID        string              `json:"plan_id,omitempty"`
	BeforeAttempt  bool                `json:"before_attempt,omitempty"`
	WorkspaceKind  string              `json:"workspace_kind,omitempty"`
	QueueReason    string              `json:"queue_reason,omitempty"`
	SchedulingNote string              `json:"scheduling_note,omitempty"`
	Delivery       string              `json:"delivery,omitempty"`
	Isolation      string              `json:"isolation,omitempty"`
	Recorded       bool                `json:"recorded"`
	Title          string              `json:"title,omitempty"`
	ID             string              `json:"id"`
	Profile        string              `json:"profile"`
	Status         string              `json:"status"`
	Prompt         string              `json:"prompt,omitempty"`
	Result         string              `json:"result,omitempty"`
	RunCount       int                 `json:"run_count,omitempty"`
	LatestAttempt  *TaskAttemptSummary `json:"latest_attempt,omitempty"`
}

type TaskPage struct {
	GroupReview *protocol.GroupReview `json:"group_review,omitempty"`
	Items       []TaskSummary         `json:"items"`
	SessionID   string                `json:"session_id"`
	Total       int                   `json:"total"`
	NextOffset  int                   `json:"next_offset"`
	HasMore     bool                  `json:"has_more"`
}

type TaskLister func(ctx context.Context, filter TaskListFilter) (TaskPage, error)

type TaskCallbackFn = core.TaskCallbackFn
type TaskCallback = core.TaskCallback
type taskCallbackCtxKey struct{}

// WithTaskCallback returns a child context carrying a delegated task callback.
func WithTaskCallback(ctx context.Context, cb TaskCallbackFn) context.Context {
	return context.WithValue(ctx, taskCallbackCtxKey{}, cb)
}

// TaskCallbackFromCtx retrieves a delegated task callback from context. A stored
// nil callback reports absence: callers invoke the result without a nil check,
// so a nil would otherwise panic at the delegation site.
func TaskCallbackFromCtx(ctx context.Context) (TaskCallbackFn, bool) {
	cb, ok := ctx.Value(taskCallbackCtxKey{}).(TaskCallbackFn)
	if !ok || cb == nil {
		return nil, false
	}
	return cb, true
}

// WithTaskID attaches the runtime's sub-agent identity to delegated interactions.
func WithTaskID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, taskIDKey{}, id)
}

type taskIDKey struct{}

func TaskIDFromCtx(ctx context.Context) string { id, _ := ctx.Value(taskIDKey{}).(string); return id }
