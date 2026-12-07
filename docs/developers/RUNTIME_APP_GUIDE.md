# 开发 Runtime 应用

[English](RUNTIME_APP_GUIDE.en.md)

要完整应用用 `standard.New()`，已有 Bot 用 `standard.FromBot(bot)`。自定义推理引擎只需实现 `Runner.Run`，将所需服务传给 `runtime.New(runner, services)`。若使用 NekoCode Agent，以工具白名单、模型和上下文创建 Agent，再用 `agentrunner.New` 和 `runner.ServiceGroups()` 装配。[完整示例](../../examples/web-assistant/main.go)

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
- 用 `RegisterConnector` 注册渠道，以 `Connect`、`Disconnect` 管理生命周期。`Events` 提供实时事件，快照用于初始化和重连。录制器保存可回放事件，实时上下文采样不会写入运行日志。共享一个 Runtime 的 UI 应区分会话、运行和操作来源。

## 事件与重连

Runtime 生命周期为 `ready`、`busy` 或 `closed`；每个活动 Run 另有自己的状态。`EventRunCancelled` 的 wire 值为 `run_aborted`。重连先读 RunSnapshot，用 `Sequence` 定位后续事件。`EventFilter{Reliable:true}` 的订阅积压超限会关闭，客户端须处理重连和缺失事件。`RunResult.evidence_incomplete` 表示保存或录制不完整，即使已交付结果也可能出现。

## 子任务观测

用 `Subagents` 按父会话、查询和状态分页，用 `SubagentAttempts` 与 `SubagentHistory` 获取轮次和历史。订阅 `EventFilter{SubAgentID: id}` 查看实时事件。queued 占位符没有 attempt，running 事件带稳定任务 ID、`attempt_id` 与递增 `attempt_seq`。合并这两个事件，保留已提交终态，遇到损坏记录显示 unavailable。[HTTP API](RUNTIME_HTTP_API.zh-CN.md) · [Headless 协议](STREAM_JSON.md)
