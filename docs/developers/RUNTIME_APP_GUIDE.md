# 开发 Runtime 应用

[English](RUNTIME_APP_GUIDE.en.md)

要完整应用用 `standard.New()`，已有 Bot 用 `standard.FromBot(bot)`。自定义推理引擎只需实现 `Runner.Run`，将所需服务传给 `runtime.New(runner, services)`。若使用 NekoCode Agent，以工具白名单、模型和上下文创建 Agent，再用 `agentrunner.New` 和 `runner.ServiceGroups()` 装配。[完整示例](../../examples/web-assistant/main.go)

使用 `nekocode/runtime/standard` 时，可用 `standard.NewBotAt(dir)` 创建绑定到指定目录的 Bot，再用 `standard.WithBot(bot)` 启用默认连接器和事件录制，或用 `standard.FromBot(bot)` 仅装配运行时。读取模型选项时，先调用 `standard.LoadConfig()`，检查错误后将 `*cfg` 传给 `standard.ConfiguredModels`。

## 最小应用

先订阅再调用 `StartRun`，按返回的 run ID 筛选事件；最终结果也可从 `LookupRun` 读取。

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

`Input.Text` 不能为空。`Source` 与 `Sender` 标记来源和身份。需要预先分配会话 ID 或能接收 Goal 自动续跑的宿主，分别设置 `EnsureSessionIdentity`、`ScheduleGoalContinuations`，默认均关闭。

## 输出、交互与可选能力

- `RunHost.Text`、`Reason` 传增量，`StepActionChat` 传完整消息。`StepEvent.CallID` 配对工具事件；机器读取 `ToolInput`，界面显示 `ToolArgs`。子任务单独按 `SubAgentID` 投影。Run 返回后停止使用该 host。
- `Confirm` 和 `Ask` 等待用户回复、取消或关闭。UI 按请求 ID 调用 `DecideApproval` 和 `AnswerQuestion`；Run 结束后不要复用旧交互。取消需要等到终态和清理完成。
- 用 `runtime.ServiceGroups` 按需提供模式、模型、会话、命令、指标、配置等能力，读取 `Capabilities` 决定客户端入口。`Modes.Resolve` 可单独支持一次性 Plan，后台协调还需 `Modes.Current`。公开类型见 [Runner](../../runtime/api/runner.go) 和 [ServiceGroups](../../runtime/api/services.go)。
- 如果自定义宿主会等待配置文件锁或服务启动，可在 `Lifecycle.BeginShutdown` 中发出取消信号并立即返回。Runtime 会等已接收的操作和后台任务结束，再调用 `Lifecycle.Close` 释放共享资源。标准宿主已接入这两个回调。
- 界面应保存当前显示的会话 ID，包括草稿的空 ID。输入补全可用 `CommandMenu` 读取命令名，读取前后核对显示的会话。用 `CommandMenuIfCurrent` 打开菜单，用 `StartRunIfCurrent` 提交，用 `SteerRunIfCurrent` 追加。会话切换时丢弃过期选项，保留草稿。
- 原来的 `Runtime.ExecuteLocalCommand` 已移除。交互命令调用 `ExecuteInteractiveCommandIfCurrent`，仅在空闲时执行的排队命令调用 `ExecuteLocalCommandIfCurrent`。
- 浏览长会话时，`SessionHistoryWindow(before, limit)` 用原始记录序号向前翻页，首次传 `before = 0`。`SessionMessagesPage(offset, limit)` 按可见消息组从头计数，标准宿主会顺序读取历史以计算总数，读取失败会返回错误。两种游标不能混用。原来使用 `Bot.Conversation` 获取原始记录的调用方可改用 `Bot.HistoryPage` 或 `Bot.WalkSessionHistory`。
- 查看工具调用时，将 `SessionTurns` 返回的 `SessionCall` 和对应会话 ID 一起传给 `SessionCallDetail`。不同轮次可能复用调用 ID。若详情提示记录已变更，重新读取轮次列表并让用户再次选择。
- 自定义宿主通过 `runtime.ToolsServices{ShellProcessPage: bot.ShellProcessPage, StopShellProcess: bot.StopShellProcess}` 接入托管进程。原来的 `ShellProcesses` 全量回调已移除。Runtime 将偏移量限制在非负范围，每页请求 1 到 1000 条。返回的 `Rows` 仅含摘要，日志尾部和输出路径只放在指定进程的 `Detail` 中。
- 用 `RegisterConnector` 注册渠道，以 `Connect`、`Disconnect` 管理生命周期。`Events` 提供实时事件，快照用于初始化和重连。录制器保存可回放事件，实时上下文采样不会写入运行日志。共享一个 Runtime 的 UI 应区分会话、运行和操作来源。

## 自行管理会话的 Go 宿主

`standard.New` 和 `standard.FromBot` 已处理会话绑定和检查点恢复。直接使用底层包的宿主需要注意以下调用顺序。

- **读取历史**时，在会话切换锁内调用 `history := manager.ActiveTranscript(ctxMgr)`，随后释放锁。用 `history.Walk(ctx, visit)` 遍历，或用 `history.Export(ctx, path)` 替代 `Manager.ExportHistory` 和 `Manager.ExportHistoryContext`。读取尚未激活的会话用 `snapshot.SavedTranscript()`。两种读取都包含待写消息。
- **独占会话**时，将 `checkpoint.Manager.ActivateForWrite` 换成 `Activate(id, turns, next)`。它会立即恢复中断的回滚。
- **共享会话**时，先调用 `ActivateView(id, turns, next)`。取得会话写入权并再次确认会话 ID 后，调用 `PrepareWrite(id, reserve)`，替代分开的 `RecoveryPaths` 和 `RecoverNewTurns`。与 `RewindWithWriter` 共用 `reserve`，为传入的路径取得工作区写入权，成功时返回释放函数，冲突时返回错误。恢复失败应中止本次写入。将恢复事件保存到会话后再调用 `AcknowledgeRecovered`。

工具选择器只需要名称时可调用 `Executor.ToolNames()` 或 `Registry.NamesMatching(allow)`，避免生成参数描述。直接驱动 Agent 的宿主可在本轮工作区检查点结束后调用 `Agent.CompactAfterRun(ctx)`。

## 事件与重连

Runtime 生命周期为 `ready`、`busy` 或 `closed`；每个活动 Run 另有自己的状态。`EventRunCancelled` 的 wire 值为 `run_aborted`。重连先读 RunSnapshot，用 `Sequence` 定位后续事件。`EventFilter{Reliable:true}` 的订阅积压超限会关闭，客户端须处理重连和缺失事件。`RunResult.evidence_incomplete` 表示保存或录制不完整，即使已交付结果也可能出现。

## 子任务观测

用 `Subagents` 按父会话、查询和状态分页，用 `SubagentAttempts` 与 `SubagentHistory` 获取轮次和历史。订阅 `EventFilter{SubAgentID: id}` 查看实时事件。queued 占位符没有 attempt，running 事件带稳定任务 ID、`attempt_id` 与递增 `attempt_seq`。合并这两个事件，保留已提交终态，遇到损坏记录显示 unavailable。[HTTP API](RUNTIME_HTTP_API.zh-CN.md) · [Headless 协议](STREAM_JSON.md)
