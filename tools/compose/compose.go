// Package compose runs small read-only programs against the current foreground agent.
package compose

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"nekocode/tools/core"
	"nekocode/tools/toolutil"
)

type Tool struct {
	toolutil.SequentialSafeTool
	MaxCalls          int
	AllowRecordReturn bool
	Scripts           map[string]core.ComposeScript
}

func (t *Tool) limit() int {
	if t.MaxCalls > 0 && t.MaxCalls <= core.MaxComposeCalls {
		return t.MaxCalls
	}
	return core.DefaultComposeCalls
}

func (*Tool) Name() string { return "compose" }
func (t *Tool) Description() string {
	return fmt.Sprintf("Use read for one file. For dependent lookups use synchronous JS (no await). tools.readJSON(path) parses JSON. tools.read(path or {path,startLine,endLine}) gives numbered lines. grep/glob take native args. tools.batch([{tool,args}]) returns ordered {output} or {error} rows. tools.capability is role-bound and read-only. %d calls per program.", t.limit())
}
func (t *Tool) Parameters() []core.Parameter {
	code := "Synchronous JS body. Explicitly return a string."
	save := "Save strings over 4 KiB (max 256 KiB) and return a preview."
	if t.AllowRecordReturn {
		code = "Synchronous JS body. Return a string or, when saving, {answer, record}."
		save += " For {answer, record}, set true. Both are strings (4 KiB / 256 KiB)."
	}
	params := []core.Parameter{
		{Name: "code", Type: "string", Required: len(t.Scripts) == 0, Description: code},
		{Name: "save_result", Type: "boolean", Description: save},
	}
	if t.AllowRecordReturn {
		params = append(params,
			core.Parameter{Name: "record_label", Type: "string", Description: "Optional short batch name for a saved record after compaction (96 bytes)."},
			core.Parameter{Name: "record_header", Type: "string", Description: "Tab-separated names. Implies saving. Return tools.tsv(rows) directly or as record."})
	}
	if len(t.Scripts) > 0 {
		names := slices.Sorted(maps.Keys(t.Scripts))
		var desc strings.Builder
		desc.WriteString("Use instead of code when the task matches. ")
		for _, name := range names {
			script := t.Scripts[name]
			fmt.Fprintf(&desc, "%s: %s ", name, script.Description)
			if script.RequiresText != "" {
				fmt.Fprintf(&desc, "Latest request must contain %q verbatim. ", script.RequiresText)
			}
			if script.InputPattern != "" {
				fmt.Fprintf(&desc, "Required input must fully match %q. ", script.InputPattern)
			}
		}
		params = append(params, core.Parameter{Name: "script", Type: "string", Enum: names, Description: strings.TrimSpace(desc.String())}, core.Parameter{Name: "input", Type: "string", Description: "Optional string passed to the named script as input."})
	}
	return params
}

// Only inline code has no input binding. Named scripts default to an empty string.
func (t *Tool) program(args map[string]any, bridge *core.ComposeBridge) (string, *string, error) {
	raw, named := args["script"]
	if !named {
		code, ok := args["code"].(string)
		if _, supplied := args["input"]; supplied || !ok && len(t.Scripts) > 0 {
			return "", nil, errors.New("provide code or a named script with optional input")
		}
		return code, nil, nil
	}
	name, _ := raw.(string)
	script, found := t.Scripts[name]
	if !found {
		return "", nil, errors.New("unknown compose script for this role")
	}
	if _, present := args["code"]; present {
		return "", nil, errors.New("choose either script or code")
	}
	input, valid := args["input"].(string)
	if _, present := args["input"]; present && (!valid || len(input) > 8192) {
		return "", nil, errors.New("script input must be a string up to 8192 bytes")
	}
	if err := script.CheckInput(input, valid, bridge.RequestContains); err != nil {
		return "", nil, err
	}
	return script.Code, &input, nil
}

func (t *Tool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	bridge := core.InvocationFromContext(ctx).Compose
	if bridge == nil || bridge.Dispatch == nil {
		return core.ToolOutput{}, errors.New("compose requires a foreground agent")
	}
	options, err := t.recordOptions(ctx, args)
	if err != nil {
		return core.ToolOutput{}, err
	}
	src, input, err := t.program(args, bridge)
	if err != nil {
		return core.ToolOutput{}, err
	}
	return runProgram(ctx, bridge, t.limit(), src, input, options)
}
