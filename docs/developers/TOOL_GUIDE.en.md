# Implementing a Go tool

[简体中文](TOOL_GUIDE.md)

Implement `Name`, `Description`, `Parameters`, `ExecutionMode` and `Execute` on `core.Tool`. Save the example as `.tool-demo/main.go` under the repository root and run `go run ./.tool-demo`. Expected output is `HELLO NEKOCODE`.

```go
package main

import (
    "context"
    "fmt"
    "strings"
    "unicode/utf8"

    tools "nekocode/tools"
    "nekocode/tools/core"
    "nekocode/tools/toolutil"
)

type UppercaseTool struct {
    toolutil.SafeReadOnlyTool
}

var _ core.Tool = (*UppercaseTool)(nil)

func (*UppercaseTool) Name() string { return "uppercase_text" }

func (*UppercaseTool) Description() string {
    return "Convert at most 128 characters of text to uppercase."
}

func (*UppercaseTool) Parameters() []core.Parameter {
    return []core.Parameter{{
        Name: "text", Type: "string", Required: true,
        Description: "Non-empty text, at most 128 Unicode characters",
    }}
}

func (*UppercaseTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
    if err := ctx.Err(); err != nil {
        return core.ToolOutput{}, err
    }
    text, err := toolutil.RequireStringArg(args, "text")
    if err != nil {
        return core.ToolOutput{}, err
    }
    if utf8.RuneCountInString(text) > 128 {
        return core.ToolOutput{}, fmt.Errorf("text exceeds 128 characters")
    }
    return core.ToolOutput{Text: strings.ToUpper(text)}, nil
}

func main() {
    registry := tools.New()
    registry.RegisterWithOptions(&UppercaseTool{}, tools.RegistrationOptions{
        PlanAllowed: true,
    })
    entry, err := registry.Lookup("uppercase_text")
    if err != nil {
        panic(err)
    }
    output, err := entry.Tool.Execute(context.Background(), map[string]any{
        "text": "Hello NekoCode",
    })
    if err != nil {
        panic(err)
    }
    fmt.Println(output.Render())
}
```

## Registration and execution

Direct `Execute` calls test the implementation. Pass the registry to `agent.Config.Tools`, or supply it in `catalog.ToolboxConfig.ExtraTools` when creating the standard toolbox. Settings updates retain the registry and its host tools. `SetMediaModels` updates only built-in media handlers. `SafeReadOnlyTool` supplies parallel execution behavior. Set `PlanAllowed` only for genuinely read-only tools. Model JSON integers arrive as `json.Number` and can be parsed with helpers such as `toolutil.RequireIntArg`.

Use workspace-aware path validation for file access. Connect writes to preview, approval, prior-read and checkpoint handling. Use cancellable processes. Propagate context and cap deadlines and body sizes for network calls. Proxies expose their real target with `ResolveTarget`. Test invalid input, scope violations, cancellation, timeouts, partial failure, permissions and audit through the normal entry point. [Host assembly](RUNTIME_APP_GUIDE.en.md) · [Hooks](HOOK_GUIDE.en.md)

## Output, processes and execution records

In a main session, `context_refs(action="history", query="release")` searches visible dialogue including pre-compaction messages. The optional literal query accepts up to 128 bytes. Each page scans up to 20 raw messages in reverse order. Follow before while has_more is true, even for empty pages. Read a message from the start with `action="history", id="message.17"`, then pass next_offset as offset. Results exclude reasoning, attachments and tool bodies. Use list, inspect and authorized read for saved artifacts.

Return `ToolOutput.Artifact` for results in the executor’s OutputStore. `context_refs(action="list")` lists skill and artifact references for that executor. `inspect` checks provenance. Read the body through an authorized `read` or `skill` call. `evidence` has separate read-only permission. Its `list` pages through raw records, so check `has_more` even for an empty page. `inspect` returns the recorded call summary. Parents may specify both `task_id` and `attempt_id`.

A managed command can remain active after a wait times out. Inspect `new_output_bytes`, exit status and readiness by process ID before waiting again or cancelling. Report side effects that occurred before a failure. [Background execution and handoff](AGENT_HARNESS.en.md)
