# 从哪里开始读 Runtime

**先打开本目录的 [runtime.go](runtime.go)。** `runtime.New(runner, services)` 是库入口。它接收一个执行引擎和一组可选的宿主能力，返回应用持有的 `*runtime.Runtime`。要看完整 NekoCode 如何选用 Bot、注册消息渠道和启用录制，从 [standard.New](standard/standard.go) 开始，它最终也调用 `runtime.New`。

## 一条消息怎样到达模型

以桌面端发送普通聊天消息为例，箭头表示运行时调用方向。TUI 可以直接从 `StartRun` 接入。

```text
桌面端 ──标准输入输出──▶ Headless ──StartRun──▶ foreground
                                                  │
                                              Runner.Run
                                                  ▼
                                         standard 适配器
                                                  ▼
                                        Bot → Agent → 模型服务
```

1. **受理。** Headless 将消息转成 `runtime.Input`。`StartRun` 检查能否开始一轮，分配运行 ID，并在后台 goroutine 中执行。调用方拿到 ID 后即可关联后续事件。[Headless 消息入口](../headless/server.go) · [StartRun 的实现](internal/foreground/control.go)
2. **执行。** 前台先处理本地命令。需要模型的普通消息进入 `r.runner.Run(ctx, input, host)`。标准适配器调用 `bot.Run`，由 Bot 驱动 Agent 与模型、工具交互。自定义宿主可以在同一位置接入自己的 `Runner`。[执行循环](internal/foreground/run.go) · [标准适配器](standard/adapter.go) · [Bot 执行入口](../bot/core/bot_run.go)
3. **回传。** 执行引擎通过本轮专属的 `RunHost` 输出文本和步骤，也通过它请求审批与提问。Runtime 发布带运行 ID 的事件，Headless 将其编码成桌面端读取的协议帧。[Runner 与 RunHost 契约](api/runner.go) · [运行回调实现](internal/runhost/host.go)

## 谁拥有状态

| 在代码里要找的问题 | 先读哪里 |
| --- | --- |
| 为什么一轮被拒绝、取消，或切回原会话？ | [foreground](internal/foreground/) 拥有前台运行状态。 |
| 后台任务何时启动，结果归哪个会话？ | [background](internal/background/) 管任务生命周期。需要前台接手复核时，双方通过 [coordination](internal/coordination/ports.go) 协作。 |
| 运行列表、统计从哪里读？ | [observation](internal/observation/reader.go) 提供只读视图，[history](internal/history/archive.go) 汇总内存与录制的运行记录。 |

`runtime.go` 里的 `Runtime` 通过 Go 的结构体嵌入公开前台控制、后台任务和观测方法。这就是能在调用端写 `rt.StartRun(...)`，而具体方法定义位于 `internal/foreground/control.go` 的原因。

接入自定义 Runner、配置可选能力或选择传输协议，见[应用开发指南](../docs/developers/RUNTIME_APP_GUIDE.md)。
