package task

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/taskbridge"
	"nekocode/tools/toolutil"
)

type TaskTool struct {
	toolutil.SafeReadOnlyTool
	run taskbridge.TaskRunner
}

// Parse the wire representation only. The owner resolves ceilings and defaults
// against the actual profile, so direct callers and model tools share one rule.
func taskStepArg(args map[string]any, name string) (int, error) {
	if _, supplied := args[name]; !supplied {
		return 0, nil
	}
	n, err := toolutil.RequireIntArg(args, name)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return n, nil
}

func NewTaskTool() *TaskTool { return &TaskTool{} }

func (t *TaskTool) Wire(run taskbridge.TaskRunner) {
	t.run = run
}

func (t *TaskTool) Name() string { return "task" }
func (t *TaskTool) Description() string {
	return "Delegate independent work to a worker with its own conversation. Match agent_profiles to required tools. Specify scope, owned paths and expected evidence. Dispatch 2–5 distinct independent tasks in parallel in the same turn (prefer parallel task calls over task_batch when each task has its own instructions); if task B depends on new code or APIs written by task A, finish and integrate A before starting B instead of running both in separate isolated workspaces. Workers cannot delegate or safely wait for queued siblings. The parent waits for the batch, verifies results and can resume partial work."
}

func (t *TaskTool) Parameters() []core.Parameter { return taskParameters(singleTask) }

type taskKind int

const (
	singleTask taskKind = iota
	batchTask
	backgroundTask
)

func taskParameters(kind taskKind) []core.Parameter {
	steps := core.Parameter{Name: "max_steps", Type: "integer", Description: "Optional hard step cap (1–150, within profile limits). At the cap the worker hands off."}
	isolation := core.Parameter{Name: "isolation", Type: "string", Enum: []string{"shared", "worktree", "snapshot"}, Description: "Omit for new writers to auto-select snapshot on dirty repos or worktree on clean Git HEAD. Pass worktree ONLY to exclude uncommitted changes; snapshot keeps staged, unstaged and non-ignored untracked files at creation; shared edits parent directly (single-writer, MCP or ignored files). Integrate isolated edits explicitly. Respect profile isolation. Omit on resume."}
	resume := core.Parameter{Name: "resume_id", Type: "string", Description: "Full saved task ID from task_list items[].id or the returned Subagent ID. Never use an attempt ID or resume running work. Omit profile and skills to inherit."}
	prompt := core.Parameter{Name: "prompt", Type: "string", Required: true, Description: "Self-contained task description with exact file paths and expected output."}
	if kind == batchTask {
		prompt.Required = false
		prompt.Description = "Shared task instructions (optional when every item supplies instructions)."
	}
	if kind == backgroundTask {
		steps.Description = "Default adaptive. Explicit cap 1–150 within profile and shared limits."
		isolation.Description = "Omit for new writers to auto-select snapshot on dirty repos or worktree on clean HEAD. Pass worktree ONLY to exclude uncommitted changes; shared for single-writer parent edits, MCP or ignored files. Integrate isolated edits explicitly. Required with inputs, after or fork_from. Omit on resume."
		resume.Description = "Full task ID (results[].id or task_list items[].id), never attempt_id. Inherits workspace, plan and omitted skills."
		prompt.Required = false
		prompt.Description = "Specify this worker's scope and outputs. Use repository-relative paths for isolated tasks. $request on the first line inserts the full request as context. Omit for a single initial inspect task. On resume describe remaining work."
	}
	params := []core.Parameter{steps, isolation}
	title := core.Parameter{Name: "title", Type: "string", Description: "Short task name, up to 80 characters."}
	if kind == batchTask {
		title.Description = "Optional batch label prefix, up to 80 characters (combined with each item id)."
	}
	params = append(params, title)
	if kind != batchTask {
		params = append(params, resume)
	}
	if kind != backgroundTask {
		params = append(params, core.Parameter{Name: "profile", Required: kind == batchTask, Type: "string", Description: "REQUIRED for new tasks (omit ONLY when resume_id is set). Role ID or unique short name from agent_profiles (e.g. coder, explore)."})
	}
	return append(params,
		core.Parameter{Name: "required_tools", Type: "array", Items: &core.Schema{Type: "string"}, Description: "Required role tools, e.g. shell for Git. Checked before dispatch. Grants no extra access."},
		core.Parameter{Name: "skills", Type: "array", Items: &core.Schema{Type: "string"}, Description: "Task-scoped skills accepted by the role. Cannot grant tools."}, prompt)
}

func (t *TaskTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	return t.execute(ctx, args, singleTask)
}

func (t *TaskTool) execute(ctx context.Context, args map[string]any, kind taskKind) (output core.ToolOutput, runErr error) {
	if t.run == nil {
		return core.ToolOutput{}, fmt.Errorf("task tool: not wired")
	}
	spec, err := parseTaskSpec(args, kind)
	if err != nil {
		// Only argument failures qualify for submission guidance. A runner
		// failure may already have side effects.
		if kind == backgroundTask {
			err = &taskbridge.InvalidSubmission{Err: err}
		}
		return core.ToolOutput{}, err
	}
	invocation := core.InvocationFromContext(ctx)
	cb := invocation.Task
	status := "failed"
	var summary protocol.RunSummary
	defer func() {
		if cb == nil || cb.Callback == nil {
			return
		}
		// A recorded stop reason takes precedence over late cancellation.
		// A provider error alone does not imply the caller cancelled the task.
		switch {
		case summary.StopReason == "cancelled" || (summary.StopReason == "" && ctx.Err() != nil):
			status = "interrupted"
		case runErr != nil:
			status = "failed"
			if summary.StopReason != "" {
				summary.StopReason = "execution_error"
			}
		}
		ev := protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentStatus: status, IsError: runErr != nil}
		if summary.StopReason != "" {
			ev.Summary = &summary
		}
		cb.Callback(ev)
	}()
	if cb != nil && cb.Begin != nil {
		if err := cb.Begin(ctx); err != nil {
			return core.ToolOutput{}, err
		}
	}
	subCtx := ctx
	if cb != nil {
		subCtx = taskbridge.WithTaskID(taskbridge.WithTaskCallback(ctx, cb.Callback), cb.ID)
	}
	result, err := t.run(subCtx, spec)
	if result == nil {
		if err == nil {
			err = fmt.Errorf("task tool: subagent returned nil result")
		}
		return core.ToolOutput{}, err
	}
	summary = result.Summary
	output = core.ToolOutput{Text: result.Content}
	if !invocation.BatchMember && result.ID != "" {
		output.Text = protocol.TaskIDPrefix + result.ID + "]\n" + output.Text
	}
	switch result.Status {
	case taskbridge.TaskStatusAccepted:
		return output, nil
	case taskbridge.TaskStatusCompleted:
		if err != nil {
			return output, fmt.Errorf("subagent reported completion with an error: %w", err)
		}
		status = "completed"
		return output, nil
	case taskbridge.TaskStatusPartial:
		status = "partial"
		if !invocation.BatchMember {
			output.Text = protocol.PartialTaskHeader + output.Text
		}
		if err != nil {
			return output, fmt.Errorf("subagent stopped before completion: %w", err)
		}
		return output, nil
	case taskbridge.TaskStatusFailed:
		if err == nil {
			err = fmt.Errorf("subagent failed")
		}
		return output, err
	default:
		return output, fmt.Errorf("subagent returned invalid status %d", result.Status)
	}
}

// parseTaskSpec is the common validation boundary for single, background and batch work.
func parseTaskSpec(args map[string]any, kind taskKind) (taskbridge.TaskSpec, error) {
	if kind == singleTask {
		if _, ok := args["read_only"]; ok {
			return taskbridge.TaskSpec{}, fmt.Errorf("read_only is not supported by task")
		}
		for _, param := range backgroundParameters() {
			if _, supplied := args[param.Name]; supplied {
				return taskbridge.TaskSpec{}, fmt.Errorf("%s is not supported by task", param.Name)
			}
		}
	}
	var spec taskbridge.TaskSpec
	var err error
	if kind == batchTask {
		spec.Prompt = toolutil.OptStringArg(args, "prompt", "")
	} else {
		spec.Prompt, err = toolutil.RequireStringArg(args, "prompt")
		if err != nil {
			return taskbridge.TaskSpec{}, err
		}
	}
	spec.Title = strings.TrimSpace(toolutil.OptStringArg(args, "title", ""))
	if utf8.RuneCountInString(spec.Title) > 80 {
		return taskbridge.TaskSpec{}, fmt.Errorf("title must be at most 80 characters")
	}
	if raw, exists := args["resume_id"]; exists {
		spec.ResumeID, _ = raw.(string)
		if strings.TrimSpace(spec.ResumeID) == "" {
			return taskbridge.TaskSpec{}, fmt.Errorf("resume_id must be a non-empty string")
		}
	}
	if raw, exists := args["isolation"]; exists {
		spec.Isolation, _ = raw.(string)
		if spec.Isolation != "shared" && spec.Isolation != "worktree" && spec.Isolation != "snapshot" {
			return taskbridge.TaskSpec{}, fmt.Errorf("isolation must be shared, worktree, or snapshot")
		}
	}
	if _, supplied := args["stage_steps"]; supplied {
		return taskbridge.TaskSpec{}, fmt.Errorf("stage_steps has been removed; use max_steps for this attempt")
	}
	spec.MaxSteps, err = taskStepArg(args, "max_steps")
	if err != nil {
		return taskbridge.TaskSpec{}, err
	}
	if spec.MaxSteps > taskbridge.MaxRequestedSteps {
		return taskbridge.TaskSpec{}, fmt.Errorf("max_steps exceeds %d", taskbridge.MaxRequestedSteps)
	}
	spec.Skills, err = toolutil.StringSliceArg(args, "skills")
	if err != nil {
		return taskbridge.TaskSpec{}, err
	}
	spec.RequiredTools, err = toolutil.StringSliceArg(args, "required_tools")
	if err != nil {
		return taskbridge.TaskSpec{}, err
	}
	if kind == backgroundTask {
		if err := parseBackgroundOptions(args, &spec); err != nil {
			return taskbridge.TaskSpec{}, err
		}
	} else if _, supplied := args["profile"]; supplied || spec.ResumeID == "" {
		spec.Profile, err = toolutil.RequireStringArg(args, "profile")
		if err != nil {
			return taskbridge.TaskSpec{}, fmt.Errorf("missing profile parameter; use agent_profiles to list roles")
		}
	}
	return spec, nil
}
