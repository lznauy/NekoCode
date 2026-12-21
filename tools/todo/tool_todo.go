package todo

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/toolutil"
)

// Both tools use the same transaction and interaction binding.
type UpdateTool struct {
	toolutil.SequentialSafeTool
	mu    sync.Mutex
	apply protocol.TodoUpdateFunc
}

type CreateTool struct{ *UpdateTool }

func (t *UpdateTool) SetApplyFn(fn protocol.TodoUpdateFunc) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.apply = fn
}

func (*CreateTool) Name() string { return protocol.TodoCreateTool }
func (*CreateTool) Description() string {
	return "Create a checklist for this demand, or append new pending steps to its existing plan. Give each step a distinct outcome. Set sequential=true when the user requests ordered, one-by-one completion (依次、逐项完成); otherwise use false to allow independent work. The plan keeps this choice."
}
func (*CreateTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "titles", Type: "array", Required: true, Items: &core.Schema{Type: "string"}, Description: "Titles in plan order. New steps receive stable numbers."},
		{Name: "sequential", Type: "boolean", Required: true, Description: "True for explicitly sequential progress; false for ordinary or parallel work."},
	}
}
func (t *CreateTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	titles, ok := args["titles"].([]any)
	if !ok || len(titles) == 0 {
		return core.ToolOutput{}, fmt.Errorf("titles must be a nonempty array of strings")
	}
	sequential, ok := args["sequential"].(bool)
	if !ok {
		return core.ToolOutput{}, fmt.Errorf("set sequential=true for one-by-one completion or false for ordinary progress")
	}
	if len(args) != 2 {
		return core.ToolOutput{}, fmt.Errorf("todo_create accepts only titles and sequential")
	}
	items := make([]protocol.TodoItem, 0, len(titles))
	for _, v := range titles {
		title, ok := v.(string)
		if !ok || strings.TrimSpace(title) == "" {
			return core.ToolOutput{}, fmt.Errorf("each title must be a nonempty string")
		}
		items = append(items, protocol.TodoItem{Content: title, Status: "pending"})
	}
	return t.commit(ctx, protocol.TodoUpdate{Items: items, Patch: true, Sequential: &sequential})
}

func (*UpdateTool) Name() string { return protocol.TodoUpdateTool }
func (*UpdateTool) Description() string {
	return "Before working on a planned step, mark it in_progress, then perform the work. Mark completed (include a brief verified result when helpful; required in goal or delegated runs), or blocked with the reason. If a result already exists when you first track it, record it directly. Batch independent starts or outcomes. You can record consecutive results and start the next step together. Report separately if the user requested step-by-step updates. The checklist displays routine progress; report blockers and outcomes without narrating every checkmark. To reopen a saved plan send plan_id alone."
}
func (*UpdateTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "updates", Type: "array", Description: "Only changed steps. Example: [{\"step\":1,\"status\":\"completed\",\"result\":\"Regression test passed\"}].", Items: &core.Schema{Type: "object", Required: []string{"step"}, Properties: map[string]core.Schema{
			"step":   {Type: "integer", Description: "Stable number from this plan."},
			"status": {Type: "string", Enum: []string{"pending", "in_progress", "completed", "blocked", "cancelled"}},
			"result": {Type: "string", Description: "Brief actual outcome (recommended; required in goal or delegated runs)."},
			"reason": {Type: "string", Description: "Required for blocking, cancellation or reopening."},
			"title":  {Type: "string", Description: "Only when renaming this step."},
		}}},
		{Name: "plan_id", Type: "string", Description: "Omit for the active plan. Use the returned ID to select a saved plan. Background notifications may update only their own plan."},
	}
}

func (t *UpdateTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	var update protocol.TodoUpdate
	for k := range args {
		if k != "updates" && k != "plan_id" {
			return core.ToolOutput{}, fmt.Errorf("unknown todo_update field %q", k)
		}
	}
	if _, ok := args["plan_id"]; ok {
		id, err := toolutil.RequireStringArg(args, "plan_id")
		if err != nil || strings.TrimSpace(id) == "" {
			return core.ToolOutput{}, fmt.Errorf("plan_id must be a nonempty string")
		}
		update.PlanID = id
	}
	if _, ok := args["updates"]; !ok && update.PlanID != "" {
		update.SelectOnly = true
		return t.commit(ctx, update)
	}
	rows, ok := args["updates"].([]any)
	if !ok || len(rows) == 0 {
		return core.ToolOutput{}, fmt.Errorf("supply nonempty updates, or plan_id alone to inspect a saved plan")
	}
	for _, row := range rows {
		fields, ok := row.(map[string]any)
		if !ok {
			return core.ToolOutput{}, fmt.Errorf("each update must be an object")
		}
		step, err := toolutil.RequireIntArg(fields, "step")
		if err != nil || step < 1 {
			return core.ToolOutput{}, fmt.Errorf("step must be a positive integer from this plan")
		}
		item := protocol.TodoItem{Step: step}
		for key, raw := range fields {
			if key == "step" {
				continue
			}
			v, ok := raw.(string)
			if !ok || strings.TrimSpace(v) == "" {
				return core.ToolOutput{}, fmt.Errorf("%s must be a nonempty string", key)
			}
			switch key {
			case "status":
				item.Status = v
			case "result":
				item.Result = v
			case "reason":
				item.Reason = v
			case "title":
				item.Content = v
			default:
				return core.ToolOutput{}, fmt.Errorf("unknown update field %q", key)
			}
		}
		if len(fields) == 1 {
			return core.ToolOutput{}, fmt.Errorf("supply a change for step %d", step)
		}
		update.Items = append(update.Items, item)
	}
	update.Patch = true
	return t.commit(ctx, update)
}

func (t *UpdateTool) commit(ctx context.Context, update protocol.TodoUpdate) (core.ToolOutput, error) {
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}
	t.mu.Lock()
	apply := t.apply
	t.mu.Unlock()
	if apply == nil {
		return core.ToolOutput{}, fmt.Errorf("todo plan storage is not available")
	}
	plan, err := apply(update)
	if err != nil {
		return core.ToolOutput{}, err
	}
	var b strings.Builder
	openSuffix := ""
	if update.Sequential == nil && !update.SelectOnly {
		var open []string
		for i, it := range plan.Items {
			if it.Status == "pending" || it.Status == "in_progress" {
				if len(open) == 12 {
					open = append(open, "…")
					break
				}
				open = append(open, strconv.Itoa(it.StepNumber(i)))
			}
		}
		if len(open) > 0 {
			openSuffix = ", open: " + strings.Join(open, ", ")
		}
	}
	fmt.Fprintf(&b, "Plan %s (sequential=%t, %d/%d completed%s):", plan.ID, plan.Sequential, protocol.CountCompleted(plan.Items), len(plan.Items), openSuffix)
	changed := map[int]bool{}
	for _, item := range update.Items {
		changed[item.Step] = true
	}
	for i, it := range plan.Items {
		step := it.StepNumber(i)
		if update.Sequential == nil && !update.SelectOnly && !changed[step] {
			continue
		}
		fmt.Fprintf(&b, "\n%d. %s %s %s", step, it.StatusIcon(), it.Status, todoPreview(it.Content))
		if it.Result != "" {
			fmt.Fprintf(&b, " [result: %s]", todoPreview(it.Result))
		}
		if it.Reason != "" {
			fmt.Fprintf(&b, " (%s)", todoPreview(it.Reason))
		}
	}
	if update.Sequential != nil {
		b.WriteString("\nBefore starting work, call todo_update with the step number(s) you are starting and status=in_progress. Leave queued steps pending.")
	}
	return core.ToolOutput{Text: b.String()}, nil
}

func todoPreview(text string) string {
	preview := protocol.SubagentTextPreview(text, 64)
	if len(preview) < len(text) {
		return preview + "…"
	}
	return preview
}
