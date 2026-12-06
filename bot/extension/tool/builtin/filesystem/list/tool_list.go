package list

import (
	"context"
	"fmt"
	"os"
	"strings"

	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/toolutil"
)

type ListTool struct {
	toolutil.SafeReadOnlyTool
}

func (t *ListTool) Name() string { return "list" }
func (t *ListTool) Description() string {
	return "List the immediate entries of one directory, including dotfiles, sorted by name. Use tree for a nested overview or glob to find paths by pattern."
}

func (t *ListTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "path", Type: "string", Required: true, Description: "Directory path to list; hidden dotfiles are included"},
	}
}

func (t *ListTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}
	path, err := toolutil.RequireStringArg(args, "path")
	if err != nil {
		return core.ToolOutput{}, err
	}

	safePath, err := toolutil.ValidatePathReadableContext(ctx, path)
	if err != nil {
		return core.ToolOutput{}, err
	}

	entries, err := os.ReadDir(safePath)
	if err != nil {
		return core.ToolOutput{}, fmt.Errorf("failed to read directory: %w", err)
	}

	var sb strings.Builder
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return core.ToolOutput{}, err
		}
		if e.IsDir() {
			fmt.Fprintf(&sb, "▸ %s/\n", e.Name())
		} else {
			info, err := e.Info()
			if err != nil {
				fmt.Fprintf(&sb, "  %s\n", e.Name())
			} else {
				fmt.Fprintf(&sb, "  %s  %s\n", e.Name(), humanSize(info.Size()))
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}
	result := sb.String()
	if result == "" {
		result = "(empty)"
	}
	return core.ToolOutput{Text: result}, nil
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fG", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fK", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}
