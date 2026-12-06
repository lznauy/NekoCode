package tree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/toolutil"
)

type TreeTool struct {
	toolutil.SafeReadOnlyTool
}

func (t *TreeTool) Name() string { return "tree" }
func (t *TreeTool) Description() string {
	return "Show directory tree. depth (default 3, max 6), limit (default 400). Ignores hidden files."
}

func (t *TreeTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "path", Type: "string", Required: true, Description: "Directory to show, relative to the workspace root or absolute."},
		{Name: "depth", Type: "integer", Required: false, Description: "Levels deep (default 3, max 6)"},
		{Name: "limit", Type: "integer", Required: false, Description: "Max entries to show (default 400, max 800)"},
	}
}

func (t *TreeTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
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

	depth, err := toolutil.ClampIntArg(args, "depth", 3, 1, 6)
	if err != nil {
		return core.ToolOutput{}, err
	}
	limit, err := toolutil.ClampIntArg(args, "limit", 400, 1, 800)
	if err != nil {
		return core.ToolOutput{}, err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s/\n", filepath.Base(safePath))

	count, truncated, err := walkTree(ctx, safePath, "", depth, limit, &b)
	if cancelErr := ctx.Err(); cancelErr != nil {
		return core.ToolOutput{}, cancelErr
	}
	if err != nil {
		return core.ToolOutput{Text: b.String() + "\n[Tree incomplete: a directory could not be read.]"}, err
	}
	if count == 0 {
		b.WriteString("(no visible entries; use list to include dotfiles)")
	}
	if truncated {
		fmt.Fprintf(&b, "\n... [more visible entries omitted at limit %d; narrow path or increase limit]", limit)
	}
	return core.ToolOutput{Text: b.String()}, nil
}

func walkTree(ctx context.Context, dir, prefix string, depth, limit int, b *strings.Builder) (int, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	if depth <= 0 {
		return 0, false, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, false, fmt.Errorf("read dir %s: %w", dir, err)
	}

	// ReadDir returns entries in filename order.
	visible := entries[:0]
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return 0, false, err
		}
		if !strings.HasPrefix(e.Name(), ".") {
			visible = append(visible, e)
		}
	}

	count := 0
	for i, entry := range visible {
		if err := ctx.Err(); err != nil {
			return count, false, err
		}
		if count >= limit {
			return count, true, nil
		}
		conn, next := "├── ", prefix+"│   "
		if i == len(visible)-1 {
			conn, next = "└── ", prefix+"    "
		}

		if entry.IsDir() {
			fmt.Fprintf(b, "%s%s%s/\n", prefix, conn, entry.Name())
			n, truncated, err := walkTree(ctx, filepath.Join(dir, entry.Name()), next, depth-1, limit-count-1, b)
			count += n
			if err != nil || truncated {
				return count + 1, truncated, err
			}
		} else {
			fmt.Fprintf(b, "%s%s%s\n", prefix, conn, entry.Name())
		}
		count++
	}
	return count, false, nil
}
