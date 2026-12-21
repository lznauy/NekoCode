package task

import (
	"context"
	"fmt"
	"strings"

	"nekocode/agent/mode"
	"nekocode/extension/roles"
	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/taskbridge"
	"nekocode/tools/toolutil"
)

type SubmitTool struct{ TaskTool }

func NewSubmitTool() *SubmitTool                                    { return &SubmitTool{} }
func (*SubmitTool) Name() string                                    { return "task_submit" }
func (*SubmitTool) ExecutionMode(map[string]any) core.ExecutionMode { return core.ModeSequential }
func (*SubmitTool) Description() string {
	return "Start background work in Super Agent mode. Use tool_scope=general for edits. For independent read-only review of integrated changes use isolation=shared and tool_scope=inspect. inspect stays read-only on resume. Dispatch independent tasks together; if a task depends on another task's unmerged code/APIs, integrate the upstream work first (after shares reports only, not files). Resume via resume_id after the completion notice."
}
func (t *SubmitTool) Parameters() []core.Parameter {
	return append(taskParameters(backgroundTask), backgroundParameters()...)
}

func backgroundParameters() []core.Parameter {
	return []core.Parameter{
		{Name: "tool_scope", Type: "string", Enum: []string{"general", "inspect", "read_tools_only"}, Description: "Use inspect for local analysis and offline tests. Linux shell with read-only workspace and optional per-command temporary files, no edits or MCP. read_tools_only excludes commands too. Default general for implementation and tests requiring workspace writes."},
		{Name: "inputs", Type: "array", Items: &core.Schema{Type: "string"}, Description: fmt.Sprintf("Exact terminal result_ref values. Share reports only. Omit on resume. At most %d inputs and after combined.", protocol.MaxBackgroundInputs)},
		{Name: "fork_from", Type: "string", Description: "Omit for fresh tasks. To fork, pass a real terminal executor ID to inherit its report and tool ceiling without files. Requires isolation. Excludes resume_id and after."},
		{Name: "review_policy", Type: "string", Enum: []string{protocol.ReviewImmediate, protocol.ReviewBatch}, Description: "batch groups independent results by default. Use immediate for incremental decisions. Blocks and interaction waits surface immediately. Omit on resume to preserve."},
		{Name: "after", Type: "array", Items: &core.Schema{Type: "string"}, Description: "Existing task IDs in this session. Start after all succeed and share their reports only. Resume the source task to verify its files."},
	}
}
func (t *SubmitTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	if s, ok := mode.FromContext(ctx); !ok || s.ID != mode.SuperAgent {
		return core.ToolOutput{}, fmt.Errorf("task_submit requires Super Agent mode")
	}
	if _, ok := protocol.BackgroundSubmitterFromContext(ctx); !ok {
		return core.ToolOutput{}, fmt.Errorf("host does not support background tasks")
	}
	return t.execute(ctx, args, backgroundTask)
}

// Background-only defaults never become model arguments. Omission on resume
// inherits the saved policy and input references.
func parseBackgroundOptions(args map[string]any, spec *taskbridge.TaskSpec) error {
	if _, supplied := args["profile"]; supplied {
		return fmt.Errorf("task_submit uses the dedicated executor; profile selection is not supported")
	}
	if raw, supplied := args["review_policy"]; supplied {
		value, _ := raw.(string)
		if value == "" {
			return fmt.Errorf("review_policy must be immediate or batch")
		}
		spec.ReviewPolicy = value
	}
	if raw, supplied := args["fork_from"]; supplied {
		id, valid := raw.(string)
		if !valid || strings.TrimSpace(id) == "" {
			return fmt.Errorf("fork_from must be a nonempty task ID")
		}
		spec.ForkID = id
	}
	for _, name := range []string{"after", "inputs", "required_tools"} {
		if raw, supplied := args[name]; supplied && raw == nil {
			return fmt.Errorf("%s must be an array", name)
		}
	}
	if _, supplied := args["read_only"]; supplied {
		return fmt.Errorf("read_only is no longer supported: it removed shell even for read-only reviews. Use tool_scope=inspect for read-only Git or general for tests requiring temporary files. No task was started")
	}

	if raw, supplied := args["tool_scope"]; supplied {
		switch raw {
		case "general":
		case "inspect":
			spec.Inspect = true
		case "read_tools_only":
			spec.ReadOnly = true
		default:
			return fmt.Errorf("tool_scope must be general, inspect or read_tools_only")
		}
	}
	var err error
	spec.InputRefs, err = toolutil.StringSliceArg(args, "inputs")
	if err != nil {
		return err
	}
	spec.After, err = toolutil.StringSliceArg(args, "after")
	if err != nil {
		return err
	}
	spec.Profile = roles.ExecutorID
	if spec.ReviewPolicy == "" && spec.ResumeID == "" {
		spec.ReviewPolicy = protocol.ReviewBatch
	}
	return spec.ValidateBackground(roles.ExecutorID)
}

type CancelTool struct{ toolutil.SafeReadOnlyTool }

func (*CancelTool) Name() string { return "task_cancel" }
func (*CancelTool) Description() string {
	return "Cancel a background task belonging to the current parent session by its task ID. Cancelling does not undo completed changes."
}
func (*CancelTool) Parameters() []core.Parameter {
	return []core.Parameter{{Name: "id", Type: "string", Required: true, Description: "Background task ID"}}
}
func (*CancelTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	if s, ok := mode.FromContext(ctx); !ok || s.ID != mode.SuperAgent {
		return core.ToolOutput{}, fmt.Errorf("task_cancel requires Super Agent mode")
	}
	host, ok := protocol.BackgroundSubmitterFromContext(ctx)
	if !ok {
		return core.ToolOutput{}, fmt.Errorf("host does not support background tasks")
	}
	id, err := toolutil.RequireStringArg(args, "id")
	if err != nil {
		return core.ToolOutput{}, err
	}
	if err := host.CancelBackground(ctx, id); err != nil {
		return core.ToolOutput{}, err
	}
	return core.ToolOutput{Text: "Cancellation requested for task " + id}, nil
}
