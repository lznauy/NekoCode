# 开发 Go 工具

[English](TOOL_GUIDE.en.md)

实现 `core.Tool` 的 `Name`、`Description`、`Parameters`、`ExecutionMode` 和 `Execute`。在仓库根目录创建 `.tool-demo/main.go`，保存下例，再运行 `go run ./.tool-demo`。预期输出 `HELLO NEKOCODE`。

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

## 注册和执行

直接调用 `Execute` 只验证实现。将 registry 传给 `agent.Config.Tools`，或在创建标准工具箱时通过 `catalog.ToolboxConfig.ExtraTools` 注册。更新设置会保留注册表和宿主工具。`SetMediaModels` 只更新内置媒体工具。`SafeReadOnlyTool` 提供并行执行方式。仅对实际只读的工具设置 `PlanAllowed`。模型 JSON 整数以 `json.Number` 传入，可用 `toolutil.RequireIntArg` 等解析。

文件读写使用工作区路径校验；写入接入预览、审批、写前读和检查点。进程用可取消的执行环境；网络调用传递 context，限制超时和正文大小。代理用 `ResolveTarget` 暴露实际目标。验证无效输入、越界、取消、超时、部分失败，以及正常入口的权限和审计。[宿主装配](RUNTIME_APP_GUIDE.md) · [Hook](HOOK_GUIDE.md)

## 输出、进程与执行记录

在主会话使用 `context_refs(action="history", query="版本号")` 可检索包括压缩前在内的可见对话。query 可省略，按字面匹配，最多 128 字节。每页从新到旧扫描至多 20 条原始消息，空页也要检查 has_more 并用 before 继续。传 `action="history", id="message.17"` 从头读取该条消息，后续把 next_offset 传给 offset。仅返回公开文本，不返回推理、附件或工具正文。原始产物仍通过 list、inspect 和有权限的 read 获取。

用 `ToolOutput.Artifact` 返回已保存在执行者 OutputStore 的结果。`context_refs(action="list")` 列出当前执行者可用的技能和产物引用，`inspect` 校验来源，正文通过获准的 `read` 或 `skill` 获取。`evidence` 是独立的只读权限，`list` 分页扫描原始记录，即使空页也应检查 `has_more`；`inspect` 读取指定调用的摘要。父 Agent 可同时指定 `task_id` 与 `attempt_id`。

受管命令等待超时仍可能运行。按进程 ID 观察 `new_output_bytes`、退出码和就绪信号，再决定继续等待或取消。工具失败时报告实际已发生的副作用。后台执行的提交与结果约定见[执行与交接](AGENT_HARNESS.md)。
