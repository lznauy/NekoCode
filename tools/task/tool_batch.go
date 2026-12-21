package task

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"nekocode/tools/core"
	"nekocode/tools/taskbridge"
	"nekocode/tools/toolutil"
	"nekocode/tools/workspace"
)

// Sequential at the outer level: only the ordinary task executor owns worker slots.
type BatchTool struct{ toolutil.SequentialSafeTool }

func (*BatchTool) Name() string { return "task_batch" }

func (*BatchTool) Description() string {
	return "Run 5+ homogeneous independent Standard tasks sharing one prompt and acceptance criteria (short per-item id/input). For 2–4 distinct module tasks with separate instructions, prefer parallel task calls instead of nesting long prompts in one task_batch JSON. Only batch tasks that do not depend on each other's unmerged code or APIs. Returns ordered previews after all settle. Output paths are destinations only. Verify deliverables, use task_result for details and resume unfinished work by ID."
}

func (*BatchTool) Parameters() []core.Parameter {
	params := taskParameters(batchTask)
	return append(params, core.Parameter{Name: "items", Type: "array", Required: true, Description: "1–100 independent items; unique IDs and output paths.", Items: &core.Schema{Type: "object", Required: []string{"id", "input"}, Properties: map[string]core.Schema{
		"id":           {Type: "string", Description: "Stable short item identifier (up to 80 characters)."},
		"input":        {Type: "string", Description: "Source or target for this item."},
		"output":       {Type: "string", Description: "Optional unique workspace-relative output file."},
		"instructions": {Type: "string", Description: "Additional requirements for this item."},
	}}})
}

func (*BatchTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	dispatch := core.InvocationFromContext(ctx).Batch
	if dispatch == nil {
		return core.ToolOutput{}, fmt.Errorf("task_batch requires a parent agent")
	}
	shared := make(map[string]any)
	for _, p := range taskParameters(batchTask) {
		if v, ok := args[p.Name]; ok {
			shared[p.Name] = v
		}
	}
	for key := range args {
		if _, ok := shared[key]; !ok && key != "items" && key != "_preview" {
			return core.ToolOutput{}, fmt.Errorf("unknown task_batch parameter %q", key)
		}
	}
	items, err := decodeBatchItems(args["items"])
	if err != nil {
		return core.ToolOutput{}, err
	}
	if strings.TrimSpace(toolutil.OptStringArg(shared, "prompt", "")) == "" {
		allHaveInstructions := true
		for _, item := range items {
			if strings.TrimSpace(item.Instructions) == "" {
				allHaveInstructions = false
				break
			}
		}
		if !allHaveInstructions {
			return core.ToolOutput{}, fmt.Errorf("missing prompt parameter: task_batch requires a shared top-level prompt unless every item provides instructions")
		}
		shared["prompt"] = ""
	}
	if _, err := parseTaskSpec(shared, batchTask); err != nil {
		return core.ToolOutput{}, err
	}
	manager, _ := workspace.FromContext(ctx)
	if err := validateBatchItems(manager, items); err != nil {
		return core.ToolOutput{}, err
	}
	return dispatch(ctx, shared, items)
}

func decodeBatchItems(raw any) ([]taskbridge.BatchItem, error) {
	// Count the submitted slice before making a second copy for schema decoding.
	list := reflect.ValueOf(raw)
	if (list.Kind() != reflect.Slice && list.Kind() != reflect.Array) || list.Len() == 0 || list.Len() > 100 {
		return nil, fmt.Errorf("items must contain 1–100 entries (each with id and instructions); for a single task call task instead of task_batch")
	}
	if items, ok := raw.([]taskbridge.BatchItem); ok {
		// Normalizing IDs must not mutate an in-process caller's slice.
		return slices.Clone(items), nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var items []taskbridge.BatchItem
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&items); err != nil {
		return nil, fmt.Errorf("invalid items: %w", err)
	}
	if len(items) == 0 || len(items) > 100 {
		return nil, fmt.Errorf("items must contain 1–100 entries (each with id and instructions); for a single task call task instead of task_batch")
	}
	return items, nil
}

func validateBatchItems(manager *workspace.Manager, items []taskbridge.BatchItem) error {
	ids := map[string]bool{}
	var outputs []string
	var existing []os.FileInfo
	for i := range items {
		item := &items[i]
		item.ID = strings.TrimSpace(item.ID)
		if item.ID == "" || utf8.RuneCountInString(item.ID) > 80 || ids[item.ID] || strings.TrimSpace(item.Input) == "" {
			return fmt.Errorf("item %d requires a unique short id and nonempty input", i+1)
		}
		ids[item.ID] = true
		if item.Output == "" {
			continue
		}
		path, err := batchOutputPath(manager, *item)
		if err != nil {
			return err
		}
		for _, other := range outputs {
			// Relative comparison follows platform path rules, including on Windows.
			to, _ := filepath.Rel(other, path)
			from, _ := filepath.Rel(path, other)
			if filepath.IsLocal(to) || filepath.IsLocal(from) {
				return fmt.Errorf("conflicting output %q", item.Output)
			}
		}
		info, err := os.Stat(path)
		if err == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("output %q is not a regular file", item.Output)
			}
			for _, previous := range existing {
				if os.SameFile(info, previous) {
					return fmt.Errorf("duplicate output %q", item.Output)
				}
			}
			existing = append(existing, info)
		} else if !os.IsNotExist(err) {
			return err
		}
		outputs = append(outputs, path)
	}
	return nil
}

func batchOutputPath(manager *workspace.Manager, item taskbridge.BatchItem) (string, error) {
	if manager == nil || !filepath.IsLocal(item.Output) {
		return "", fmt.Errorf("item %q requires a workspace-relative output file", item.ID)
	}
	dir, file := filepath.Split(item.Output)
	if file == "" || file == "." || file == ".." {
		return "", fmt.Errorf("item %q requires an output file name", item.ID)
	}
	// Resolve normally harmless parent components before cleaning them.
	// A shell traverses a symlink before '..', while filepath.Join cleans
	// both components lexically. Dispatch only an unambiguous target.
	if end := strings.LastIndex(filepath.ToSlash(dir), "/../"); end >= 0 {
		prefix := dir[:end+3]
		physical, err := filepath.EvalSymlinks(manager.Primary() + string(filepath.Separator) + prefix)
		if err != nil {
			return "", fmt.Errorf("item %q: cannot resolve output directory: %w", item.ID, err)
		}
		lexical, err := manager.Resolve(prefix)
		if err != nil || physical != lexical {
			return "", fmt.Errorf("item %q has ambiguous output directory %q", item.ID, dir)
		}
	}
	path, err := manager.Resolve(item.Output)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(manager.Primary(), path)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("item %q has conflicting or out-of-workspace output %q", item.ID, item.Output)
	}
	return path, nil
}
