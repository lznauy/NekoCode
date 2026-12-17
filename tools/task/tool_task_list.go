package task

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/taskbridge"
	"nekocode/tools/toolutil"
)

const taskListOutputBudget = core.MaxOutputBytes

type TaskListTool struct {
	toolutil.SafeReadOnlyTool
	mu   sync.RWMutex
	list taskbridge.TaskLister
}

func NewTaskListTool() *TaskListTool { return &TaskListTool{} }

func (t *TaskListTool) Wire(list taskbridge.TaskLister) {
	t.mu.Lock()
	t.list = list
	t.mu.Unlock()
}

// Lister snapshots the provider shared by task_list and context references.
// No tool lock is held while the host reads a page.
func (t *TaskListTool) Lister() taskbridge.TaskLister {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.list
}

func (t *TaskListTool) Name() string { return "task_list" }

func (t *TaskListTool) Description() string {
	return "Find tasks in this session or diagnose scheduling. Use items[].id as resume_id for recorded tasks, including interrupted ones. Never use latest_attempt.id. For delivery=pending end the turn for automatic delivery instead of polling. Resume during delivery=claimed if needed. Follow next_call verbatim. Use task_result for full reports."
}

func (t *TaskListTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "attention_only", Type: "boolean", Description: "Show interaction waits, blockers, decisions, repeated issues, unavailable records and task, delivery or check failures."},
		{Name: "plan_id", Type: "string", Description: "Exact plan_id from a background acceptance receipt. group_review covers the entire visible group before other filters and pagination. Reported files are a worker preview, not proof of integration."},
		{Name: "query", Type: "string", Description: "Optional case-insensitive search over task ID, title, profile, and prompt preview."},
		{Name: "status", Type: "string", Description: "Optional exact task status filter, such as queued, running, waiting_dependencies, waiting_approval, waiting_question, completed, failed, partial, or interrupted."},
		{Name: "offset", Type: "integer", Description: "Zero-based result offset. Default 0."},
		{Name: "limit", Type: "integer", Description: "Maximum tasks to return, from 1 to 100. Default 20."},
	}
}

func (t *TaskListTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	list := t.Lister()
	if list == nil {
		return core.ToolOutput{}, fmt.Errorf("task_list: not wired")
	}
	filter, err := taskListFilter(args)
	if err != nil {
		return core.ToolOutput{}, err
	}
	page, err := list(ctx, filter)
	if err != nil {
		return core.ToolOutput{}, err
	}
	page.Items = slices.Clone(page.Items)
	for i := range page.Items {
		item := &page.Items[i]
		item.BeforeAttempt = protocol.TaskAwaitingAttempt(item.Status, item.BeforeAttempt)
		if !protocol.TaskReportVisible(item.Status, item.BeforeAttempt) {
			item.AttemptReport = protocol.AttemptReport{}
		}
		if item.BeforeAttempt {
			item.Result = ""
		}
		item.NextAction = taskListPreview(item.NextAction, 256)
		item.Title = taskListPreview(item.Title, 128)
		item.Prompt = taskListPreview(item.Prompt, 256)
		// Compare before clipping. Different reports can share a preview.
		const resultLimit = 512
		if item.LatestAttempt != nil && item.LatestAttempt.Result != "" {
			attempt := *item.LatestAttempt
			if attempt.Result == item.Result {
				attempt.Result = ""
			} else {
				attempt.Result = taskListPreview(attempt.Result, resultLimit)
			}
			item.LatestAttempt = &attempt
		}
		item.Result = taskListPreview(item.Result, resultLimit)
	}
	type listPage struct {
		taskbridge.TaskPage
		Review *protocol.PlanReview       `json:"group_review,omitempty"`
		Next   *taskbridge.TaskListFilter `json:"next_call,omitempty"`
	}
	review := page.GroupReview.ForModel()
	_, data, err := fitPage(len(page.Items), taskListOutputBudget, func(n int) listPage {
		out := listPage{TaskPage: page, Review: review}
		if n < len(page.Items) {
			out.Items = page.Items[:n]
			out.NextOffset = filter.Offset + n
			out.HasMore = true
		}
		if out.HasMore {
			next := filter
			next.Offset = out.NextOffset
			out.Next = &next
		}
		return out
	})
	if err != nil {
		return core.ToolOutput{}, err
	}
	if data == nil {
		return core.ToolOutput{}, fmt.Errorf("task_list: task metadata exceeds output budget at offset %d; narrow query or status", filter.Offset)
	}
	return core.ToolOutput{Text: string(data)}, nil
}

func taskListPreview(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return protocol.SubagentTextPreview(text, limit) + "…[truncated]"
}

func taskListFilter(args map[string]any) (taskbridge.TaskListFilter, error) {
	var query, status, group string
	for _, key := range []string{"plan_id", "group_id", "query", "status"} {
		if _, present := args[key]; !present {
			continue
		}
		value, err := toolutil.StringArg(args, key)
		if err != nil {
			return taskbridge.TaskListFilter{}, err
		}
		switch key {
		case "query":
			query = value
		case "status":
			status = value
		default:
			if strings.TrimSpace(value) == "" {
				return taskbridge.TaskListFilter{}, fmt.Errorf("%s cannot be blank", key)
			}
			if group != "" && group != value {
				return taskbridge.TaskListFilter{}, fmt.Errorf("conflicting plan_id and legacy group_id")
			}
			group = value
		}
	}
	attention, ok := args["attention_only"].(bool)
	if _, supplied := args["attention_only"]; supplied && !ok {
		return taskbridge.TaskListFilter{}, fmt.Errorf("attention_only must be a boolean")
	}
	offset, err := toolutil.OptIntArg(args, "offset", 0)
	if err != nil {
		return taskbridge.TaskListFilter{}, err
	}
	limit, err := toolutil.OptIntArg(args, "limit", 20)
	if err != nil {
		return taskbridge.TaskListFilter{}, err
	}
	if offset < 0 || limit < 1 || limit > 100 {
		return taskbridge.TaskListFilter{}, fmt.Errorf("offset must be non-negative and limit must be between 1 and 100")
	}
	return taskbridge.TaskListFilter{AttentionOnly: attention, GroupID: group, Query: query, Status: status, Offset: offset, Limit: limit}, nil
}
