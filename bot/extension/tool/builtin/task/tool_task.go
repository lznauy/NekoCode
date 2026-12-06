package task

import (
	"context"
	"fmt"
	"nekocode/mode"
	"nekocode/protocol"
	"strings"
	"unicode/utf8"

	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/taskbridge"
	"nekocode/bot/extension/tool/runtime/toolutil"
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
	return "Delegate independent, multi-step work to a sub-agent with its own conversation. Give the task a short title; the prompt is detailed instructions, not its display name. Match the required operations to the tool ceiling in agent_profiles before dispatch. For Git reviews, provide status/diff evidence to a file-only reviewer, or choose a role with shell if the worker must run Git. Skills define workflow only and cannot expand the profile's tools. Include the goal, owned paths, constraints, and expected evidence. For concurrent implementation, assign the entry point and wiring alongside components. The parent resumes after the whole batch returns. Synchronous attempts periodically yield for coordinator review; a partial result carries the task ID for resume. Resolve any outstanding dependency before repeating a wait. A worker waiting for a sibling occupies a slot while that sibling may still be queued. Stable interfaces allow independent work now; checks that need a sibling’s output can run in a later batch. Follow the active work mode when choosing delegation or direct execution, and verify returned claims before relying on them. Sub-agents cannot delegate further tasks: when parallel fan-out is needed, invoke multiple task tools directly from the parent agent instead of asking one sub-agent to dispatch child tasks."
}

func (t *TaskTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "max_steps", Type: "integer", Description: "Optional worker step limit for this attempt (1–150, within the profile ceiling). At the effective limit the worker enters handoff. Unfinished work can be resumed by task ID."},
		{Name: "isolation", Type: "string", Enum: []string{"shared", "worktree"}, Description: "shared uses the original workspace; writes are visible to the parent. worktree creates a private Git HEAD checkout (excludes uncommitted parent changes). Results stay there until the user applies them with /worktree. Omit on resume to reuse saved mode. Cannot weaken a worktree profile to shared."},
		{Name: "title", Type: "string", Description: "Short task display name, at most 80 characters. Do not copy the full prompt."},
		{Name: "resume_id", Type: "string", Description: "Continue a saved subagent in the current parent session using the full task_list items[].id or the returned [Subagent ID]. Never use latest_attempt.id: it identifies an execution attempt, not a subagent. Omit profile and skills to reuse the saved capability profile and skills. Never resume a task that is still running."},
		{Name: "profile", Type: "string",
			Description: "Required for new tasks; omit when resume_id is supplied to inherit the saved profile. Use a role ID from agent_profiles. Check its available tools against the requested work. A unique short name also works."},
		{Name: "required_tools", Type: "array", Items: &core.Schema{Type: "string"}, Description: "Tools the worker must use for this task. Include shell when asking it to run Git or tests. Checked against the selected role before execution; omit for an evidence-only review with no specific tool requirement."},
		{Name: "skills", Type: "array", Required: false,
			Description: "Task-scoped skill names accepted by the selected role. Skills cannot grant tools.",
			Items:       &core.Schema{Type: "string"}},
		{Name: "prompt", Type: "string", Required: true,
			Description: "Self-contained task description with exact file paths and expected output."},
	}
}

func (t *TaskTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	return t.execute(ctx, args, false, nil)
}
func (t *TaskTool) execute(ctx context.Context, args map[string]any, readOnly bool, inputRefs []string) (output core.ToolOutput, runErr error) {
	var callback taskbridge.TaskCallbackFn
	switch cb := args["_sub_callback"].(type) {
	case taskbridge.TaskCallback:
		callback = cb.Callback
	case taskbridge.TaskCallbackFn:
		callback = cb
	}
	status := "failed"
	var summary protocol.RunSummary
	defer func() {
		if callback == nil {
			return
		}
		interrupted := summary.StopReason == "cancelled" || (summary.StopReason == "" && ctx.Err() != nil)
		if runErr != nil {
			status = "failed"
		}
		if interrupted {
			status = "interrupted"
		}
		if summary.StopReason != "" {
			if runErr != nil {
				summary.StopReason = "execution_error"
			}
			if interrupted {
				summary.StopReason = "cancelled"
			}
		}
		ev := protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentStatus: status}
		if summary.StopReason != "" {
			ev.Summary = &summary
		}
		if runErr != nil {
			ev.IsError = true
		}
		callback(ev)
	}()
	if cb, ok := args["_sub_callback"].(taskbridge.TaskCallback); ok && cb.Begin != nil {
		if err := cb.Begin(ctx); err != nil {
			return core.ToolOutput{}, err
		}
	}
	if t.run == nil {
		return core.ToolOutput{}, fmt.Errorf("task tool: not wired")
	}

	prompt, err := toolutil.RequireStringArg(args, "prompt")
	if err != nil {
		return core.ToolOutput{}, err
	}
	title := strings.TrimSpace(toolutil.OptStringArg(args, "title", ""))
	if utf8.RuneCountInString(title) > 80 {
		return core.ToolOutput{}, fmt.Errorf("title must be at most 80 characters")
	}

	skills, err := stringSliceArg(args, "skills")
	if err != nil {
		return core.ToolOutput{}, err
	}
	resumeID := ""
	if raw, exists := args["resume_id"]; exists {
		var ok bool
		resumeID, ok = raw.(string)
		if !ok || strings.TrimSpace(resumeID) == "" {
			return core.ToolOutput{}, fmt.Errorf("resume_id must be a non-empty string")
		}
	}
	requiredTools, err := stringSliceArg(args, "required_tools")
	if err != nil {
		return core.ToolOutput{}, err
	}

	profile := ""
	if _, supplied := args["profile"]; supplied || resumeID == "" {
		profile, err = toolutil.RequireStringArg(args, "profile")
		if err != nil {
			return core.ToolOutput{}, fmt.Errorf("missing profile parameter; use agent_profiles to list roles")
		}
	}

	isolation := toolutil.OptStringArg(args, "isolation", "")
	if raw, ok := args["isolation"]; ok {
		v, valid := raw.(string)
		snapshot, super := mode.FromContext(ctx)
		if !valid || (v != "shared" && v != "worktree" && !(v == "snapshot" && super && snapshot.ID == mode.SuperAgent)) {
			if super && snapshot.ID == mode.SuperAgent {
				return core.ToolOutput{}, fmt.Errorf("isolation must be shared, worktree, or snapshot")
			}
			return core.ToolOutput{}, fmt.Errorf("isolation must be shared or worktree")
		}
	}
	// Read sub-callback from args (injected by agent for TUI forwarding).
	subCtx := ctx
	switch cb := args["_sub_callback"].(type) {
	case taskbridge.TaskCallback:
		subCtx = taskbridge.WithTaskID(taskbridge.WithTaskCallback(ctx, cb.Callback), cb.ID)
		delete(args, "_sub_callback")
	case taskbridge.TaskCallbackFn:
		subCtx = taskbridge.WithTaskCallback(ctx, cb)
		delete(args, "_sub_callback")
	}

	after, err := stringSliceArg(args, "after")
	if err != nil {
		return core.ToolOutput{}, err
	}
	if len(after) > 8 {
		return core.ToolOutput{}, fmt.Errorf("at most 8 dependencies")
	}
	maxSteps, err := taskStepArg(args, "max_steps")
	if err != nil {
		return core.ToolOutput{}, err
	}
	if _, supplied := args["stage_steps"]; supplied {
		return core.ToolOutput{}, fmt.Errorf("stage_steps has been removed; use max_steps for this attempt")
	}
	result, err := t.run(subCtx, taskbridge.TaskSpec{RequiredTools: requiredTools, After: after, InputRefs: inputRefs, ReadOnly: readOnly,
		Isolation: isolation, Title: title, Prompt: prompt, Profile: profile, Skills: skills, ResumeID: resumeID, ForkID: toolutil.OptStringArg(args, "fork_from", ""), MaxSteps: maxSteps, ReviewPolicy: toolutil.OptStringArg(args, "review_policy", ""),
	})
	if result != nil {
		summary = result.Summary
	}
	if err != nil && result == nil {
		return core.ToolOutput{}, err
	}
	if result == nil {
		return core.ToolOutput{}, fmt.Errorf("task tool: subagent returned nil result")
	}

	output = core.ToolOutput{Text: result.Content}
	if result.ID != "" {
		output.Text = "[Subagent ID: " + result.ID + "]\n" + output.Text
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
		output.Text = "[Subagent returned a partial result]\n" + output.Text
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

func stringSliceArg(args map[string]any, name string) ([]string, error) {
	raw, ok := args[name]
	if !ok || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		if typed, ok := raw.([]string); ok {
			return append([]string(nil), typed...), nil
		}
		return nil, fmt.Errorf("%s must be an array of strings", name)
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		value, ok := item.(string)
		if !ok || value == "" {
			return nil, fmt.Errorf("%s must contain non-empty strings", name)
		}
		out = append(out, value)
	}
	return out, nil
}
