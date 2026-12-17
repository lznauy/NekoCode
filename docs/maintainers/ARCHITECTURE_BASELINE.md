# 架构维护基线

[English](ARCHITECTURE_BASELINE.en.md) · [架构总览](ARCHITECTURE.md) · [状态所有权](ARCHITECTURE_BOUNDARIES.md)

2026-12-14，本次对照取自同一工作区拆分前后的源码，包含当时未提交的改动。历史版本的真实模型数据见[协议测量与评测记录](../../evals/docs/architecture-comparison.md)。下文新增的真实模型测量仅覆盖 Super Agent 双计划调度。

## 16 个模块复评

**10 个模块结束专项优化，5 个观察具体故障，1 个优先复查续做。** 上次的 11 项观察中，6 项已统一重复决策或移除重复状态，和原先 4 项独立保障一起转入常规维护。观察项有明确触发条件，未复现时不继续拆包。

把模型要做的选择、宿主内部的实现成本和独立校验合并打分，容易高估过度设计。比如执行授权和交付验收都检查凭证，但各自防止的故障不同。此次分别检查同一事实是否由多处维护、同一决定是否重复作出、删除一层后能否保持外部行为。下表按维护动作分类。

| 模块 | 建议 | 代表性回归用例 | 当前边界与复查条件 |
| --- | --- | --- | --- |
| [Super Agent](../../agent/mode/super_agent.md) | 复查续做 | [重叠计划各自完成第 1 步](../../agent/todo_test.go) | [读取后交付对照](../../evals/docs/plan-overlap.md#读取后交付的真实模型对照)两版均无重复答复，也未触发新增等待路径。一次派发误改另一份清单，现已限制隐式切换，修复后有待真实模型复测。 |
| [Subagent Handoff](../../agent/subagent/internal/handoff/) | 观察 | [局部修正后校验整表](../../agent/subagent/internal/handoff/correction_test.go) | 修正一个字段后整表仍可能超过 32 KiB。若因此耗尽纠错次数，复查修正反馈和剩余额度。 |
| [Evidence](../../protocol/task_evidence.go) | 常规 | [完整报告与截断报告重启恢复](../../runtime/internal/background/review_test.go) | 完整明细决定计数，截断时才另存总数。若通知与分页前组统计不一致，先查执行轮次。 |
| [Agent 交付与恢复](../../agent/delivery_recovery.go) | 观察 | [回调沿用原请求的 JSON 格式](../../agent/delivery_recovery_test.go) | 连续中断后若误用其他请求的格式或重复执行已有副作用，复查原始轮次识别。 |
| [Compose](../../tools/compose/records.go) | 常规 | [具名脚本输入与异常](../../agent/compose_script_test.go) | 脚本直接接收字符串。保留脚本内纠错和保存前最终校验，新增返回类型前先查现有记录格式。 |
| [Goal](../../internal/app/bot_goal_review.go) | 观察 | [成功回执不能掩盖同批阻塞](../../internal/app/bot_goal_test.go) | 若已验证任务因调用标识丢失而反复要求复核，查证据关联。继续拒绝过期或不匹配的回执。 |
| [后台任务](../../runtime/internal/background/coordinator.go) | 观察 | [发布后写回执前崩溃](../../runtime/internal/background/coordination_regression_test.go) | 恢复时不自动重发。显式重试仍可能重复交付，出现重复时核对发布记录和客户端确认。 |
| [Context Manager](../../agent/contextmgr/request_budget.go) | 常规 | [增量分批与完整请求边界一致](../../agent/contextmgr/internal/compaction/batches_test.go) | 只在分批规划时复用估算。历史更改后仍重算，若出现超窗或丢记录，核对整批取整与摘要预留。 |
| [Todo](../../agent/todo.go) | 观察 | [混合批次保留失败和纠错上限](../../agent/todo_progress_test.go) | 若同一计划在等待时重复纠错，区分同步失败、未完成步骤和新派发工作。 |
| [Model Budget](../../agent/budget/) | 常规 | [并发调用保留收尾额度](../../agent/budget/budget_test.go) | 上下文、调用次数和 Token 余额分别限制不同资源。并发挤占收尾额度时检查准入顺序。 |
| [Tool Runtime](../../tools/executor/) | 常规 | [写入和编辑只清理旧版本](../../tools/executor/executor_integration_test.go) | 锁与检查点使用已授权路径。代理与直接调用出现权限差异时复查目标绑定。 |
| [TUI](../../client/tui/internal/taskpanel/model.go) | 常规 | [三个视图共用结果优先级](../../client/tui/internal/taskpanel/activity_test.go) | 保留一个回放游标和历史选中项。若迟到预览覆盖完成结果，检查事件合并顺序。 |
| [Policy / Decision](../../agent/policy/decision.go) | 常规 | [卸载期间跳过失效的 Hook](../../agent/policy/hooks_test.go) | 执行前查注册，写回时查会话和注册。仅在旧回调仍能写入时重查生命周期。 |
| [Session / Checkpoint](../../session/commit.go) | 常规 | [回滚并重启后保留编号](../../session/checkpoint/checkpoint_test.go) | 轮次与最高编号同锁读取。若恢复后编号复用，检查清单和索引。 |
| [Runtime / Bot / Agent](../../runtime/internal/runhost/host.go) | 常规 | [旧宿主不能取消新会话任务](../../runtime/internal/foreground/run_test.go) | 命令与模型调用共用宿主。运行结束后若仍能发布事件或取消任务，检查运行许可。 |
| [ACP / Headless / HTTP](../../runtime/capabilities.go) | 常规 | [SSE 生命周期契约](../../adapter/http/events_contract_test.go) | 共用载荷校验，分别保留调用标识、能力协商和 SSE 游标。相同事件跨宿主语义不一致时复查。 |

**保留按计划等待的提示。** [真实模型对照](../../evals/docs/plan-overlap.md)在三个场景中各跑两次，两个版本合计 12 个会话。从 [Super Agent 提示](../../agent/mode/super_agent.md)删除 “Wait only for this plan.” 后，组合检查通过数仍为 7/12 个计划。删句版中有 3 条回复出现了另一计划的结果，原版为 0。样本有限，无法归因于单句提示。

[续做复测](../../evals/docs/plan-overlap.md#续做复测)中，三个版本合计 7 次跨计划续做尝试都被调度器拒绝。去掉 ID 新派发仍可能串题。当前版仅两个会话，执行者没有实际重叠。[提前答复复测](../../evals/docs/plan-overlap.md#提前答复复测)显示，30 个会话中重复答复的 11 个计划都在派发时已给出结果。两种提示变体均未改善组合检查，保留[完成通知](../../runtime/internal/background/result/notice.go)和 [Todo 实时查询](../../agent/todo.go)。

[任务列表](../../tools/task/tool_task_list.go)统一在截取预览前比较结果，运行时适配器不再判断省略哪份正文。[列表预览复测](../../evals/docs/plan-overlap.md#列表预览复测)没有显示隐藏待领取结果的收益。

[连续续做复测](../../evals/docs/plan-overlap.md#连续续做复测)确认，10 次拒绝分成连续 4 次和 6 次。额外提醒已撤下。回放分别记录总次数和最长连续次数，原有评分不变。

[连续两次续做被拒](../../evals/docs/plan-overlap.md#重复续做后等待通知)且原因均为同一任务通知待领取时，被拒的 `resume_id` 出现在本轮当前计划的成功派发回执中、宿主确认该计划仍有待处理任务且没有可执行待办等阻碍，便可通过正常停止检查结束派发。固定轨迹下协调模型调用从 13 次降至 4 次。四次真实模型会话均未触发该分支。

派发阶段单独用 `task_result` 按 ID 读取本计划报告后，[Agent](../../agent/tools.go)可通过已有停止检查返回进度。[调度器](../../runtime/internal/background/service.go)必须确认同会话、同计划、角色可读、已完成、结构化报告完整且可领取。查询不改变领取状态。没有可选的 `BackgroundReviewStatus` 查询能力时继续原流程。固定轮次、显式分页、混合调用和通知内的读取不触发此路径。见[回放和集成测试](../../evals/docs/plan-overlap.md#派发阶段读取已完成报告)。

[清单更新](../../agent/agent.go)按本轮原始派发记录判断。派发 B 后即使选中或续做 C，也不能直接改写忙碌的 A。要修改 A，需先显式重开它。[读取报告和重复续做被拒后的等待](../../agent/tools.go)都要求本轮实际派发过该任务，且仍选中原计划。宿主还须分别确认通知可领取或计划仍有活动。见[重叠计划回归](../../evals/docs/plan-overlap.md#切换清单后仍按原请求核对派发记录)。

## 协调者与执行者文案对照

协调者模式提示和首步示例从 2351 + 389 降至 1740 + 216，再降至 1476 + 157 和 1476 + 127，本次为 1529 + 127 个 UTF-8 字节。示例省去可选标题和默认隔离选择。模式提示保留调度和工作区安全要求，隔离和依赖参数由工具定义说明。`task_submit` 定义保持 2739 字节。工具描述参与[历史角色版本](../../internal/app/role_history.go)计算，执行者角色指令参与[恢复绑定](../../internal/app/delegation/binding.go)计算。

[模型请求](../../agent/model.go)按角色实际可见的工具判断。隐藏 `task_submit` 时跳过首步示例，保留原始调用参数，不展开显式 `$request`。执行时仍独立检查权限。重复提交无效参数时，[纠错提示](../../agent/internal/toolpolicy/submission.go)对独立新任务只示范 prompt，续做优先使用原执行者的 ID，缺少 ID 时才查任务列表。

Super Agent 在构建请求时若只剩 0 或 1 次普通调用，就省去 `task_submit` 定义及关联示例。当前请求会优先消耗普通调用，预留的交付和交接次数不能用于派工。查询已有任务仍按原权限开放。[入队检查](../../runtime/internal/background/admission.go)继续读取实时预算，覆盖重试和其他执行者并发消耗的情况。

2026-12-14 检查本地 56 份双计划轨迹，协调者 52 次提交被拒中有 7 次因共享调用预算耗尽。其中 5 次在对应轮次开始时已只剩 0 或 1 次普通调用。这是历史样本的覆盖范围，实际拒绝率变化尚未测量。

执行者工具说明明确缺工具时使用 blocked，未完成时列出剩余任务。与下方历史基线相比，四种普通定义各增加 17 字节，两种纠错定义、字段集合、必填规则和校验逻辑均未变。

[完成通知](../../runtime/internal/background/result/notice.go)和 [Todo 交付检查](../../agent/todo.go)共用本计划派发时的待处理计数和等待判断。通知直接提示报告进展或检查后交付。更新步骤时可省略 `plan_id`，Agent 会绑定通知所属计划，拒绝跨计划更新。只有本批存在 `read_result` 时才提示如何读取全文。

单份已完成的纯文本报告中，完整报告的通知说明从 461 降至 309 字节，仍有同计划任务时从 374 降至 222 字节。截断报告对应为 398 和 311 字节。临时对照覆盖 32 组任务状态、截断标记与待处理计数组合，JSON 部分的汇总 SHA-256 前 12 位均为 `12c0e8a42515`。脚本模型依次处理两个计划的第 1 步，省略计划 ID 后各自的结果仍正确。

```sh
go test -count=1 -v -run '^Test(DeliveryGuidanceFollowsCurrentPlan|NoticeOnlyAdvertisesDeliveredFormat|OverlappingNotificationsUpdateOnlyTheirOwnStep|CompletionCannotResumeAnotherDemandPlan)$' ./runtime/internal/background/result ./agent
go test -count=1 -v -run '^Test(CoordinatorInspectionForwarding|HiddenSubmitLeavesExplicitRequestUntouched|DefaultInspectionRequest|ExpandTaskRequest|SubmissionFailures|ReportToolSurface|SubmitToolSurface)$' ./agent ./agent/internal/toolpolicy ./agent/subagent/internal/handoff ./tools/task
```

### Todo 进度提醒和顺序更新

[进度提醒](../../agent/tools.go)从 341 缩至 115 个 UTF-8 字节，字段规则由工具定义说明。连续六批执行未成功更新待办后，符合提醒条件的请求还需提供 `todo_update` 且没有待处理的同步错误。失败的更新仍走专门的纠错路径。字节数仅统计一条提醒。

[计划上下文](../../agent/contextmgr/todo.go)与[校验器](../../protocol/todo/plan.go)统一为顺序计划每次只能新增一个完成项。同一次调用可完成当前项并启动下一项，同时完成两项仍会整批拒绝。保留其他未完成计划的摘要，供明确恢复该需求时使用。

[Todo 回调](../../agent/agent.go)逐次提交事务，保存成功后通知宿主。[批次处理](../../agent/tools.go)收到所有工具结果后统一更新本轮的同步状态。同批有成功也有失败时，无论调用先后，已提交的变更都保留，纠错提示记录首个 Todo 错误（最多 512 个 UTF-8 字节）。重复提交混合批次不会重置两次纠错上限。后续批次至少有一次 Todo 调用成功且没有 Todo 错误时，才清除失败状态。单独调用其他工具无法清除错误。

进度提醒、未完成项纠错和部分交付分别保留。混合批次中成功的 Todo 操作仍会重置进度提醒计数。只有完成项数超过该计划此前的最高值，才重置未完成项纠错计数。空响应或强制交付也可能触发部分交付，与 Todo 同步是否失败无关。

普通通知与当前计划匹配时，未完成步骤和同步失败共用[同一处等待判断](../../agent/todo.go)。通知中已有待处理任务或待评审报告时，遵守已发出的等待指令。否则查询[实时活动](../../runtime/internal/background/service.go)，覆盖通知发出后同一轮新派发的任务。仅在宿主没有查询能力时，才使用本轮该计划的派发记录。

[派发记录](../../agent/tools.go)来自 [Bot 收到的成功回执](../../internal/app/bot_background.go)，按计划保存本轮接收的任务 ID，运行结束后不持久化这份索引。续做成功后切换清单，派生任务不切换清单。拒绝提交不会改变归属。自定义任务执行器若绕过 Bot，应在顺序提交成功时调用 `Agent.BackgroundAccepted`。没有计划 ID 的回执不会为当前计划提供等待依据。

[批量续做测试](../../agent/guidance_test.go)在不支持实时查询的宿主中，依次续做 A、B 并拒绝第三次提交。原先按整批开始前的计划记账，导致原计划跳过纠错、A 和 B 都被要求纠错。现在只要求原计划处理未完成项。另一用例确认其他计划的派生任务不能触发当前请求提前结束。

等待期间不消耗纠错次数。文本进度保留同步错误和未完成项，结构化回答保持原格式，运行摘要通过 `SyncFailed` 标记失败。这不会自动重试写入。Goal 运行或通知计划不匹配时，仍需处理同步错误。[进度提醒、交付检查、收尾文本和运行摘要](../../agent/todo.go)共用计划范围判断。通知缺少计划 ID 或与当前清单不匹配时，保留同步失败信息，跳过当前清单的提醒、明细和计数。强制收尾也遵守这一规则。

```sh
go test -count=1 -run '^Test(MixedTodoBatchRetainsFailureAndCorrectionLimit|SequentialAdvanceCanStartNextStep|SequentialChecklistRejectsBatchAndRecoversInAgentLoop|PlanProgress|TodoReminder.*|OverlappingNotificationsUpdateOnlyTheirOwnStep|CoordinatorSyncFailureKeepsDeliverySeparateFromProgress)$' ./agent ./tools/todo
go test -count=1 -run '^Test(NotificationWaitsForNewWorkBeforeTodoCorrection|NotificationSyncWaitIsScopedToPlan|NotificationYieldStillReportsFailedTodoWrite|NotificationCannotRequestWorkFromAnotherChecklist|ResumeAfterNextAttemptFinishesDuringNotification)$' ./agent ./runtime/internal/background
```

## 什么情况下值得继续拆

评审时先指出同一条业务规则由哪些地方重复决定，或哪条依赖使一个改动必须同时修改多个模块。记录改动前后谁持有状态、谁判定结果、模型能看到什么。建议先在同包内分文件。规则可以脱离父对象运行并有独立的输入、输出和测试时，再提取内部包。文件长度和主观评分仅作为查找问题的线索。

| 变更入口 | 维护边界和应保留的行为 |
| --- | --- |
| [交接](../../agent/subagent/internal/handoff/) | 子包生成工具定义、解析报告和合并纠错。只允许更新被拒绝的字段，保留已接受的证据与随附正文。执行循环负责重试、历史写入与预算。 |
| [后台提交](../../internal/app/bot_background.go) | [任务来源](../../internal/app/bot_background_origin.go)区分新建、恢复和派生。派生继承工具上限，恢复还要[校验原执行绑定](../../internal/app/bot_background_access.go)。[执行者](../../internal/app/bot_background_worker.go)获得执行槽后再读取依赖，工作区和子会话在执行结束时释放。 |
| [任务视图](../../client/tui/internal/taskpanel/model.go) | Runtime 决定当前执行与历史报告。TUI 分别处理[历史翻页](../../client/tui/internal/taskpanel/history.go)、[实时订阅](../../client/tui/internal/taskpanel/subscription.go)、[选中项](../../client/tui/internal/taskpanel/selection.go)和[记录渲染](../../client/tui/internal/taskpanel/transcript.go)。迟到事件不能重开历史执行。 |
| [命令面板](../../client/tui/internal/commandpanel/model.go) | [命令目录](../../client/tui/internal/commandpanel/directory.go)维护返回路径和菜单所属会话。面板负责[按键处理](../../client/tui/internal/commandpanel/keys.go)和[收件箱](../../client/tui/internal/commandpanel/inbox.go)。任务表单和斜杠命令共用[执行与翻页逻辑](../../client/tui/internal/taskpanel/actions.go)。主界面管理焦点，忽略已被替换的面板返回的结果。 |
| [交付](../../agent/delivery_format.go)与[目标](../../internal/app/bot_goal_review.go) | 格式处理与流式输出分开。强制交付不能重开模型调用。[验收凭证](../../internal/app/bot_goal_evidence.go)需要匹配当前执行。 |
| [上下文引用](../../agent/contextmgr/record_references.go) | Manager 在锁内筛选角色和产物完整性，[渲染函数](../../agent/contextmgr/references.go)按预算截取。压缩摘要里的路径不能创建凭证。 |
| [Compose](../../tools/compose/compose.go) | 工具入口选择程序，[虚拟机](../../tools/compose/vm.go)负责执行和工具绑定，[记录层](../../tools/compose/records.go)负责保存、来源与预览。 |

## 任务转发与单轮交接

前台任务先[校验执行权限和工作区绑定](../../internal/app/delegation/binding.go)，再恢复历史并创建执行轮次。前后台任务在轮次创建成功后共用 [BindAttempt](../../internal/app/delegation/run.go)，绑定轮次 ID、历史引用和检查点回调。后台仅在检查点保存成功后上报用量。技能来源和权限继承仍由各自的执行路径设置。

[读取本轮 ID 和序号](../../session/subagent.go)直接返回两个值。临时 Go 基准使用 100 条上下文消息和 300 条历史记录的空消息结构，三次测试中，单次读取从复制快照的约 321 KB、5 次分配降至零分配。该测量仅覆盖身份读取，续做时仍独立复制所需上下文。

[主 Agent](../../agent/model.go)在写入历史、应用策略和派发前统一处理 `task_submit` 的 prompt。仅首步单个全新 inspect 任务可以省略 prompt 继承原文。显式 `$request` 必须独占第一行，恢复任务不会因此重新接收整段需求。

[恢复选项](../../agent/delivery_recovery.go)由宿主通过 `RunOptions.Delivery` 或 `WithDeliveryOptions` 设置。只有最近一轮的工具调用与结果配对完整、角色一致、尚未答复时才允许恢复。中断标记须与前一条结果属于同一运行和角色。后台通知、带图请求和目标自动续做不会触发恢复。

[恢复请求](../../agent/delivery.go)跳过首步委派示例。允许继续工作时，提示模型复用已有结果，避免重放副作用。仅在可调用 `task_submit` 时提醒复用任务 ID。`ReceiptOnly` 与预留的最终请求均关闭工具。最终交付与步数耗尽后的总结保留本轮已获批准且仍可用的桌面观察，画面和描述只进入临时请求。

[回答格式](../../agent/delivery_format.go)仅在显式指定 `JSONAnswer` 时去除完整有效 JSON 外层的围栏或占位行。恢复与后台通知不会从会话历史推断格式。

| 单条恢复提示 | 调整前 UTF-8 字节 | 调整后 UTF-8 字节 |
| --- | ---: | ---: |
| 可派发 | 424 | 353 |
| 无派发工具 | 424 | 291 |
| 只交付 | 429 | 402 |

这些数值仅覆盖该条提示。脚本模型检查工具和指令是否一致，未测量真实模型的调用次数或任务成功率。

[子任务模型请求](../../agent/subagent/model.go)直接读取本轮状态。运行配置不再携带阶段、上次独立回答和纠错草稿。工具定义与历史写入共用本轮报告选项。[纠错模块](../../agent/subagent/internal/handoff/correction.go)同时生成提示和选择上下文。缺少摘要时保留原任务，其他字段纠错只提供所需片段。

临时对照中，1680 组转发参数的汇总 SHA-256 前 12 位均为 `d628ff8bc202`，144 组执行者请求均为 `ab037c693b6f`。请求组合覆盖三个执行阶段、前后台、只读与普通任务、独立回答、技能和两类纠错。以下测试覆盖关键分支。

```sh
go test -count=1 -run '^Test(BindAttemptCheckpointsBeforeReportingUsage|SubagentCompletionForwardsEvidenceWithAttemptIdentity|ForegroundWorktreeRejectedResumeKeepsPreviousAttempt|SubagentAttemptsPreserveResultsUsageAndRanges)$' ./internal/app/... ./session
go test -count=1 -run '^Test(CoordinatorInspectionForwarding|DeliveryRecoveryRequiresUnansweredPair|CallbackJSONFormatBelongsToOriginatingRun|ExplicitCallbackFormatSkipsOriginalRequest|RecoveryGuidanceFollowsAvailableTools|DeliveryRecoveryAfterReload|UnansweredToolRequestTracksSettledBatches)$' ./agent ./agent/contextmgr
go test -count=1 -run 'Test(ExpandTaskRequest|DefaultInspectionRequest|MissingSummaryCorrectionKeepsDelegatedTask|HandoffCorrectionBlocksOrdinaryToolsAndKeepsRetryLimit|CorrectionCannotReplaceValidEvidence)$' ./agent ./agent/subagent
```

## 交接协议的可复测基线

在仓库根目录运行下列命令。测试按场景检查顶层字段数，并打印单个工具定义经 Go JSON 序列化后的字节数和 SHA-256。统计不包含供应商封装、提示或生成内容。

```sh
go test -count=1 -v -run '^TestReportToolSurface$' ./agent/subagent/internal/handoff
```

| 场景 | 字段 | 原字节数 | 原摘要前 12 位 | 当前字节数 | 当前摘要前 12 位 |
| --- | ---: | ---: | --- | ---: | --- |
| background_read | 4 | 754 | cb047d320405 | 771 | 3db1d6b0ab4b |
| background_write | 6 | 1353 | f19a3367f527 | 1370 | cedd5f9d552b |
| foreground | 8 | 1560 | 4ca0f2353565 | 1577 | 115730eb5fdd |
| saved_answer | 6 | 1355 | 84867b7fa815 | 1372 | a7ce4d541d03 |
| summary_repair | 1 | 231 | a824a1b6d17c | 231 | a824a1b6d17c |
| status_repair | 1 | 322 | 8a80e7b057a6 | 322 | 8a80e7b057a6 |

原测量值在拆包前后一致。当前值包含后续工具说明调整，两种纠错定义保持不变。

### 检查项纠错范围

[校验器](../../agent/subagent/internal/handoff/verification.go)只将有效的检查项计入总字节数。合并修正后重新校验，检查表仍限 32 项、32 KiB。局部纠错使总字节数超限时，重试仍限于原先指定的字段。回归用例覆盖缩短第 9 项证据后正常提交，以及试图清空前 8 项失败记录时保留部分结果。

当前检查项只开放 `name`、`status`、`evidence`。单独修正第一项的这三个字段时，工具定义分别为 271、322、279 字节。这里只计算工具定义的 JSON。未公布的字段不生成局部纠错工具。

本地历史样本取自 `evals/runs/*/trials/*/trace/events.jsonl`。按 `non_execution.id` 去重后，83 条 `nekocode_submit_result` 的 `tool_blocked` 事件中，7 条输出包含检查项旧字段的错误路径。样本跨版本且仅包含被拒绝的调用，无法据此推算全部报告的兼容字段使用率。

```sh
go test -count=1 -run '^Test(RejectedCheckFieldCannotReopenOtherEvidence|VerificationCheckByteLimitAfterRepair|CompactCheckRepairsExcludeUndeclaredMetadata)$' ./agent/subagent/internal/handoff
go test -count=1 -run '^Test(UndeclaredHandoffFieldsNeverOpenARepairTool|UnknownCheckKeyCannotReopenAnAcceptedDraft|OversizeRepairNeverUnlocksTheOtherChecks|StoredReportRetainsMetadataAndLimitations)$' ./agent/subagent
```

## 后台任务停止和恢复

[任务回执](../../runtime/internal/background/state/receipts.go)区分两个问题。协调器和跨窗口目标检查通过 `InFlight` 判断执行者是否活跃或报告是否已被领取。停止菜单、批量停止和会话结算通过 `Unsettled` 判断是否仍有执行或投递需要处理。停止请求发出后，执行者可能还在退出。投递失败仍可显式处理，不能自动重放。

| 单个任务的状态 | InFlight | Unsettled | 会话只有该任务时的结算结果 |
| --- | --- | --- | --- |
| 等待依赖 | 是 | 是 | pending |
| 执行结束，报告待领取 | 否 | 是 | pending |
| 报告已领取，等待验收结束 | 是 | 是 | pending |
| 执行结束，投递失败 | 否 | 是 | delivery_failed |
| 执行结束，投递已停止或已确认 | 否 | 否 | settled |

[批量停止](../../runtime/internal/background/stop.go)保留已确认回执中的未知投递值和通知标记。单独取消、批量停止、关闭运行时和[崩溃恢复](../../runtime/internal/background/state/recovery.go)在中断任务时统一清除旧排队原因。崩溃恢复会将已领取但未确认交付的报告标记为投递失败，仍需显式重试。

```sh
go test -count=1 -run '^Test(BatchStopPreservesAcknowledgementsAndClearsQueueReason|TaskSettlementAndOrphanRecovery|SettlementPrecedenceAndLegacyReceipts|RecoveredClaimRequiresExplicitReviewRetry|BatchStopOnlyOfferedForUnfinishedSessionWork)$' ./runtime/internal/{background/state,background} ./client/tui
```

## 后台任务提交和释放

[执行者角色](../../extension/extension_agents.go)和[后台工具筛选](../../internal/app/bot_background_access.go)在一次派工中共用同一份 MCP 快照。先取当前角色与已保存权限的交集，再查独立工具箱的委派和只读标记。虚拟工具名只能来自快照中实际选中的服务方法。隔离工作树、本地检查和只读任务不携带 MCP 服务。实际调用仍会核对服务是否有效。

2026-12-14，临时 Go overlay 在固定工具清单下组合了 3 种 MCP 规模、2 种隔离、3 种任务来源、3 种已保存权限、3 种工具范围和 4 种必需工具输入。648 组结果中的工具名、MCP 身份、只读标记及错误文本汇总哈希一致。共享工作区原权限续做时，模拟 MCP 方法数为 0、32、256 的单次筛选耗时中位数分别从 5.13、33.97、389.69 微秒降至 1.75、14.55、108.08 微秒。各测三次，不含服务发现、工具箱创建和模型执行。常驻[回归测试](../../internal/app/bot_background_access_test.go)使用本地 MCP 服务核对角色、历史权限和实际绑定的方法。

[后台执行权限](../../internal/app/delegation/binding.go)在一次校验内只计算一次 MCP 服务摘要。新任务和运行中扩权只生成当前模式的绑定。续做时使用同一份摘要生成较低审批模式的兼容值，工作区、规则、授权和工具范围保持一致。入队前、执行前和运行中扩权各自重新读取服务状态。权限存储不可读时不生成可复用绑定。

[回归测试](../../internal/app/delegation/binding_test.go)对照旧版的四组摘要。临时 Go overlay 在 `full` 模式下对比单次绑定计算，空 MCP 工具集的新任务从 47 次内存分配降至 15 次，续做从 47 次降至 38 次。单个模拟服务提供 32 个工具时，续做从 628 次降至 232 次。三次测量的分配次数一致。移除模拟服务后再次校验，当前绑定与两个兼容值均变化。测量不含网络、模型和任务执行。

```sh
go test -count=1 -run '^Test(BackgroundBindingsPreserveSavedAuthority|RunningBackgroundWorkerFollowsSessionApprovalChanges|BackgroundSnapshotResumesSameAttemptHistoryAfterApprovalUpgrade|BackgroundResumeUsesCanonicalDemandWithoutRetainedRuntimeHistory|CapturedToolSetDoesNotFollowReplacementOrExpansion)$' ./internal/app/delegation ./internal/app ./extension/mcp
```

[执行者启动](../../internal/app/bot_background_worker.go)在工作区与权限绑定检查通过后，将计划归属、隔离方式、Git 基线、工具范围和结果引用随本次执行记录一起[提交](../../session/subagent.go)。校验失败不会改写上一次执行的数据。新任务在启动前失败时仍保留可供诊断的计划记录。执行期间新增权限仍须先持久化再生效。

2026-12-14，用临时 Go overlay 统计 `replaceSessionManifest` 调用。分别按原有顺序调用各个设置方法和使用合并提交，首次启动共享工作区从 5 次降至 1 次，快照工作区从 6 次降至 1 次。已完成任务以相同配置续做均为 1 次。中断后恢复从 2 次降至 1 次。只统计执行登记期间的会话清单替换，未测端到端延迟。

```sh
go test -count=1 -run '^Test(BackgroundSetupCommitsOnceWithAttempt|BackgroundBeginCanRetryFailedManifest|BackgroundResumeUsesCanonicalDemandWithoutRetainedRuntimeHistory|BackgroundSnapshotResumesSameAttemptHistoryAfterApprovalUpgrade|BackgroundAutomaticIsolationAndSavedWorkspace)$' ./session ./internal/app
```

首步只有一个全新本地检查任务时，示例仅传 `{"tool_scope":"inspect"}`。Agent 转发用户原文，[工作区选择](../../internal/app/bot_background_workspace.go)遵守角色隔离要求，未指定时使用当前工作区。用户明确指定的工作区仍受角色约束。带依赖、报告输入或派生来源的新任务仍需显式选择隔离方式。

[后台隔离预检](../../internal/worktree/automatic.go)在新任务入队前确认 Git 工作树和 HEAD 提交都可用。显式 worktree 和角色要求的 worktree 还要求当前目录存在于 HEAD，允许工作区有未提交改动。snapshot 检查索引能否复制，允许新增目录。条件不满足时拒绝提交，保留原隔离要求。共享工作区和恢复已有工作区跳过新建检查。排队期间工作区可能变化，执行时仍会验证实际工作区和快照。

[回归测试](../../internal/app/bot_background_isolation_test.go)覆盖非 Git 目录、尚无提交的仓库、角色强制隔离和取消。临时用 Git 包装脚本统计自动选择阶段的进程调用，在仓库根目录无改动时从 8 次降至 7 次，修改一个已跟踪文件时从 15 次降至 7 次。显式隔离新增了入队前检查。上述数字不含执行阶段，也没有测量端到端延迟。

[集成测试](../../runtime/standard/background_test.go)用脚本模型派发两个重叠请求并执行真实文件读取。两个任务分别保留原文、读到未提交改动、采用批量评审，按相反顺序完成。该测试验证单字段调用的执行结果，真实模型能否正确选择这种调用方式仍待测量。

2026-12-14，统一 [task_submit 参数解析](../../tools/task/tool_background.go)、[Bot 任务准备](../../internal/app/bot_background_origin.go) 和 [Runtime 入队](../../runtime/internal/background/admission.go)使用的评审策略与输入上限。派生任务的冲突规则由 [taskbridge](../../tools/taskbridge/task.go) 维护。各入口仍校验自己的输入，保留不同的省略语义。

| 情形 | 约定 |
| --- | --- |
| 新任务省略评审策略 | 模型工具默认合批，直接调用 Runtime 的宿主默认即时通知 |
| 恢复任务省略评审策略 | 沿用原策略。工具显式传空字符串会报错 |
| 派生任务传入 after | 工具拒绝显式空数组，null 按类型错误处理。Go 宿主按实际依赖数量判断 |
| 共享报告 | inputs 和 after 合计最多 8 项。派生时补入未显式列出的来源报告后再次核对上限 |

拆分前后，模型可见的 task_submit 定义均为 12 个字段、2739 字节，SHA-256 前 12 位为 `196eeb28c660`。临时对照覆盖评审策略、隔离方式、派生、恢复、依赖和输入数量的 2800 组组合。解析结果及错误文本的整体哈希一致。以下常驻测试覆盖字段数量、参数边界和资源释放。

[任务回执](../../runtime/internal/background/state/receipts.go)持有已接收的元数据。队列额外保留执行与释放回调，完成、取消、停止、依赖失败和关闭统一通过 [releaseWorkLocked](../../runtime/internal/background/management.go) 清理。依赖失败未能持久化时要留下回调，供后续重试。

[依赖处理测试](../../runtime/internal/background/recovery_test.go)中，两项任务因上游失败而阻塞，一项任务可以入队。该阶段的会话快照写入从 3 次降至 1 次。调度器先推导整条依赖链，按会话提交成功后才回写内存、释放资源，并按任务历史顺序报告阻塞。某个会话写入失败时，其他会话仍可提交。后续执行准入仍须单独保存。

[依赖解析](../../runtime/internal/background/management.go)先按历史顺序检查一次。若有新阻塞项和未决任务，再按依赖关系传播阻塞，每项最多进入一次传播队列。临时对照的 5000 组随机依赖图中，任务状态与会话内阻塞通知顺序均与旧实现一致。128 项任务的[本地基准](../../runtime/internal/background/dependency_bench_test.go)包括快照组装，不含磁盘写入。三次运行的中位耗时，逆序链从 1104 µs 降至 94 µs，分支从 135 µs 降至 98 µs，顺序链约 95–96 µs。逆序链每次分配从 218 KB 增至 233 KB，单纯等待路径保持零分配。

[排队原因](../../runtime/internal/background/scheduling_test.go)随首次入队或依赖解除时的状态一起保存。槽位已满且上限不变时，入队和首次调度合计写入从两次降到一次。调度时重新检查可用槽位。排队原因发生变化才补写，保存失败时保留已有回执以便重试。其他窗口读取最近一次已保存的原因。

[快照构建](../../runtime/internal/background/store.go)按历史顺序复制会话时直接替换单条 Task 或 Demand。更新已有回执时，若目标缺失就返回错误。新任务仍可在首次入队时追加。[评审领取和结算](../../runtime/internal/background/coordinator.go)共用投递字段回写逻辑。领取要求整批仍可领取且出现在快照中，结算时跳过已替换或停止的任务。写盘期间到达的工作进度仍由运行中的任务维护。

在 amd64 上用 `unsafe.Sizeof` 对照，单个 `backgroundEntry` 从 1168 字节降至 968 字节。该值只包含结构体本身，不含引用的对象和分配器开销。

```sh
go test -count=1 -run '^Test(InspectionWorkspaceDefaults|BackgroundDependenciesRequireExplicitWorkspace|SuperAgentBackgroundRealBotAndAutomaticReview)$' ./internal/app ./runtime/standard
go test -count=1 -v -run '^TestSubmit(ToolSurface|DependencyBoundaries)$' ./tools/task
go test -run '^TestDependencyCascade' -bench '^BenchmarkDependencyCascade$' -benchmem -benchtime=200ms -count=3 ./runtime/internal/background
go test -race -count=1 ./runtime/internal/background ./runtime/internal/scheduler
```

## 请求预算与历史压缩

[会话初始化](../../internal/app/bot_session.go)在创建上下文管理器时通过 `Config.Compaction` 一次装配压缩回调，调用时读取当前会话 ID、策略、宿主和命令处理器。备份失败时不调用摘要模型。宿主接收[压缩事件](../../agent/contextmgr/compaction.go)，策略只接收同一组事件的开始和终态。分批与重试共用一个事件 ID。即使用户已取消，终态通知仍有独立的清理时限。

仅在历史替换成功后清除读取凭证和技能索引。只移除过期提示时也可能替换历史，此时无需调用模型或发送摘要事件。[摘要调用](../../agent/contextmgr/manager.go)使用同一快照中的模型与窗口。历史更改、切换模型都会让旧候选失效，下一批调用、重试与提交前均复核版本，已发生的调用仍计入预算。[切换模型回归测试](../../agent/contextmgr/summary_test.go)中，第二批切换窗口原先会执行完四批并提交旧摘要，修复后在第二批结束，保留原历史。

```sh
go test -exec="sh '$PWD/scripts/test-home.sh'" -race -count=10 -shuffle=on -run '^Test(CompactionPolicyAndHost|ModelSwitchStopsSummaryRetry|SummaryBatchFailureIsAtomic|CompactionEmitsBeforeStream|BackupFailurePrevents|AfterCompactionRunsWhenOnly)' ./agent/contextmgr ./internal/app
```

[上下文管理器](../../agent/contextmgr/request_budget.go)按完整请求超出窗口的量和自动压缩阈值的超出量取较大值，优先缩短有完整存档的旧检索结果。`Remaining()` 超限时统一返回 -1，不能直接据此计算缺口。每次重建请求都重新检查待恢复结果和可用输出额度。

在 60000 Token 窗口、缺口 8000 的测试中，普通请求和固定输出上限的交付请求原先各触发一次摘要。修复后两者均无需摘要，原始会话记录保持完整。

[交付规划](../../agent/delivery.go)与[模型调用](../../agent/internal/llmstream/llmstream.go)对同一份消息和工具定义复用输入估算。切换到无工具交付时重新构造请求。每次实际发送前仍检查实时余额，压缩后也要重新检查剩余调用次数。

[自动压缩](../../agent/contextmgr/compaction.go)先检查延期结果和压缩阈值，达到阈值才复制历史与压缩策略。手动摘要仍可在阈值以下恢复延期结果。[旧预览缩短](../../agent/contextmgr/working_set.go)只改变工具正文的 Token 成本。复用各条正文节省的 Token 调整模型用量估算，以更新后的本地估算为下限。没有改动时跳过本次检查点的全文估算。

[工具结果配对](../../agent/contextmgr/working_set.go)按消息位置保存工具名，同一批内仍按调用 ID 校验。结果稀少时，按消息数分配的索引可能比稀疏表占用更多空间。校验 256 批单工具历史时，每次分配从约 31.2 KB 降至 13.5 KB。压缩前只读取候选文本的前 240 个 Unicode 码点，首次替换时才复制历史前缀。两段各 384 KiB 的文本均保留时，每次分配从约 3.15 MB 降至 1.54 KB。数据为三次[本地基准](../../agent/contextmgr/prune_test.go)的中位数，使用固定裁剪结果。

本地五次微基准的中位数如下。第一项使用 512 条短消息，后两项使用 24 批带存档的工具结果，缺口为 1 Token。这些耗时不含模型调用。

| 场景 | 改动前 | 改动后 |
| --- | ---: | ---: |
| 未达阈值的自动压缩检查 | 182 µs，393264 B | 28 µs，0 B |
| 仅有 shell 日志，无可缩短预览 | 385 µs | 4.6 µs |
| 缩短最早一条 read 预览 | 871 µs | 508 µs |

[摘要分批](../../agent/contextmgr/internal/compaction/batches.go)只估算一次固定提示和消息开销，正文从标题开始累计，整批统一取整。实际发送前仍用上一批生成的摘要检查完整请求。临时对照的 144 组输入中，批次、分片和错误与旧实现一致。16000 Token 窗口下规划 600 条混合中英文工具记录，本机三次基准的中位耗时从 129.6 ms 降至 3.76 ms，每次分配从 180.5 MB 降至 4.02 MB。该基准不含模型调用。

[请求准备](../../agent/contextmgr/request_budget.go)在同一次构建中共用工具定义的 JSON 编码，分别计算前缀指纹和 Token 成本。消息正文、消息边界和工具调用 ID 一次遍历计入预算。检查点或压缩后重新构建时再次编码，工具定义在回调中变大时仍会拒绝超限请求。发送前继续检查实时余额。64 个工具定义的[本地基准](../../agent/contextmgr/request_budget_test.go)中，三次运行的每次分配中位数从 259723 B 降至 173926 B，分配次数从 277 降至 145。该基准不含模型调用。

```sh
go test -run '^$' -bench '^Benchmark(SettledHistory|PrunerPreview|ToolBudgetProjection)$' -benchmem -benchtime=100ms -count=3 ./agent/contextmgr
go test -run '^TestSummaryBatch' -bench '^BenchmarkSummaryBatchPlanning$' -benchmem -benchtime=300ms -count=3 ./agent/contextmgr/internal/compaction
go test -run '^$' -bench '^Benchmark(WarmAutoCompaction|WorkingSetCheckpoint)$' -benchmem -benchtime=300ms -count=5 ./agent/contextmgr
go test -count=1 -run 'Test(WarmCompactionStillChecksDeferredResults|WorkingSetCalibrationAfterMultiplePreviews|WorkingSetCoversRequestDeficitBeforeSummary|PlannedInputStillChecksLiveBudget|DeliveryReservePreservesToolResultAndJSON)$' ./agent/contextmgr ./agent/internal/llmstream ./agent
```

[后台步数规划](../../internal/app/delegation/profile.go)和实际启动共用 [ResolveTokenBudget](../../agent/budget/tokens.go)。规划只读取生效上限，不创建临时账本。角色显式设为零时取消继承，宿主上限仍然生效。宿主与角色上限相同时，来源记为宿主。[恢复排队请求](../../runtime/internal/background/inbox.go)与嵌套上下文使用同一规则，取已保存和当前宿主上限中较小的正值。

本机继承上限场景下，后台步数规划每次分配从 112 字节（2 次）降至零，五次基准的中位耗时从 170 ns 降至 89 ns。该基准不含任务执行。

```sh
go test -run '^Test(ResolveTokenBudget|TokenCeilingCannotBeRelaxed|BackgroundBudget.*|OtherWindowResumesDemandUnderSubmittingRole)$' -bench '^BenchmarkBackgroundBudget$' -benchmem -benchtime=200ms -count=5 ./agent/budget ./internal/app/delegation ./runtime/internal/background
```

## 工具输出与执行回执

[主 Agent](../../agent/tools.go)和[子代理](../../agent/subagent/tools.go)共用[工具事件与历史消息的构造逻辑](../../agent/internal/toolpolicy/toolpolicy.go)。开始和拦截事件在内存中保留原始批次位置。调度前被拦截的调用没有完成事件，进入执行器后被拒绝的调用仍须结束此前的运行状态。两者都保留未执行记录。完成事件复制证据，避免观察者改写历史回执。

[执行器的预览检查](../../tools/executor/executor_preview.go)决定展示文本和目标名称。被代理目标参数中的 `_preview` 不能覆盖已检查的预览。预览不授予执行权限。主 Agent 负责交互、Compose 和计划反馈，子代理保留角色限制与连续等待观察。拒绝交接时，事件和结果消息均省略草稿参数。

Go 调用方将 `subagent.RunConfig.OnToolCall` 和 `Executor.SetPreviewDecisionFn` 的回调统一为 `func(protocol.StepEvent)`。已删除独立的 `ToolCallEvent` 类型和预览回调的参数映射。[宿主](../../internal/app/delegation/run.go)负责写入任务身份与尝试编号。

```sh
go test -exec="sh $PWD/scripts/test-home.sh" -run '^Test(ToolStartUsesPreparedPerCallPreviews|PreviewReportsResolvedTarget|ToolBatchKeepsBlockedAndDispatchedResultsInOrder|CompletionProtocolRejectionPreservesEffectiveToolIdentity|CancelledSequentialCallNeverInvokesTool)$' ./agent ./agent/subagent ./tools/executor
```

[授权重试](../../tools/executor/executor_permission.go)使用一次审批中实际展示并获准的能力范围，调用方无需再传独立的预批准标记。重试前先检查取消、权限上下文与文件目标。需要持久化授权时，保存后再次校验才调用工具。只有实际执行才生成新回执。

[取消回归](../../tools/executor/dispatch_boundary_test.go)在审批回调内先取消再返回批准。首次审批时，工具未执行且不保存规则。追加审批时，保留首次被拦截的回执和取消原因，不再执行第二次或保存授权。旧版两项测试均失败。测试覆盖审批回复晚于取消的顺序，未覆盖撤销已提交的授权或回滚正在执行的工具。

[工作区授权回归](../../tools/executor/workspace_approval_test.go)覆盖“允许一次”和“记住允许”。若审批回复前调用已取消，执行器在工作区阶段停止，不增加会话根目录，也不写入项目授权。预览和执行共用路径规范化逻辑，分别保留参数副本。双文件 diff 的展示标题不参与路径解析。

```sh
go test -count=10 -run '^Test(ModeChangeDuringFileLockStopsBeforeCheckpoint|LexicalAskSurvivesCanonicalAllow|DiffCanonicalInputStillHonorsPathDeny|CancelledWorkspaceApprovalDoesNotGrantAccess|FilePolicyPathsKeepCallerArguments|CancelledCommandApprovalDoesNotSaveRule|CancellationDuringEscalationPreservesOnlyFirstReceipt|ReceiptsIdentifyPhysicalRetriesAndPreserveRawFacts|PrivilegedRetryRejectsChangedFileTargetBeforeRemembering|PreApprovalDoesNotCoverBroaderActualRequest)$' ./tools/executor
```

[执行器](../../tools/executor/executor_execute_one.go)对普通执行和授权重试共用成功返回路径。每次实际调用单独保留回执。合并返回路径时要保留文件缓存失效、差异展示、读取凭据和进程状态。

授权前后按顺序比较文件目标的参数名、路径和前缀。目标变化时重新评估权限。真实路径被拒绝时直接停止，真实路径获准时仍保留别名上的显式审批要求。文件锁和检查点使用同一条已绑定的规范路径。取得文件锁后，执行器在创建检查点前和调用工具前分别[复核取消状态、目标路径和权限上下文](../../tools/executor/executor_execute_one.go)。没有检查点时只在调用前做这组复核。内置 `write` 和 `edit` 在实际发布新内容后[清除旧版本的读取凭据与行缓存](../../tools/execution/mutation_output.go)，包括发布成功后持久化检查报错的情况。内容未变时保留缓存。执行器不再按工具名额外清理。

[工具结果入库](../../agent/contextmgr/history.go)复用原始展示文本。会话记录按自身上限保留原文，证据的 `VisibleHash` 按模型实际收到的内容计算。超过预算时，只有通过存档授权并满足长度限制的预览才能替换原文。延期时仍须检查存档归属和授权。

本机五次微基准中，创建上下文管理器并加入一条带存档和执行回执的 12000 字节工具结果，单次分配中位数从 65857 字节（28 次）降至 28427 字节（16 次）。存档创建和工具执行均在测量范围之外。

```sh
go test -count=1 -run '^Test(ExecutorCacheFollowsPublishedFileChanges|ExecutorCheckpointsWriteBeforeMutation|DiffCanonicalInputStillHonorsPathDeny|DiffBindsSecondInputAcrossApproval|ApprovalRejectsFileTargetChangedWhileWaiting)$' ./tools/executor
go test -run '^TestArtifactEvidenceAtPreviewBoundary$' -bench '^BenchmarkArtifactAdmission$' -benchmem -benchtime=200ms -count=5 ./agent/contextmgr
go test -race -count=1 ./tools/core ./tools/executor ./agent/contextmgr/...
```

## Compose 记录来源和 TSV 重排

Compose 初始化时通过 QuickJS 函数参数传入调度函数、剩余调用次数查询函数和工具签名。提供表头并通过校验后，宿主再将表头传给 TSV 格式化函数。脚本通过 `tools` 访问这些能力。写入旧的 `__compose*` 全局变量不会改变预算或表头。

[单次调用和批量调用](../../tools/compose/tools.js)共用编码与调度入口。批量调用按原顺序返回每项的 `{output}` 或 `{error}`。单次调用只在回执自身带有 `error` 时抛错，空字符串仍是成功输出。

[具名脚本](../../tools/compose/vm.go)通过 QuickJS 的函数调用接口接收字符串，输入不参与源码拼接。内联代码没有参数。具名脚本省略输入时默认收到空字符串，但配置了 `input_pattern` 的脚本仍要求显式提供匹配的输入。脚本和输入各自的上限为 8192 字节。

[脚本调用和返回值解码](../../tools/compose/records.go)共享本次调用的来源列表。读取 `answer` 和 `record` 时，JavaScript getter 仍可调用工具，两个字段都成功读取后才能保存来源。普通脚本不跟踪记录来源。

[列重排](../../tools/compose/internal/table/table.go)在验证行宽后复用一行的列切片。保留重排前脱敏和保存前对最终内容的校验。临时对照覆盖 2700 组表头、行内容、换行符和行数组合，输出、行数和错误的汇总 SHA-256 前 12 位均为 `2aeeab40f0bd`。本机 12000 行三列重排基准每次分配由 12004 次降到 4 次，约从 1.07 MB 降到 0.49 MB。

重排现在逐行校验并直接写入内存缓冲。错误位置仍按原始行列报告，任何一行失败都不会返回半张表。临时对照覆盖 15120 组输入，输出、行数和错误的汇总 SHA-256 前 12 位均为 `30dcaca116da`。本机 12000 行三列的五次基准中位数，重排从 2.00 ms 降至 1.68 ms，单独校验从 0.64 ms 到 0.61 ms，仍为零分配。

[来源复查](../../tools/execution/record_sources.go)只合并请求路径、解析后路径和内容版本都相同的记录。路径别名和同一路径的不同版本分别保留。模拟同一来源重复出现 48 次，登记和复查的三次基准中位数从 335 µs 降至 24 µs，每次分配从 883 次降至 37 次。该基准不含脚本执行和最初的文件读取。

```sh
go test -count=1 -run 'TestCompose(NativeArgumentsAndBatch|NamedScript|ScriptConditions|TracksReadsDuringReturnDecoding|AnswerAndRecord|RecordHeader)$' ./agent
go test -bench '^Benchmark(OrderColumns|ValidateTSV|RepeatSource)$' -benchmem ./tools/compose/internal/table ./tools/execution
```

## 目标验收与续跑计数

[进程回执](../../protocol/tool_evidence.go)为目标验收、交付计数和重复查询提醒提供共同的成功条件。进程必须正常退出且退出码已知为零，排除仍在读取、无法读完、选中零项及结论矛盾的测试报告。普通命令可以没有测试元数据，交付统计只计明确通过的测试。目标验收仍须匹配指定命令和测试。指定验收命令要单独执行，同批被拦截的待办调用也会使这次验收失效。委托验收仍忽略清单记账。

[待办检查](../../agent/todo.go)优先处理同步失败。普通未完成项可以随 `GOAL NEXT` 或 `GOAL REVIEW` 交接，`GOAL DONE` 仍需检查。待办纠错和目标续跑分别计数。

[目标命令](../../internal/app/bot_goal.go)和菜单共用可用操作和参数要求。命令先修改私有副本，无效输入会保留待执行的续跑。宿主检查模式并保存变更后才会启动运行。

[进展与验收](../../internal/app/bot_goal_evidence.go)共用当前前台调用的回执。运行和调用标识都必须存在，运行、调用、工具和输入摘要都要匹配。子任务的回执不能推进父目标。新的测试失败可以提供进展，空轮询不计入进展。指定验收命令优先于委托验收，委托验收还要求报告正文和末行 `GOAL DONE`。审查后启动新的工作工具会撤销已通过的结论，后到的成功凭证需要重新审查。

[回归用例](../../internal/app/bot_goal_test.go)覆盖两种验收方式、缺失标识、标记冲突和工具事件顺序。成功凭证遇到 `GOAL REVIEW` 时保留人工复核，遇到 `GOAL NEXT` 时清除凭证并检查续跑条件。续跑仍受进展、次数和宿主提交结果约束。

[工具事件](../../agent/tools.go)携带启动或拦截调用在原批次中的位置，从零开始计数。[该字段](../../protocol/protocol.go)只供进程内同步观察者使用，不写入 JSON。同批工作工具被拦截时，无论先后，该批均不能通过验收。下一批单独检查仍可通过。指定验收命令与其他工具并行、委托验收中同批工作失败，也共用这一批次有效性判断。失败批次中匹配当前调用的回执仍可提供进展。

目标审查一次确定停止续跑的原因。达到次数上限时为 `budget_limited`，未达上限但已有续跑且没有新进展时为 `blocked`。两者均不再扣次数。收尾沿用该结论，执行失败等情况仍可暂停目标，迟到的原件保护问题仍可要求复核。

[目标审查](../../internal/app/bot_goal_review.go)判断是否需要继续。计数有两个时点，分别对应两种宿主。

- 同一轮内，[Agent](../../agent/turn.go)接受目标纠错且仍有工作步数时触发 `OnGoalRetry`。宿主此时才增加次数、重置进展并通知界面。只交付仍可验收。
- 跨轮调度时，当前轮正常结束后将次数与 `PendingFrom` 一起写入目标。中断、部分交付、检查点失败、后续回答覆盖或缺少运行标识均不消耗这次额度。[前台调度器](../../runtime/internal/foreground/run.go)启动前仍要复查会话、角色和目标。次数表示已批准的续跑，后续被用户撤销时也可能没有实际模型调用。

```sh
go test -count=1 -run 'Goal|Checklist|Todo|EmitStartCallbacksMarksBlockedCalls' ./agent ./internal/app
cd evals && python3 -m unittest discover -s tests -p 'test_goal*.py'
```

## 交付与恢复的调用边界

[请求准备](../../agent/delivery.go)决定当前请求能否继续工作。[回答审查](../../agent/turn.go)按待办、原件、目标的顺序检查。可重试时，前一项需要纠错就先返回。只交付时仍检查全部三项。只交付与最终摘要共用 Stop 决策，策略拒绝时保留原因并丢弃草稿。

脚本模型先调用一次工具，再进入只交付阶段。修改前，空回答、泄漏的工具调用文本和策略拒绝都触发了第 3 次模型调用。修改后，三种情况都止于第 2 次调用，工具只执行一次。前两种返回未完成错误，策略拒绝保留拦截原因。另用相同的未答复工具历史和充足预算验证，首次草稿被拒后，`ReceiptOnly` 结束，`ResumeWork` 仍能修订。

只交付时，Stop 钩子的建议不能触发重答，回答仍经过正常审查。[只补回执回归](../../agent/delivery_test.go)复用已有工具结果。目标验收要求继续验证时，运行状态为 `incomplete`，原始 JSON 作为聊天事件发送一次。模型调用一次，工具执行零次。

正常回答、预留交付、Stop 钩子结束、提醒次数耗尽和最终摘要共用[待办判断](../../agent/todo.go)。仍需执行的计划或两次纠错后仍需处理的同步失败，在收尾时标记为 `incomplete`。协调者等待后台任务时仍可正常结束进度回合。强制收尾不消耗待办纠错次数。JSON 用例验证状态与回答分开传递。重答时清除旧草稿的部分交付标记，保留纠错计数。

耗尽步数触发摘要时，[运行摘要](../../agent/loop.go)保留更具体的 `step_limit`。错误和取消仍优先。Stop 钩子收尾与最终摘要只识别目标交接标记，不调用目标验收回调或安排新工作。

```sh
go test -count=1 -run '^Test(ForcedCloseoutReportsUnfinishedChecklist|GoalCorrectionDiscardsPartialDraftStatus|ReservedDeliveryCannotReopenWork|DeliveryAdvisoryHintKeepsFinalAnswer|ReceiptAdvisoryHintStillReviewsGoal|DeliveryRecoveryAfterReload|RecoveryFormatStopsAtTurnBoundaries|RejectedDraftRetryDependsOnDeliveryMode)$' ./agent
```

## 后台任务通知和列表

[后台服务](../../runtime/internal/background/service.go)统一检查协调者、输入和执行者。已移交的输入由新宿主调度，本地仍有调用方等待时会阻止删除会话。跨窗口判断 Goal 能否续跑时，只在调度器仍持有会话时检查[持久化回执](../../runtime/internal/background/state/receipts.go)。排队中和已领取的输入计入活动，等待手动恢复的输入不计入。

任务结束后仍可能占用执行槽或正在发布事件。[领取通知](../../runtime/internal/scheduler/review.go)要等待资源释放，并核对原预算绑定。显式重试仅适用于交付失败且尚未结算的通知。[预算共享与释放](../../runtime/internal/background/coordinator.go)按同一预算下仍能消耗模型调用的执行者判断，覆盖不同计划。

[读取快照](../../runtime/internal/background/state/snapshot.go)时，若已有已通知标记，交付字段为空、领取中或失败时均按已交付处理。明确停止和未知状态保持原值。这条规则用于避免重新打开已结算的通知，无法证明客户端已收到回复。接管时若只有领取记录，仍须先检查会话再决定是否显式重试。

```sh
go test -exec="sh $PWD/scripts/test-home.sh" -run '^Test(LocalActivityKeepsTransferredWaitersOutOfDispatch|GoalBusyFollowsRemoteOwnerAndReceipt|ReviewRetryRequiresIdleAttemptAndOriginalBudget|ReadLegacyDeliveryFlags|RecoveredClaimRequiresExplicitReviewRetry)$' ./runtime/internal/background ./runtime/internal/background/state
```

[协调者模式](../../agent/mode/super_agent.md)统一说明何时结束回合以接收自动通知。[受理回执](../../internal/app/bot_background.go)保留计划、状态和工作区信息，每条新回执减少 101 字节。固定提示增加 53 字节。按一次模式提示和两条新回执计算，合计减少 149 个 UTF-8 字节。没有回执的请求多 53 字节，历史回执不改写。[脚本集成测试](../../runtime/standard/background_test.go)在同一会话的两次派发后分别检查模型请求中的结束回合指令只出现一次。

任务可能在首次执行前中断。[通知](../../runtime/internal/background/result/notice.go)提示仅在用户要求继续时核对授权和可恢复的已存上下文。只有本批新交付的中断会触发提示，每批最多一次。调度器、存档和恢复校验保持不变。

```sh
go test -count=1 -run '^Test(SuperAgentBackgroundRealBotAndAutomaticReview|InterruptedTaskReviewExplainsHowToContinueExistingTask|InterruptedNoticeDoesNotPromiseSavedContext|FollowUpGuidanceUsesOnlyCurrentResultsAndSurvivesBudget|DeliveryGuidanceFollowsCurrentPlan)$' ./runtime/standard ./runtime/internal/background ./runtime/internal/background/result
```

[回执](../../runtime/internal/background/state/evidence.go)负责从已保存的报告恢复证据计数。[组统计](../../protocol/task_evidence.go)统一计算通知和列表的任务数、交付状态与证据总数。任务列表只读取投影，依赖测试禁止它直接引用回执存储包。通知对选中结果和整组清单应用相同的会话、组和角色检查。选中结果仍计入整组统计，清单不重复列出。

[当前报告](../../protocol/task_evidence.go)仅在执行结束且本次提交已启动执行后可见。任务列表先清除当前行的旧报告字段，再统计和分页。历史尝试仍可查看。只读取存档的回归用例覆盖排队、等待依赖、运行、等待审批、等待答复、启动前阻塞和启动前中断。后两种状态原先会多算一次通过和一个文件，修复后两项均为零。

新写入的完整报告只保存明细，只有截断预览需要另存原报告的计数。旧快照无需迁移。完整报告与旧缓存计数冲突时，通知、后台任务查询和组统计均按完整报告计数。即使本次通知没有剩余正文额度，原报告中失败的检查仍计为失败。以上统计均为执行者自报，不能替代执行凭证。

[调度器](../../runtime/internal/scheduler/review.go)按首份可领取报告的计划和运行时预算实例选取同批报告，再应用每轮 16 份的上限。协调者无需二次筛选。回归用例让同一计划的 32 份报告交替使用两个预算，模拟领取从四轮（8、12、8、4）减至两轮（16、16）。该用例只测领取批次，未测模型耗时或成本。Todo 等待数与通知共用会话、组和角色检查，其他角色的活动任务仍参与全局空闲判断。

[交付恢复测试](../../runtime/internal/background/coordination_regression_test.go)从已领取、未确认的快照启动。只读窗口展示失败原因，磁盘仍保留原领取记录。接管会话后持久化失败状态，协调者自动调用 0 次，显式重试调用 1 次，原执行结果不变。缺少回执时无法确认回复是否已发布，重试前应先查看会话。新增用例在子进程中使用固定回复的 Runner。前台 Runtime 记录包含预期回复的 `EventRunDone` 后，在协调者返回并结算前以状态码 73 退出。两种场景共用恢复断言。测试无法确认客户端是否收到回复。

临时对照覆盖 2880 组任务状态、报告结论、预算、正文长度、完整性和重复次数组合。通知正文与剩余预算的汇总 SHA-256 前 12 位在改动前后均为 `c619995950ae`。预算耗尽后跳过报告序列化和复制，保留结论、证据计数与原尝试的读取引用。下方微基准仅测量新建通知并在零剩余预算下加入一份报告，本机每次分配从 10790 字节降至 592 字节，分配次数从 9 降至 4。

```sh
go test -count=1 -run '^Test(RecordedResumeExcludesArchivedReport|CompleteReportOverridesStaleCounts|SnapshotStoresCountsOnlyForClippedReports|BackgroundTasksReconcileSavedEvidence|TaskListOmitsArchivedEvidenceDuringExecution)$' ./runtime/internal/{taskview,background/result,background} ./tools/task
go test -count=1 -run 'Test(PublishedReviewCrashBeforeReceipt|RecoveredClaimRequiresExplicitReviewRetry|ReviewLimitAppliesWithinOneBudget|ReviewUsesSameScopeForResultsAndInventory|SkippedReviewLeavesBudgetForExactFit)$' ./runtime/internal/background ./runtime/internal/background/result
go test -run '^$' -bench '^BenchmarkExhaustedNotice$' -benchmem ./runtime/internal/background/result
```

## 任务活跃状态与验收计数

[任务事件入口](../../client/tui/tasks.go)统一处理后台事件转发、列表和看板刷新。后台审批和提问进入前台交互，后台执行状态不计入前台摘要。摘要复用[任务状态判断](../../protocol/background.go)，等待依赖计入排队，后续运行和交互更新可以生效。迟到的更新不能重新打开已结束任务，新启动事件或运行快照可以更新它。

[请求分组](../../runtime/internal/taskview/page.go)和[进度看板](../../client/tui/super_board.go)直接判断任务是否活跃，展示排序变化不再影响活跃计数。[组验收统计](../../protocol/task_evidence.go)与看板均将待领取和已领取的报告计入待验收。调度器仍区分这两种状态。投递失败保留在任务详情，已结束的组不会仅因投递失败常驻进度看板。

[任务分页](../../runtime/internal/taskview/page.go)只对快照的引用排序。有调度信息或实时变化的任务才需要合并出新记录。组验收统计在搜索和分页之前计算。每组占用第一个成员的位置，只为当前页的组生成摘要，统计时计入该组的所有成员。返回行和已解决事项的详情独立持有技能、依赖、报告文件和执行记录。搜索与展示使用相同的提示词前缀，最长 1,024 字节，保留 UTF-8 字符边界。

[本地基准](../../runtime/internal/taskview/project_test.go)使用 256 条已完成记录，每页返回 10 行。普通分页每次分配约从 210 KB 降到 40 KB，按请求分组时从 212 KB 降到 43 KB。基准仅测量记录合并和分页，不含磁盘读取和调度。

```sh
go test -run '^TestProjected' -bench '^BenchmarkProjectTaskPage$' -benchmem -benchtime=200ms -count=3 ./runtime/internal/taskview
go test -count=1 -run '^Test(TaskSummaryTracksDependencyWaitThroughCompletion|WorkerEventsForwardOnlyInteractions|SuperBoardKeepsOnlyActiveWorkAndOpenReviews|RequestReviewCountsMatchWorkerStates|BatchStopOnlyOfferedForUnfinishedSessionWork)$' ./client/tui ./runtime/internal/taskview
```

## TUI 任务订阅和历史回放

前台 `task` 结束时，[执行器](../../tools/executor/executor_batch.go)在 [ToolEvidence.Task](../../protocol/tool_evidence.go) 中记录子任务 ID、执行 ID、序号和首次终态。父工具调用 ID、执行者身份、结果交付错误各自保留。实时事件、会话原始记录和[批量报告](../../agent/task_batch.go)使用同一份结果。任务已完成但结果保存失败时，摘要保留完成状态，详情提示交付失败。模型看到的正文保留原有标记。

[实时摘要](../../client/tui/tasks.go)和[会话回放](../../runtime/standard/internal/viewmodel/messages.go)共用 [Runtime 的轮次选择、计数和错误详情规则](../../runtime/api/tasks.go)。续做排队时显示排队，上一轮的迟到事件不能结束新一轮。先前部分完成的详情保留。仅在回放缺少结构化结果的旧记录时按固定行头识别身份和状态。身份不明的记录分别计数，只有自由文本时显示未知。

[实时待办](../../client/tui/components/processing/todos.go)只根据收到的快照选择当前项，优先显示第一条阻塞任务，其次是进行中和待处理任务。标题和原因里的图标只作正文。子任务历史中的局部更新只显示最近一次成功回执的首行，工具详情保留原文。

[交接记录解析](../../client/tui/internal/transcript/handoff.go)从当前历史页末尾向前查找提交和回执。只在对应消息组内匹配非空调用 ID，跨页只接受紧邻下一条记录的缓存回执。未完成的轮次需要成功回执才能用提交摘要替换已保存结果。

在概览按 Enter 打开[执行过程](../../client/tui/internal/taskpanel/activity.go)，再按 Enter 查看选中的工具。当前页有交接时按 `?` 查看结果、拒绝原因或未确认草稿。交接不计入工具调用。第一次翻离概览所在页时保留原页及游标，返回时让仍在途的翻页请求失效。只有最新页能清理实时工具结果。

主会话和子任务使用[相同的行高和翻页规则](../../client/tui/components/process.go)，只格式化可见行。子任务按调用 ID 保持选中项，最多保留 2,048 次调用。阅读历史时，新调用首次到达就计数，缓存淘汰与重新渲染不会重复计数。轮询补上断流期间遗漏的调用。工具状态卡、执行过程和详情[共用结果优先级](../../client/tui/internal/taskpanel/inspector.go)。当前页的结果优先，其次是已保存的跨页结果、实时完成或拦截结果、进行中预览。最终输出为空也会覆盖预览。

[状态事件处理](../../client/tui/internal/taskpanel/stream.go)先检查事件时间，再为排队任务选择轮次。时间早于或等于当前快照的启动事件只推进回放游标。Runtime 和 TUI 都通过 [StartAttempt](../../runtime/api/tasks.go) 切换执行信息，清除旧轮次的排队原因、投递结果和报告。调度器随后补上属于新轮次的投递信息。实时状态或当前轮次改变时，旧列表请求失效，下一次轮询仍可接收新提交。

[订阅管理](../../client/tui/internal/taskpanel/subscription.go)在退出详情、删除任务、切换轮次和重连时取消旧订阅。跨会话归档保持只读。断流时保留回放游标并继续轮询。每帧合并工具和文字变化，纯文字更新只刷新概览中的输出。查看执行过程时文字暂存到返回概览。

```sh
go test -exec="sh '$PWD/scripts/test-home.sh'" -count=10 -shuffle=on -run '^TestTask(Observation|SummaryResumes|HistoryUses|DeliveryFailure)' ./agent ./client/tui ./runtime/standard/internal/viewmodel
go test -exec="sh '$PWD/scripts/test-home.sh'" -count=1 -race ./client/tui/...
go test -exec="sh '$PWD/scripts/test-home.sh'" -count=10 -shuffle=on -run '^Test(Task|QueuedTask|Activity|MainStream|Process|RejectedTask|Paused)' ./client/tui/...
go test -exec="sh '$PWD/scripts/test-home.sh'" -run '^$' -bench '^BenchmarkTaskActivity' -benchmem -count=5 ./client/tui/internal/taskpanel
```

## Policy 注册与状态隔离

[Hook 引擎](../../agent/policy/hooks.go)按注册顺序保存定义、版本和私有状态。每次评估只保留匹配当前检查点的注册记录引用。替换或卸载会使旧记录失效。执行前检查注册是否有效，写回前再次检查注册和会话，防止旧回调污染新状态。回调仍在锁外执行。

[工具事件](../../agent/policy/tools.go)共用字段映射。其他执行者的审计记录不能满足本地读写授权条件。

本地注册 32 个 Hook，五次微基准的单次分配中位数如下。模型请求前的回调直接返回，测量包含审计开销。

| 检查点 | 改动前 | 改动后 |
| --- | ---: | ---: |
| 工具执行前，无匹配 | 5336 B，10 次 | 384 B，5 次 |
| 模型请求前，匹配 1 个 | 8228 B，41 次 | 3278 B，37 次 |

```sh
go test -run '^$' -bench '^BenchmarkHookEvaluation$' -benchmem -count=5 -benchtime=200ms ./agent/policy
go test -race -count=1 ./agent/policy/... ./agent/decision ./agent/... ./tools/executor
```

## 会话与检查点索引

[保存会话](../../internal/app/bot_session.go)通过 [SnapshotIndex](../../session/checkpoint/checkpoint.go) 在同一次加锁期间读取轮次列表和已保留的最高编号。清理旧轮次或回滚后仍保留最高编号，避免重启后复用。活动会话取自当前检查点清单。[回滚](../../session/checkpoint/rewind.go)只清理目标会话的活动检查点。磁盘字段和清单校验规则保持不变。

只读加载时，严格递增的数字编号无需额外去重表。旧格式或乱序编号按原字符串去重，保留首次出现的顺序。下表为本地五次基准的中位耗时，只测内存索引加载。正常保留上限为 100 条，1000 条用于压力测试。两种规模在改动前后都只分配一次。

| 递增轮次 | 改动前 | 改动后 |
| --- | ---: | ---: |
| 100 | 16.34 µs | 2.11 µs |
| 1000 | 1245.59 µs | 20.32 µs |

```sh
go test -run '^Test(SnapshotIndexPreservesOrderAndReservedNumbers|RewindReservesTurnNumberAcrossRestart|RewindPreservesOtherActiveSession|RetryRecoveryAfterCheckpointReadFailure|DeleteFailureRetainsActiveCheckpoint|RotateMessageFailureKeepsPreviousAnchorActive)$' -bench '^BenchmarkActivateCheckpointView$' -benchmem -benchtime=200ms -count=5 ./session/checkpoint
go test -race -count=1 ./session/checkpoint ./session ./internal/app
```

## Runtime、Bot 与 Agent 的回调生命周期

[标准 Bot](../../internal/app/bot_run.go) 和 [Agent Runner](../../runtime/agentrunner/agentrunner.go) 共用 [HostOptions](../../agent/run_options.go)。[宿主接口](../../protocol/protocol.go)只定义一次。步骤事件单独传递，方便 Bot 在发布前补充目标进度。命令和压缩通知仍使用当前操作的宿主。

[Agent](../../agent/agent.go) 取得运行权后才安装回调，退出时先恢复回调再释放运行权。取消和拒绝并发运行都不能覆盖原有回调。只有实现 `RunTextResetter` 的宿主才能撤回已显示的文本并重发整理后的 JSON。只支持追加的宿主保留原始流，调用方仍获得整理后的返回值。

[运行入口](../../runtime/internal/foreground/control.go)在切换会话前校验输入。Goal 续跑和协调器任务在启动前申请会话写入权限，便于在认领工作前处理冲突。交互运行先识别本地命令。每次运行只申请一次，即使执行器没有返回清理回调。认领失败时立即释放，运行结束时先释放再发布结束事件。

[前台运行](../../runtime/internal/foreground/run.go)为命令和模型调用创建同一个[运行宿主](../../runtime/internal/runhost/host.go)。事件发布、后台任务提交和取消共用本次运行的许可。取消请求先取得许可，再读取当前会话。运行结束后保留的旧回调不能取消新会话中的同名任务。后台能力仅通过 `coordination.RunTasks` 提供，任务的会话和角色校验仍由调度器执行。

```sh
go test -count=10 -run '^Test(RunEventsShareLeaseAndIdentity|RunHostRejectsBackgroundCancellationAfterSessionSwitch|RunHostRejectsEventsAfterRunFinishes|BotSessionSwitchPublishesCompletePayload|ManagerCommandCanContinueToAgent|CancelDeadlineDefersTerminalUntilLeaseDrains|QueuedChildReleasesInteractionSlot|RetryBackgroundReviewDoesNotReplayWorker|BackgroundKeepsOriginOnSessionSwitch)$' ./runtime/internal/{runhost,foreground,background}
go test -count=10 -run '^Test(StreamResetCapabilityIsScopedToRun|CanceledRunRestoresOutputAndInteraction|RejectedRunDoesNotBindOrAbortOwner|CanceledCallbackRunNeverStarts|ReasonTextResponseStreamsAndClassifiesChat|ExplicitRunOptionsAreScoped|BindOutputRestoresPreviousCallbacks|BindInteractionRestoresPreviousCallbacks)$' ./runtime/agentrunner ./agent
go test -race -count=1 ./agent ./internal/app ./runtime/agentrunner ./runtime/standard ./runtime/internal/{runhost,foreground,background,runcontrol} ./protocol
```

## ACP、Headless 与 HTTP 事件

三个宿主使用同一套[事件载荷校验](../../runtime/internal/core/event_payload.go)和[生命周期测试场景](../../internal/testutil/eventcontract/scenarios.go)。ACP 只为已知工具事件和审批请求分配调用 ID。HTTP 在写入 SSE 游标前校验已知事件。Headless 握手保留原有能力名称和顺序，管理请求只匹配可调用方法。

[Headless 后台事件](../../adapter/headless/background_interactions.go)在绑定协调回调和转发审批或提问时共用会话内任务匹配。协调回调仍需匹配宿主记录的运行与计划，交互仍需匹配任务和给定的尝试 ID。中断操作直接传入运行 ID 与来源。读取出错时，即使返回了部分匹配记录也不转发事件，切换会话时则返回读取错误。[回归测试](../../adapter/headless/background_interactions_test.go)覆盖同 ID 跨会话、过期尝试和部分读取失败。

Headless 直接校验工具输入是否为 JSON 对象，保留大整数并复制独立字节。输入缺失时可使用旧版参数摘要，非对象或无效输入仍返回 `{}`。本地五次微基准中，处理含 8192 字节正文的工具参数，单次分配中位数从 19486 字节（10 次）降至 9482 字节（1 次），耗时从 19.29 µs 降至 8.86 µs。测量不含传输和模型执行。

```sh
go test -run '^Test(FutureToolEventDoesNotChangeInvocation|SSEValidatesBeforeWriting|SSELifecycleContract|TurnUpdatesCanonicalTextContract|SharedLifecycleContract|ToolInputObjectProjection|ManagementBusySteerAndShutdown|CapabilitiesAreNotControlMethods|ManagementCapabilitiesMatchIndividualServices)$' -bench '^BenchmarkToolInputProjection$' -benchmem -benchtime=200ms -count=5 ./adapter/headless ./adapter/acp ./adapter/http
go test -race -count=1 ./adapter/acp ./adapter/headless ./adapter/http ./runtime/internal/core ./runtime/integration
```

## 回归验证

2026-12-14 工作区复评中，表内 16 个代表用例各执行 10 次，160 次均通过。全量 Go 测试通过 138 个包，按顶层测试统计 4888 项通过、12 项跳过。另有 24 个包通过竞态检测。这里验证的是程序行为，真实模型派发与交付的对照结果见本页开头。

```sh
go test -count=1 ./...
go test -race -count=1 ./agent/subagent/... ./agent ./internal/app ./agent/contextmgr/... ./client/tui/... \
  ./runtime/internal/background ./runtime/internal/runhost ./runtime/internal/foreground ./runtime/internal/taskview \
  ./tools/executor ./agent/budget ./agent/policy ./session ./session/checkpoint \
  ./adapter/acp ./adapter/headless ./adapter/http ./runtime/integration
go vet ./...
git diff --check
```

[依赖测试](../../internal/architecture/dependencies_test.go)随全量测试执行。调整模型可见协议、提示、预算或调度行为时，另用相同模型配置、工具权限、预算和独立工作区重复运行 [harness](../../evals/suites/harness.json)、[delivery](../../evals/suites/delivery.json) 或 [super-agent-mixed](../../evals/suites/super-agent-mixed.json) 的相关用例。逐题比较最终交付、明确委派是否执行、证据是否完整、无效调用、模型调用次数和 Token 消耗。记录失败尝试和运行编号。单次样本只能说明该次表现。
