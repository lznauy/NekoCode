# 基于 NekoCode Runtime 开发上层应用

> **主要读者：** 使用方应用开发者。基于 NekoCode Runtime 接入自有应用、UI 或渠道；项目开发者也可参考。

本文说明如何组装 AI 应用、接入 UI 或消息渠道。内容以
`runtime.ProtocolVersion == "2.0"` 为准。

先记住三个边界：

1. `runtime.Runtime` 是上层交互的唯一实例入口。
2. AI 应用只必须实现 `runtime.Runner`，通过 `runtime.ServiceGroups` 按领域显式装配可选能力。
3. UI 只依赖 `nekocode/runtime`，不依赖 `bot` 或 `runtime/internal`。

模块职责、状态所有权及事件契约见 [架构协作约定](../maintainers/ARCHITECTURE_BOUNDARIES.md)。

## 1. 先选择入口

| 目标 | 入口 | 需要编写 |
| --- | --- | --- |
| 使用完整 NekoCode | `standard.New()` | UI 或启动代码 |
| 使用完整 Bot，但不启用默认录制和 Connector | `standard.FromBot(bot)` | 启动代码 |
| 自定义提示词和工具 | `runtime.New(runner, runner.ServiceGroups())` | Agent 组装 |
| 接入其他推理引擎 | `runtime.New(runner, serviceGroups)` | `Runner.Run` 和 ServiceGroups |
| 新增进程内 UI | 接收同一个 `*runtime.Runtime` | 事件投影 |
| 新增远程 UI | `httpapi.New(manager)` | HTTP/SSE 客户端 |
| 对接其他 A2A Agent | daemon `-a2a` | [A2A 客户端](A2A.md) |
| 通过子进程接入 | `nekocode-tui --headless` | [NDJSON 客户端](../../headless/README.md) |
| 新增消息渠道 | `Runtime.RegisterConnector` | `Connector` |

不需要完整 NekoCode 能力时，不要先创建 `bot.Bot` 再关闭功能。应从模型、提示词和
工具白名单开始组装独立应用。

`runtime.New(runner, services)` 是唯一构造入口，直接接收 `ServiceGroups`。从旧版迁移时，将扁平回调移入对应的领域组，`NewWithServices` 调用改为 `New`，AgentRunner 的 `Services()` 调用改为 `ServiceGroups()`。

## 2. 分层

```text
TUI / Headless / HTTP / Connector / 自定义 UI
                    |
          runtime.Runtime + Event
                    |
            Runner + 可选能力
                    |
       Agent / Provider / Tools / Policy
```

各层职责：

- **底座**：模型调用、上下文、工具、Policy 和 Agent 循环。
- **应用**：选择提示词、工具和能力，实现 `Runner`。
- **Runtime**：管理 run、事件、审批、问题、状态、录制和 Connector。
- **交互层**：把 Runtime 事件投影为终端、网页或渠道消息。

`bot.Bot` 是完整 NekoCode 产品的领域对象，不是 UI 协议。它与 Runtime 的适配只在
`runtime/standard` 中完成。

## 3. 最小应用

`Runner` 是唯一必选协议：

```go
type Runner interface {
    Run(
        ctx context.Context,
        input string,
        host runtime.RunHost,
    ) (string, error)
}
```

最小可运行程序：

```go
package main

import (
    "context"
    "fmt"
    "log"

    controlruntime "nekocode/runtime"
)

func main() {
    ctx := context.Background()
    runner := controlruntime.RunnerFunc(
        func(ctx context.Context, input string, host controlruntime.RunHost) (string, error) {
            output := "echo: " + input
            host.Text(output)
            return output, nil
        },
    )

    rt := controlruntime.New(runner, controlruntime.ServiceGroups{})
    defer func() {
        if err := rt.Close(); err != nil {
            log.Printf("close runtime: %v", err)
        }
    }()

    // 必须先订阅，再启动 run，避免漏掉起始事件。
    events, err := rt.Events(ctx, controlruntime.EventFilter{})
    if err != nil {
        log.Fatal(err)
    }
    runID, err := rt.StartRun(ctx, controlruntime.Input{
        Source: controlruntime.SourceRef{Kind: "cli"},
        Text:   "hello",
    })
    if err != nil {
        log.Fatal(err)
    }

    for event := range events {
        if event.RunID != runID {
            continue
        }
        switch event.Type {
        case controlruntime.EventAssistantDelta:
            fmt.Print(event.Payload.(controlruntime.DeltaPayload).Delta)
        case controlruntime.EventRunDone:
            fmt.Println()
            return
        case controlruntime.EventRunFailed, controlruntime.EventRunCancelled:
            result, _ := event.Payload.(controlruntime.RunResult)
            log.Printf("run stopped: %s", result.Error)
            return
        }
    }
}
```

`StartRun` 是异步入口，只返回 `RunID`。最终结果从终态事件或
`LookupRun(runID)` 获取。

`Input` 的字段很少：

- `Text`：执行内容；空白输入返回 `ErrorInvalidInput`。
- `Source.Kind`：入口类型，例如 `tui`、`headless`、`http`、`feishu`。
- `EnsureSessionIdentity`：宿主需要在运行开始前获得会话 ID 时设为 `true`。
- `ScheduleGoalContinuations`：宿主能接收后续运行时设为 `true`，允许 Runtime 为尚未完成的 Goal 发起下一轮。两个选项默认关闭，由宿主提交输入时选择。
- `Source.ID`：具体连接或会话标识，可空。
- `Sender`：展示和审计用的用户身份，可空。

## 4. 组装 NekoCode Agent

从实现一个工具到注册和验证的完整示例见 [自定义工具开发指南](TOOL_GUIDE.md)。

自定义 Agent 时，先建立工具白名单，再创建 Runtime：

```go
registry := tools.New(
    web.NewWebSearchTool(),
    web.NewWebFetchTool(),
)

model := provider.New(provider.Config{
    APIKey:  os.Getenv("NEKOCODE_API_KEY"),
    BaseURL: os.Getenv("NEKOCODE_BASE_URL"),
    Model:   "gpt-4o-mini",
    Protocol: "openai",
})

conversation := contextmgr.New(contextmgr.Config{
    SystemPrompt:  "You are a concise web research assistant.",
    ContextWindow: 128_000,
})

assistant := agent.New(context.Background(), agent.Config{
    Context: conversation,
    Model:   model,
    Tools:   registry,
})

runner := agentrunner.New(assistant)
rt := runtime.New(runner, runner.ServiceGroups())
```

`agentrunner` 已处理流式文本、推理、工具和子 Agent 事件、取消、指标和关闭。
只有接入非 NekoCode 推理引擎时，才直接实现 `Runner`。

完整示例见
[`examples/web-assistant/main.go`](../../examples/web-assistant/main.go)。该示例没有创建
Extension，也没有注册 Skill、角色包、MCP 或编码工具，因此这些能力不会进入应用。

Policy 也是可选组合：

```go
governance := policy.New()
builtin.Register(governance)

assistant := agent.New(context.Background(), agent.Config{
    Context: conversation,
    Model:   model,
    Tools:   registry,
    Policy:  governance,
})
```

工具权限在 Registry 构造阶段限制；Policy 负责运行期审计、Hook 和确定性阻断。
不要用 Policy 模拟工具白名单。

## 5. Runner 如何输出

一次 `Run` 独占一个 `RunHost`：

```go
type RunHost interface {
    Text(delta string)
    Reason(delta string)
    Step(protocol.StepEvent)
    Phase(string)
    Todos([]TodoItem)
    Confirm(ConfirmRequest) ConfirmReply
    Ask(QuestionRequest) QuestionReply
}
```

常用规则：

- `Text` 和 `Reason` 接收增量，不是完整历史。
- `StepEvent` 使用稳定的 `CallID` 配对工具的 start、preview、blocked、execute 动作。
- 工具动作通过 `ToolInput` 提供结构化 JSON 参数；`ToolArgs` 是展示文本，不应作为机器输入解析。
- `StepActionChat` 上报完整文本，投影为 `assistant_message`；`Text` 仍用于增量预览。
- `StepActionRunSummary` 通过 `Summary` 上报真实步数和终止原因，投影为 `run_summary`。
- 子 Agent 动作使用 `SubAgentID` 关联，不把身份编码进字符串；`StepActionSubAgentText`、`StepActionSubAgentReason`、`StepActionSubAgentMessage` 分别上报文本增量、思考增量和非空完整文本，投影为 `subagent_output`。
- `Confirm`、`Ask` 会阻塞 Runner，直到 UI 回复、run 取消或 Runtime 关闭。
- `Run` 返回后不得保存或继续调用 `RunHost`。

交互请求不需要 Runner 管理 ID 或等待队列：

```go
reply := host.Confirm(runtime.ConfirmRequest{
    ToolName: "shell",
    Args:     map[string]any{"command": "go test ./..."},
    Kind:     runtime.ConfirmKindPermission,
})
if !reply.Allowed {
    return "", errors.New("operation rejected")
}
```

Runtime 会串行处理同一个 run 的 `Confirm` 和 `Ask`，UI 同时只需展示一个请求。

## 6. 可选能力

`runtime.New(runner, runtime.ServiceGroups{})` 只启用核心执行。应用需要命令、Steering、指标、模型、上下文、
Extension、配置或 Session 时，在组合根通过一个显式 `runtime.ServiceGroups` 值装配：

```go
services := runtime.ServiceGroups{
    Commands: runtime.CommandsServices{
        Steer: assistant.Steer,
    },
    Models: runtime.ModelsServices{
        CurrentModel: assistant.CurrentModel,
    },
    Lifecycle: runtime.LifecycleServices{
        Metrics: assistant.Metrics,
        Close:   assistant.Close,
    },
}
rt := runtime.New(assistant, services)
```

Runtime 根据非 nil 函数字段生成 `Capabilities()`。能力不会通过小接口和类型断言
自动发现，因此组合关系在初始化代码中是完整、可检查的。UI 仍只通过 Runtime 查询：

```go
caps := rt.Capabilities()
if caps.Models {
    model := rt.CurrentModel()
    _ = model
}
if caps.Context {
    _ = rt.ContextSnapshot()
}
if caps.Memory {
    _ = rt.MemoryView(runtime.MemoryScopeProject)
}
```

Runtime 的可选只读方法：

| 能力 | 查询方法 |
| --- | --- |
| Models | `CurrentModel` |
| ModelCatalog | `ModelOptions` |
| ToolCatalog | `ToolNames` |
| Checkpoints | `Checkpoints`（返回结构化恢复点及查询错误） |
| Context | `ContextSnapshot` |
| Memory | `MemoryView` |
| Extension | `SkillManagementView` |
| Configuration | `ConfigView` |
| Sessions | `ListSessions` |
| SessionMessages | `SessionMessages` |
| SessionHistory | `SessionMessagesPage` |
| Metrics | `Metrics` |
| CommandMenu | `CommandMenu`（`/` 查询根命令，完整命令查询下一级候选） |

先用 `Capabilities()` 决定页面和控件是否存在。能力不存在或 Runtime 已关闭时，
多数只读方法返回对应零值；`Checkpoints()` 返回 `unsupported` 或 `closed` 协议错误。

`Models` 仅表示当前模型查询，模型列表和切换分别检查 `ModelCatalog`、`ModelSelection`。
`Sessions` 表示会话列表查询，创建、恢复、删除分别检查 `SessionCreate`、`SessionResume`、
`SessionDelete`。权限修改检查 `PermissionControl`，检查点查询和回滚分别检查
`Checkpoints`、`Rewind`。不要从只读能力推断写操作可用。

只读宿主可以单独提供 `ContextSnapshot` 或 `ConfigView`。后台任务首次提交时会启动调度器。提供后台状态存储的宿主也会在收到唤醒信号后检查可恢复的任务。

宿主可通过 `Modes.Current` 和 `Modes.Options` 展示模式。启用模式切换需要同时提供 `Current`、`Set` 和 `Resolve`，由 `Resolve` 为每轮执行生成模式快照。单次 Plan 运行可只提供 `Resolve`。Super Agent 还依赖 `Current` 确认当前会话选中了该模式，以便在后台任务结束后接手复核。

写能力同样通过 `ServiceGroups` 中的函数显式提供：

```go
services := runtime.ServiceGroups{
    Models: runtime.ModelsServices{
        SwitchModel: assistant.SwitchModel,
    },
    Config: runtime.ConfigServices{
        ConfigView:          assistant.ConfigView,
        ResolveModelProfile: assistant.ResolveModelProfile,
        ApplyConfig:         assistant.ApplyConfig,
    },
    Sessions: runtime.SessionsServices{
        ResumeSession: assistant.ResumeSession,
        NewSession:    assistant.NewSession,
        DeleteSession: assistant.DeleteSession,
    },
}
```

UI 仍调用 `Runtime.SwitchModel`、`ApplyConfig`、`NewSession` 等方法。Runtime 会统一
检查 `closed`、`busy` 和能力是否存在；不要缓存 Runner 后绕过 Runtime 修改状态。

命令能力的结果只有三种：

- `CommandIgnored`：不是命令，继续执行 Runner。
- `CommandHandled`：命令已完成，本次 run 结束。
- `CommandContinue`：命令修改状态后，用 `AgentInput` 继续执行 Runner。

Runner 本身只需要保留核心协议的编译期断言：

```go
var _ runtime.Runner = (*assistant)(nil)
```

## 7. Runtime 对外能力

上层只保留一个 `*runtime.Runtime`，按场景使用以下方法：

| 场景 | 方法 |
| --- | --- |
| 核心交互 | `StartRun`、`CancelRun`、`Events` |
| 审批和问题 | `DecideApproval`、`AnswerQuestion` |
| 可选中途输入 | `SteerRun` |
| 生命周期监控 | `Status`、`Capabilities` |
| Run 快照 | `CurrentRun`、`LookupRun`、`Runs` |
| 可选业务视图 | 第 6 节的直接查询方法 |
| Connector | `RegisterConnector`、`Connect`、`Disconnect`、`ConnectView` |
| 事件恢复 | `ReplayEvents`、`EnableDefaultEventRecording` |
| 关闭 | `Close` |

`runtime.Interaction` 只包含所有交互端都需要的五项能力：

```go
type Interaction interface {
    StartRun(context.Context, Input) (RunID, error)
    CancelRun(context.Context, RunID) error
    DecideApproval(context.Context, string, ApprovalDecision) error
    AnswerQuestion(context.Context, string, QuestionReply) error
    Events(context.Context, EventFilter) (<-chan Event, error)
}
```

它刻意不包含管理页面、读模型、Connector 和关闭方法。装配层持有 Runtime 并负责
关闭；UI 根据自己的页面定义窄接口，不需要再包装一层 facade。

## 8. 接入一套新 UI

通用 UI 的最小消费接口可以是：

```go
type Runtime interface {
    runtime.Interaction
    Status() runtime.RuntimeStatus
    Capabilities() runtime.CapabilityManifest
    CurrentRun() (runtime.RunSnapshot, bool)
}
```

有 Session 或模型页面时，再把实际使用的方法加入该 UI 的接口。测试中使用 fake，
生产环境传入同一个 `*runtime.Runtime`。

UI 的基本流程：

1. 启动时订阅 `Events`。
2. 用 `StartRun` 提交输入，并记录返回的 `RunID`。
3. 只把目标 `RunID` 的事件投影到当前对话。
4. 渲染增量、工具、状态和终态。
5. 回复 approval 和 question。
6. 提供 `CancelRun`。
7. 断线恢复时先读 `RunSnapshot`，需要历史加实时流时再用 `ReplayEvents`。

通用 UI 必须处理三个终态：

- `EventRunDone`
- `EventRunFailed`
- `EventRunCancelled`

`RunResult.Output` 是最终快照。如果 UI 已渲染 `assistant_delta`，终态只结束
streaming 并校准内容，不要再次追加完整输出，否则会显示两遍。

## 9. 事件和状态

事件公共字段：

```go
type Event struct {
    Version  string
    ID       string
    Sequence uint64
    RunID    RunID
    Type     EventType
    Source   SourceRef
    Time     time.Time
    Payload  any
}
```

事件分组如下：

| 分组 | EventType | Payload |
| --- | --- | --- |
| 输入与输出 | `input_accepted`、`system_message`、`assistant_delta`、`assistant_reset`、`assistant_message`、`reasoning_delta` | `MessagePayload` / `DeltaPayload` / 无 |
| 执行过程 | `phase_changed`、`todos_updated` | `PhasePayload` / `[]TodoItem` |
| 工具与子 Agent | `tool_started`、`tool_blocked`、`tool_preview`、`tool_completed`、`subagent_started`、`subagent_updated`、`subagent_ended`、`subagent_output` | `ToolPayload` / `SubAgentPayload` / `SubAgentOutput` |
| 人机交互 | `approval_requested`、`approval_resolved`、`question_requested`、`question_resolved` | `ApprovalView` / `QuestionView` |
| 生命周期 | `run_started`、`run_summary`、`run_done`、`run_failed`、`run_aborted` | 无 / `RunSummary` / `RunResult` |
| 其他状态 | `session_changed`、`connector_status`、`metrics_updated` | `SessionPayload` / `ConnectorStatusPayload` / `MetricsSnapshot` |

Go 符号 `EventRunCancelled` 的 wire value 是 `run_aborted`；
`RunCancelled` 的 wire value 是 `aborted`。

订阅方式：

```go
live, err := rt.Events(ctx, runtime.EventFilter{RunID: runID})

events, err := rt.ReplayEvents(ctx, runtime.EventFilter{
    RunID: runID,
    After: lastSequence,
})
```

- `Events`：只接收订阅后的实时事件。
- `ReplayEvents`：先回放保留事件，再继续接收实时事件。
- `EventFilter`：支持 `RunID`、`SubAgentID`、`After`、`Types`、`Sources` 和 `Reliable`。
- 默认订阅在积压时可能丢弃部分事件。传输层可设置 `Reliable: true`：积压超限直接关闭订阅，调用方必须把异常关闭视为流失败，并取消对应运行或重建连接；这不提供持久化或自动重传保证。

`tool_completed` 的 `ToolPayload.Evidence` 为可选执行器交付快照，schema=1，保留实际物理调用 UUID 及 run/task/attempt 身份。codec 和 recording 回放保留该字段，未生成执行证据的事件使用零值。快照发生在 Context 接纳前，不含后续 visible_hash/admission，也不证明 transcript 已保存；事件消费者不得据此重试工具或覆盖权威历史。

运行日志 events.jsonl 的每条记录必须使用协议版本 2.0 和正整数 sequence。读取不支持的版本或缺少序号的记录会报告文件和行号。后台调度状态要求版本 2，并使用执行尝试的结果记录。结构化交接报告必须声明 outcome。未完成的交接同时提供 next_action 和 unfinished。

执行历史保存失败通过结构化错误传入终态 `RunResult.evidence_incomplete`，并保留在 `RunSnapshot` 和 recording 回放中。取消和关闭也等待 runner 的保存收尾后派生该标记；普通执行错误不会仅因文字相似而获得标记。它不表示工具未执行，不允许自动重放。录制自身的编码、写入、绑定和终态关闭失败也补充该字段；已有 run_done 和输出保留。最后一帧本身失败时仅能保证实时终态报告，磁盘旧记录可能缺少该标记。

事件是实时投影，不是可靠消息队列。重连时以 `RunSnapshot` 为恢复基线，以
`Sequence` 为增量游标。消费循环应快速投递到 UI 队列，避免被长操作阻塞。

Runtime 状态只有三种：

| `RuntimeState` | 含义 |
| --- | --- |
| `ready` | 可以接受 run |
| `busy` | 正在运行、等待交互或修改可选能力 |
| `closed` | 已关闭 |

单个 Runtime 同时只允许一个 active run。具体 run 状态为 `running`、
`waiting_approval`、`waiting_question`、`done`、`failed`、`aborted`。
生命周期读 `Status()`，业务指标读 `Metrics()`，二者不要混用。

## 10. Approval、Question 和错误

UI 从请求事件中取得 Runtime 生成的 ID：

```go
case runtime.EventApprovalRequested:
    view := event.Payload.(runtime.ApprovalView)
    err := rt.DecideApproval(ctx, view.ID, runtime.ApprovalDecision{
        Allowed: true,
    })

case runtime.EventQuestionRequested:
    view := event.Payload.(runtime.QuestionView)
    err := rt.AnswerQuestion(ctx, view.ID, runtime.QuestionReply{
        Answers: [][]string{{"concise"}},
    })
```

关闭问题弹窗时传 `QuestionReply{Rejected: true}`。原始工具参数位于
`ApprovalView.Args`；动态 Shell 结构、能力、授权范围、工作区和可写目录
位于强类型 `ApprovalView.Approval`。`Allowed: true` 原子覆盖该事件中
已展示的全部内容。

控制方法使用稳定的 `ProtocolError.Code`：

| Code | 含义 |
| --- | --- |
| `invalid_input` | 输入无效 |
| `closed` | Runtime 已关闭 |
| `busy` | 当前有 run 或状态修改 |
| `not_found` | 没有 active run |
| `conflict` | RunID 或当前状态不匹配 |
| `unsupported` | Runner 未实现该能力 |

```go
var protocolErr *runtime.ProtocolError
if errors.As(err, &protocolErr) && protocolErr.Code == runtime.ErrorBusy {
    // 聚焦现有 active run。
}
```

不要匹配错误字符串。

## 11. 标准应用、HTTP 和 Connector

完整 NekoCode：

```go
rt, err := standard.New()
if err != nil {
    return err
}
defer func() {
    if err := rt.Close(); err != nil {
        log.Printf("close runtime: %v", err)
    }
}()
```

`standard.New()` 会组装完整 Bot、默认事件录制，以及 Telegram、Feishu、QQBot
Connector。轻量应用使用 `runtime.New(customRunner, services)`。

HTTP/SSE：

```go
handler := httpapi.New(rt).Handler()
handler = httpapi.WithBearerAuth(handler, token)
server := &http.Server{Addr: "127.0.0.1:8765", Handler: handler}
```

非本机监听必须启用认证。Endpoint 和 cursor 规则见
[`RUNTIME_HTTP_API.md`](RUNTIME_HTTP_API.md)。

Connector 只依赖窄化的 `ConnectorRuntime`。实现：

```go
type Connector interface {
    Name() string
    Start(context.Context) error
    Stop() error
    HandleCommand(context.Context, []string) (string, error)
}
```

注册：

```go
rt.RegisterConnector("my-channel", func(host runtime.ConnectorRuntime) runtime.Connector {
    return mychannel.New(host)
})
```

Connector 负责外部消息和 Runtime `Input`/`Event` 的双向映射；共享的生命周期、
配对和事件转发组件位于 `interaction/connect`。

## 12. 录制、装饰和生命周期

事件录制必须显式处理错误：

```go
if err := rt.EnableDefaultEventRecording(); err != nil {
    return errors.Join(err, rt.Close())
}
```

自定义目录使用 `EnableEventRecording(path)`。空路径是错误，不要忽略。启用时会先
恢复已有事件、run snapshot 和 sequence，再追加新事件。

录制通过单一同步 sink 在事件进入历史和消费者前执行，取消/关闭也走相同终态入口。`Close` 返回的录制错误带有 `protocol.EvidenceIncomplete` 可识别的标记并保留原始 cause；应显式处理关闭错误。每 run 的失败在 EndRun 清理，不会标记后续健康运行；全局 Close 仍报告此前首个录制失败。这是过程内错误表达，不提供崩溃后的 fsync 保证或自动重传。

装饰 Runner 时只需转发核心 `Run`：

```go
type limitedAssistant struct {
    *assistant
    maxInput int
}

func (a *limitedAssistant) Run(
    ctx context.Context,
    input string,
    host runtime.RunHost,
) (string, error) {
    if len(input) > a.maxInput {
        return "", fmt.Errorf("input exceeds %d bytes", a.maxInput)
    }
    return a.assistant.Run(ctx, input, host)
}
```

可选能力保存在组合根的 `ServiceGroups` 中，不受 wrapper 方法集影响；需要改变能力时，
显式替换对应函数字段。

生命周期约束：

- 一个应用共享一个 Runtime，不为每套 UI 或 Connector 重建实例。
- `StartRun` 的 context 控制 run；订阅 context 只控制订阅。
- HTTP 请求结束后仍需继续运行时，显式使用 `context.WithoutCancel`。
- Runner 应响应 context 取消并尽快停止。
- active run 期间，模型、配置、Extension 和 Session 修改会返回 `ErrorBusy`。
- `RunHost` 在 Runner 返回、取消或关闭后失效。
- 应用所有者调用一次 `Close()` 并处理错误；Runner 或事件回调不得同步调用它。

## 13. 验收清单

新 AI 应用：

- [ ] 只注册允许的工具。
- [ ] NekoCode Agent 使用 `agentrunner.New`。
- [ ] 按需启用 Policy 和可选能力。
- [ ] 用 `Capabilities()` 断言实际暴露面。
- [ ] 处理录制和关闭错误。

新 UI：

- [ ] 定义自己的窄 Runtime 接口。
- [ ] 先订阅，再启动 run。
- [ ] 按 `RunID` 分发，覆盖三个终态。
- [ ] 支持 approval、question 和取消。
- [ ] 根据 `Capabilities()` 组合可选页面。
- [ ] 重连时使用 snapshot 和 sequence 恢复。

关键测试：

- Runner 响应 context 取消，正确返回 output/error。
- 工具事件有稳定 `CallID`。
- approval/question 拒绝路径不会阻塞。
- UI 不重复追加 `RunResult.Output`。
- 受限应用的 Registry 和 CapabilityManifest 不会意外扩大。

## 14. 参考实现

- 受限应用：[`examples/web-assistant/main.go`](../../examples/web-assistant/main.go)
- 标准组装：[`runtime/standard/standard.go`](../../runtime/standard/standard.go)
- 核心协议：[`runtime/api/runner.go`](../../runtime/api/runner.go)
- 可选能力：[`runtime/api/services.go`](../../runtime/api/services.go)
- 公开事件和 DTO：[`runtime/protocol.go`](../../runtime/protocol.go)
- 交互层设置视图见 [`runtime/api/config.go`](../../runtime/api/config.go)。
- Agent 适配：[`runtime/agentrunner/agentrunner.go`](../../runtime/agentrunner/agentrunner.go)
- TUI：[`interaction/tui/model.go`](../../interaction/tui/model.go)
- 独立桌面客户端：以子进程方式使用 [Headless 接入协议](../../headless/README.md)。
- HTTP：[`runtime/httpapi/httpapi.go`](../../runtime/httpapi/httpapi.go)
- Connector：[`interaction/connect/connect.go`](../../interaction/connect/connect.go)


## 15. 子任务观测（进程内接口）

`Runtime` 实现独立的 `SubagentReader` 能力，交互适配器无需读取磁盘：

```go
page, err := rt.Subagents(runtime.SubagentFilter{
    SessionID: parentSessionID, // 为空时使用当前会话
    Query: "认证",             // 匹配编号、profile 和任务摘要
    Offset: 0, Limit: 100,
})
attempts, err := rt.SubagentAttempts(parentSessionID, subagentID, 0, 100) // 可选能力
history, err := rt.SubagentHistory(parentSessionID, subagentID, 0, 100)
stream, err := rt.Events(ctx, runtime.EventFilter{
    SubAgentID: subagentID, Reliable: true,
})
```

列表按创建时间和 ID 稳定排序，支持状态筛选；状态包括 `queued`、`running`、`waiting_approval`、`waiting_question`、`completed`、`partial`、`failed`、`interrupted`。损坏记录为 `unavailable`。`Recorded` 表示是否已有可读取的子会话快照；排队、验证失败等 live-only 任务可能只有生命周期记录。`not_started` 表示再次调用未进入执行阶段，有已保存记录时保留原记录的状态。

排队通过 `subagent_started` 的 `Status: queued` 事件预登记，实际进入执行后再发送 `Status: running` 的同编号 start 事件。queued 没有 attempt 身份，正式执行事件携带 `attempt_id` 和递增 `attempt_seq`；适配器应把 queued 占位绑定到正式 attempt，不把两次通知算作两个任务或两次执行。不同 attempt 按序号区分，同 attempt 的持久终态不能被迟到的非终态事件降级；排队期间没有执行颜色槽。子任务使用独立执行池，默认最多 8 个 worker，可通过 `config.json` 的 `max_concurrent_subagents` 配置，不占普通并行工具的 16 worker 执行池。直接构建 agent 时使用 `agent.Config.MaxConcurrentSubagents`。队列按批次存在于内存，取消时终止未执行任务，重启后不会自动恢复等待队列。

`subagent_updated` 提供子任务自己的 phase，不覆盖主 agent 的 phase。子任务正常退出即发布带状态的结束事件并释放槽位，批次清理只处理未退出的保留槽位。审批与问题通过 `SubAgentID` 关联；解决一个请求不会清除其他任务的等待状态。

历史接口返回原始消息序列投影，保留所有工具调用、参数、输出引用和错误，不套用主会话隐藏 read/search 的规则。`Before` 为下一页更早记录的排他游标，`End` 和 `Total` 是已提交原始消息序号；正文记录携带 `Sequence`。跨页工具结果附带的调用头标记 `ContextOnly`，仅供匹配工具元信息，不应重复渲染为新消息。

实时 `After` 是 Runtime 事件序号，不能当作持久化 transcript 游标。流关闭或发生缺口时，重新查询任务摘要及已提交历史。

TUI 已接入上述接口：浮层关闭时不轮询，打开后只订阅所选任务的实时工具和生命周期事件，正文通过已提交历史更新，不逐 token 展示。执行中在详情底部固定显示主页面 Processing 风格状态框，完成后状态框消失并默认显示任务 prompt 和当轮结果，`p` 展开过程，`/` 打开可选轮次列表，`[` / `]` 快速切换 attempts。向上翻阅时暂停跟随，按 `End` 返回最新记录。主窗口使用 `ExcludeSubagentDetails` 过滤子任务工具与文本事件，保留生命周期、审批和问题；没有观测能力的适配器继续使用原有事件流。

TUI 主窗口按任务 ID 汇总当前父 run 的状态，成功的 `task` 调用不单独展开，失败结果仍显示。浮层列表根据生命周期和审批/问题事件标记更新，最多每 500 ms 合并查询一次；无事件时运行中每 5 秒、空闲时每 30 秒兜底同步。详情只在未读过历史或摘要水位前进时读取，不因摘要暂时落后、空历史或读取失败而每次 tick 重试；失败后可按 `r` 重试。

任务摘要中的 `Title` 是独立显示名称，prompt 仅作为委派内容。可选的 `SubagentAttemptReader.SubagentAttempts(sessionID, id, before, limit)` 按 attempt 序号分页读取单任务轮次摘要，主列表的 `LatestAttempt` 不携带完整历史。attempt 摘要同时携带本轮缓存 token、工具调用次数、上下文 token 和窗口，供列表展示指标。摘要中的 Result 是有界预览，完整最终结果应从对应 attempt 的 transcript 中 `nekocode_submit_result` 调用读取，不能把预览当作完整回复。可选的 `SubagentOutputReader.SubagentToolOutput(sessionID, id, sequence, offset)` 按已提交工具结果的序号读取原始输出，每页最多 64 KiB，不接受文件路径。`SubagentObservationAvailable()` 可判断 Runtime 是否配置了列表和历史服务。这些接口及任务管理能力已通过 HTTP 暴露，见 [HTTP 任务接口](RUNTIME_HTTP_API.md#任务与后台管理)。

### 后台任务与跨会话管理

Runtime 支持 `Subagents(SubagentFilter{AllSessions:true,...})`、`DeleteSubagent(ctx,parent,id)`、`SearchSubagentOutputs(ctx,parent,id,query,after,limit)` 和 `ExportSubagentOutputs(ctx,parent,id,writer)`。跨会话视图按父会话分组；删除与恢复不得依赖 UI 的状态缓存。`BackgroundTasks` 提供状态与验收诊断，`BackgroundUsage` 提供含已删除任务的父会话汇总；`RetryBackgroundNotification` 只重试验收，不重新执行操作。TUI 和 HTTP 接口共享这些 Runtime DTO。

前台空闲可切换会话、模式和模型。旧 worker 的执行资源、结果、用量与归档保持原归属；未开始的协调轮次绑定原会话和 Super Agent 模式，切走后等待返回。共享工作区的内置文件编辑按目标路径互斥，破坏性资源重配置须等持有资源的后台任务结束。
