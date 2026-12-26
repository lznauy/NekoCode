// GrepTool — content search via ripgrep. Returns matching lines with line numbers. Supports regex and context lines.
package search

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"

	utilfs "nekocode/internal/fs"
	"nekocode/tools/core"
	"nekocode/tools/toolutil"
	"nekocode/tools/workspace"
)

type rgLookupCache struct {
	pathEnv string
	rgPath  string
	found   bool
}

var cachedRG atomic.Pointer[rgLookupCache]

func resolveGrepBinary() (bin string, useRG bool) {
	pathEnv := os.Getenv("PATH")
	if entry := cachedRG.Load(); entry != nil && entry.pathEnv == pathEnv {
		if entry.found {
			return entry.rgPath, true
		}
		return "grep", false
	}
	if rgPath, err := exec.LookPath("rg"); err == nil {
		cachedRG.Store(&rgLookupCache{pathEnv: pathEnv, rgPath: rgPath, found: true})
		return rgPath, true
	}
	cachedRG.Store(&rgLookupCache{pathEnv: pathEnv, found: false})
	return "grep", false
}

type GrepTool struct {
	toolutil.SafeReadOnlyTool
}

func (t *GrepTool) Name() string { return "grep" }
func (t *GrepTool) Description() string {
	return "Search file contents (rg or grep). Returns matching lines with line numbers. During directory searches rg normally skips hidden and ignored paths; the grep fallback uses recursive text search with its own filtering rules. Use context for surrounding lines, or before/after for separate counts."
}

func (t *GrepTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "pattern", Type: "string", Required: true, Description: "Search pattern (regex)"},
		{Name: "path", Type: "string", Required: false, Description: "File or directory to search. Defaults to the current directory."},
		{Name: "glob", Type: "string", Required: false, Description: "File filter pattern, e.g. *.go, *.py"},
		{Name: "context", Type: "integer", Description: "Non-negative number of lines before and after each match. Default 0. Cannot combine with before/after."},
		{Name: "before", Type: "integer", Description: "Non-negative number of lines before each match. Default 0."},
		{Name: "after", Type: "integer", Description: "Non-negative number of lines after each match. Default 0."},
	}
}

func (t *GrepTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	pattern, err := toolutil.RequireStringArg(args, "pattern")
	if err != nil {
		return core.ToolOutput{}, err
	}

	for _, key := range []string{"path", "glob"} {
		if _, supplied := args[key]; supplied {
			if _, err := toolutil.StringArg(args, key); err != nil {
				return core.ToolOutput{}, err
			}
		}
	}
	contextArgs, err := grepContextArgs(args)
	if err != nil {
		return core.ToolOutput{}, err
	}
	basePath := toolutil.OptStringArg(args, "path", ".")
	safeBasePath, err := toolutil.ValidatePathReadableContext(ctx, basePath)
	if err != nil {
		return core.ToolOutput{}, err
	}

	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}
	info, err := os.Stat(safeBasePath)
	if err != nil {
		return core.ToolOutput{}, fmt.Errorf("grep target: %w", err)
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return core.ToolOutput{}, fmt.Errorf("grep target %s: %w", safeBasePath, utilfs.ErrNotRegular)
	}

	buildArgs := func(useRG bool) []string {
		grepArgs := []string{"-n"}
		if !useRG {
			grepArgs = append(grepArgs, "-E", "-r", "-I")
		} else {
			grepArgs = append(grepArgs, "--no-heading", "--color=never")
		}
		if glob, ok := args["glob"].(string); ok && glob != "" {
			if useRG {
				grepArgs = append(grepArgs, "--glob", glob)
			} else {
				grepArgs = append(grepArgs, "--include="+glob)
			}
		}
		grepArgs = append(grepArgs, contextArgs...)
		grepArgs = append(grepArgs, "--", pattern, safeBasePath)
		return grepArgs
	}

	dir, err := workspace.WorkingDirectory(ctx)
	if err != nil {
		return core.ToolOutput{}, err
	}
	bin, useRG := resolveGrepBinary()
	output, err := toolutil.CaptureCommand(ctx, bin, buildArgs(useRG), dir)
	if useRG && err != nil && errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Stat(bin); os.IsNotExist(statErr) {
			cachedRG.Store(nil)
			bin, useRG = resolveGrepBinary()
			output, err = toolutil.CaptureCommand(ctx, bin, buildArgs(useRG), dir)
		}
	}

	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			if strings.TrimSpace(output.Text) != "" {
				output.Text = "No matches reported. Search diagnostic:\n" + toolutil.StripAnsi(output.Text)
				return output, nil
			}
			return core.ToolOutput{Text: "No matches found"}, nil
		}
		return output, fmt.Errorf("grep failed: %w", err)
	}

	output.Text = toolutil.StripAnsi(output.Text)
	return output, nil
}

func grepContextArgs(args map[string]any) ([]string, error) {
	_, symmetric := args["context"]
	_, before := args["before"]
	_, after := args["after"]
	if _, supplied := args["context_lines"]; supplied {
		return nil, fmt.Errorf("unsupported argument context_lines; use context, before or after")
	}
	if symmetric && (before || after) {
		return nil, fmt.Errorf("use context or before/after separately")
	}
	var flags []string
	for _, field := range []struct{ key, flag string }{{"context", "-C"}, {"before", "-B"}, {"after", "-A"}} {
		if _, supplied := args[field.key]; !supplied {
			continue
		}
		n, err := toolutil.RequireIntArg(args, field.key)
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, fmt.Errorf("%s must be non-negative", field.key)
		}
		flags = append(flags, field.flag, strconv.Itoa(n))
	}
	return flags, nil
}

func (*GrepTool) ComposePositional() []string { return []string{"pattern", "path"} }
