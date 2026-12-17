# 从哪里开始读 Runtime

**先打开本目录的 [runtime.go](runtime.go)。** `runtime.New(runner, services)` 是库入口。它接收一个执行引擎和一组可选的宿主能力，返回应用持有的 `*runtime.Runtime`。要看完整 NekoCode 如何选用 Bot、注册消息渠道和启用录制，从 [standard.New](standard/standard.go) 开始，它最终也调用 `runtime.New`。

## 公共 API 的边界

- 实现引擎和宿主回调时使用 [runtime/api](api/runner.go)。应用通过 `runtime.New` 装配这些能力。根包保留既有公开类型名，别名直接指向类型定义所在的包。
- 前台公开方法由 [foreground.go](foreground.go) 的私有 `runs` 接口列出。观测和后台控制分别使用 `ObservationReader` 和 `coordination.TaskControl`。内部控制器新增方法后，只有加入相应契约才会对客户端可见。客户端可以按使用范围选择 [capabilities.go](capabilities.go) 中的接口。
- [后台查询视图](internal/core/background.go) 与 [磁盘回执](internal/background/state/receipts.go) 分开维护。调度器在锁内[复制视图](internal/background/state/views.go)。修改返回的列表、报告或图片引用不会影响后续执行。任务活动和交付状态的判定由视图和调度器共用。

Headless 根据宿主实现的方法和 `Capabilities()` 声明的能力提供管理操作。自定义宿主请按实际支持情况设置 `SubagentList`、`ShellProcessList` 和 `ShellProcessStop`。标准 Runtime 根据服务回调自动填充。列出子任务无需提供历史记录，Shell 进程的查询和停止也可以单独启用。

### 后台查询迁移

`BackgroundTasks` 和 `BackgroundDemands` 仍返回 `[]runtime.BackgroundTask` 和 `[]runtime.BackgroundDemand`。依赖原有内部回执的 Go 调用方需要调整。

| 原访问方式 | 现在的用法 |
| --- | --- |
| `LegacyNotified` | 使用 `DeliverySettled()` 判断交付是否已结束。JSON 保留 `notified`，对应视图的 `Notified` 字段。 |
| `BudgetBinding`、`Issues` | 仅供调度器持久化使用。HTTP 查询不再返回 `budget_binding` 和 `issue_history`。 |
| `EvidenceCounts()`、`ReportPreview()`、`SameIssuesAttempts()` | 从任务视图读取 `Evidence`、`Review`、`ResultRef`，从 `Subagents` 的任务摘要读取重复问题次数。 |
| `Updates()` 和回执写入方法 | 查询 `PendingUpdates` 与 `UpdateSequence`。通过 `AppendBackgroundTask`、`CancelBackgroundTask`、`RetryBackgroundNotification` 等运行时操作提交变更。 |

磁盘快照沿用原有格式，旧会话无需转换。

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

1. **受理。** Headless 将消息转成 `runtime.Input`。`StartRun` 检查能否开始一轮，分配运行 ID，并在后台 goroutine 中执行。调用方拿到 ID 后即可关联后续事件。[Headless 消息入口](../adapter/headless/server.go) · [StartRun 的实现](internal/foreground/control.go)
2. **执行。** 前台先处理本地命令。需要模型的普通消息进入 `r.runner.Run(ctx, input, host)`。标准适配器调用 `bot.Run`，由 Bot 驱动 Agent 与模型、工具交互。自定义宿主可以在同一位置接入自己的 `Runner`。[执行循环](internal/foreground/run.go) · [标准适配器](standard/adapter.go) · [Bot 执行入口](../internal/app/bot_run.go)
3. **回传。** 执行引擎通过本轮专属的 `RunHost` 输出文本和步骤，也通过它请求审批与提问。Runtime 发布带运行 ID 的事件，Headless 将其编码成桌面端读取的协议帧。[Runner 与 RunHost 契约](api/runner.go) · [运行回调实现](internal/runhost/host.go)

## 谁拥有状态

| 在代码里要找的问题 | 先读哪里 |
| --- | --- |
| 为什么一轮被拒绝、取消，或切回原会话？ | [foreground](internal/foreground/) 拥有前台运行状态。 |
| 后台任务何时启动，结果归哪个会话？ | [background](internal/background/) 管任务生命周期。需要前台接手复核时，双方通过 [coordination](internal/coordination/ports.go) 协作。 |
| 取消排队任务时，它刚好启动或重新提交了怎么办？ | [取消逻辑](internal/background/stop.go)在拿到写锁后核对提交记录。原任务启动后仍可取消，进入收尾后保留执行结果。若同一 ID 已重新提交，旧请求返回错误，新任务继续运行。 |
| 前台子任务何时可以读取上次的上下文？ | [任务入口](../internal/app/bot_subagent.go)先校验角色、工具、工作区和[执行权限](../internal/app/delegation/binding.go)。通过后，[BeginForeground](../internal/app/delegation/run.go)恢复上下文、创建本次执行记录并绑定事件。 |
| 如何区分实时任务与单次执行的录制记录？ | [RunID](internal/core/protocol.go) 的 `IsBackground()` 覆盖两者，`LiveTaskID()` 只从实时运行 ID 提取任务 ID。后台步骤和交互请求携带本次执行的录制 ID。[事件总线](internal/eventbus/eventbus.go) 将它交给录制端，对外仍发布实时 ID。仅排队的任务不创建执行日志。 |
| 读取历史时能切换会话吗？ | [App](../internal/app/bot_history.go)在会话锁内取得 [ActiveTranscript](../session/history_store.go)，绑定已保存记录的范围和待写消息。遍历回调和导出在释放会话锁后执行。切换会话前的角色检查使用目标快照的 `SavedTranscript()`。 |
| 会话何时恢复中断的回滚？ | [打开会话](../internal/app/bot_checkpoint.go)先用 `ActivateView` 装入只读索引。取得会话写入权后，[PrepareWrite](../session/checkpoint/checkpoint.go)核对日志，对涉及的文件申请工作区写入权。若打开时写入权被占用，[首次提交](../internal/app/session_writer.go)会重试。回滚事件保存后才确认恢复。 |
| 主模型、压缩模型和子任务共用哪些配置？ | [Agent 装配](../internal/app/bot_agent.go)统一转换服务地址、模型、协议、推理和输出上限，单独配置主模型的图像输入与压缩模型的推理开关。 |
| 任务完成后，结果和交付回执如何恢复？ | [结果提交](internal/background/result.go)先保存本次执行的完整报告，再写调度回执。重启时按执行 ID 修复缺失的结果摘要。[交付状态](internal/background/state/receipts.go)单独记录，重试交付只重新发起复核，不会重新执行任务。 |
| 重试任务会显示上一次的报告吗？ | [任务视图](internal/taskview/page.go)在分组统计前调用 [CurrentReport](api/tasks.go)。新提交还在排队时，历史执行仍可查看，当前报告为空。 |
| 任务事件没有状态时显示什么？ | 实时摘要和历史回放共用 `SubAgentPayload.StatusFor`。开始和更新事件默认显示运行中，结束事件缺少结果时显示未知。 |
| 运行列表、统计从哪里读？ | [history](internal/history/archive.go) 按运行 ID 合并实时记录与录制记录。[observation](internal/observation/reader.go) 只为列表和统计提取所需字段。增量文本及推理内容由 [runstore](internal/runstore/events.go) 累积。 |
| 哪一步会初始化消息渠道？ | [命令解析](internal/connectors/command.go)识别 `/im`、`/connect` 和 `/disconnect`。[连接器管理器](internal/connectors/connectors.go)按需创建实例。仅查询可用性、查看状态或向指定渠道发送文件，都不会启动其他渠道。 |
| 子任务的工作区和权限由谁管理？ | [工作区](../internal/app/bot_workspace.go)管理独立工具箱与工作树租约。共享目录的[前台任务](../internal/app/bot_subagent.go)使用父任务委派的工具。[后台任务](../internal/app/bot_background_access.go)在恢复校验和实际执行时都从工具注册表读取工作目录，并沿用原会话的权限来源。 |
| 前台切换会话或重载项目时，后台任务继续使用哪些资源？ | 标准 Bot 的[会话权限](../internal/app/bot_permissions.go)保留原会话的授权来源，[项目重载](../internal/app/bot_project.go)等最后一个任务释放资源后再刷新服务。 |
| 工具交互和进程查询如何找到对应的执行方？ | [前台操作](../internal/app/operation.go)在执行期间绑定回调宿主，[进程监视器](../internal/app/bot_processes.go)按父会话筛选工作进程。 |

`runtime.go` 里的 `Runtime` 通过 Go 的结构体嵌入公开前台控制、后台任务和观测方法。这就是能在调用端写 `rt.StartRun(...)`，而具体方法定义位于 `internal/foreground/control.go` 的原因。

Go 宿主构造任务摘要时，用 `runtime.SubagentSummary{AttemptReport: protocol.AttemptReport{ResultRef: ref}}` 填写报告。读取当前报告用 `item.CurrentReport()`。JSON 仍使用顶层的 `result_ref`、`reported_evidence` 等字段。

接入自定义 Runner、配置可选能力或选择传输协议，见[应用开发指南](../docs/developers/RUNTIME_APP_GUIDE.md)。
