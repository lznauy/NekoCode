# 架构维护基线

[English](ARCHITECTURE_BASELINE.en.md) · [架构总览](ARCHITECTURE.md) · [状态所有权](ARCHITECTURE_BOUNDARIES.md)

本文记录各核心模块的维护边界、必须长期守住的架构不变量，以及对应回归命令。历史协议对比与实测数据见 [evals/docs/architecture-comparison.md](../../evals/docs/architecture-comparison.md) 与 [evals/docs/plan-overlap.md](../../evals/docs/plan-overlap.md)。

## 模块维护边界

| 模块 | 代码入口 | 必须守住的不变量 |
| --- | --- | --- |
| Super Agent 与 Todo | [agent/todo.go](../../agent/todo.go)、[super_agent.md](../../agent/mode/super_agent.md) | 清单更新与等待判断按 `plan_id` 隔离，禁止跨计划改写或借用其他计划的活动任务触发等待；顺序计划每次最多新增一个完成项。 |
| Subagent Handoff | [agent/subagent/internal/handoff/](../../agent/subagent/internal/handoff/) | 工具定义、解码和局部纠错共用同一 schema；局部纠错只允许补齐被拒字段，不得改写已验证证据或突破 32 项 / 32 KiB 上限。 |
| Evidence | [protocol/task_evidence.go](../../protocol/task_evidence.go) | 完整报告决定检查计数，仅在预览截断时另存统计总数；模型可见 `plan_id` 与传输层 `group_id` 保持一致。 |
| Agent 交付与恢复 | [agent/delivery_recovery.go](../../agent/delivery_recovery.go) | 强制收尾不得重新开启模型调用或普通工具；流式回复与结构化格式校验分离，连续中断不得错用其他请求的格式。 |
| Goal 验收 | [internal/app/bot_goal_review.go](../../internal/app/bot_goal_review.go) | 过期回执、同批失败、选中零项测试或未完整读取的结果均不得判为成功；验收凭证必须匹配当前执行。 |
| 后台任务调度 | [runtime/internal/background/](../../runtime/internal/background/) | 调度器按 `(session, plan_id)` 公平分配并发槽；结果落盘（`background-results/`，单份限 8 MiB）与通知投递状态独立，崩溃恢复不自动重放已提交执行。 |
| Context Manager | [agent/contextmgr/](../../agent/contextmgr/) | 前缀指纹、分批压缩与摘要预留保持一致；压缩前先备份清单与活动消息槽，失败可原子回滚且保留 `transcript.jsonl`。 |
| Model Budget | [agent/budget/](../../agent/budget/) | 上下文窗口、调用次数与 Token 余额独立约束；普通调用不得挤占协调者与交接预留额度。 |
| Tool Runtime | [tools/executor/](../../tools/executor/) | 锁、权限、沙箱与检查点均基于已授权目标路径；`BindInteractionMode` 退出时必须恢复原策略。 |
| Compose | [tools/compose/](../../tools/compose/) | 脚本接收原始输入，保留脚本内纠错和保存前校验，记录来源与截断预览可独立于 JS 引擎测试。 |
| TUI 视图与面板 | [client/tui/internal/taskpanel/](../../client/tui/internal/taskpanel/)、[commandpanel/](../../client/tui/internal/commandpanel/) | Runtime 决定当前执行与历史报告；迟到预览或旧面板回调不得覆盖已完成结果或已切换会话。 |
| Policy / Decision | [agent/policy/](../../agent/policy/) | Hook 执行前查注册、写回时查会话与注册，卸载后失效回调必须跳过。 |
| Session / Checkpoint | [session/](../../session/)、[session/checkpoint/](../../session/checkpoint/) | 轮次与检查点编号同锁递增，回退与重启后编号不得复用。 |
| Runtime / Bot / Agent | [runtime/internal/runhost/](../../runtime/internal/runhost/) | 命令与模型调用共用 RunHost 生命周期；运行结束后旧宿主不得再发事件或取消新会话任务。 |
| ACP / Headless / HTTP | [adapter/](../../adapter/)、[runtime/capabilities.go](../../runtime/capabilities.go) | 共用事件载荷校验，各自保留协议标识、能力协商与 SSE 游标语义。 |

## 重构与拆包原则

1. **按重复决策而非文件行数拆分**：先定位同一业务规则被多处重复判断或导致联动修改的位置，优先在同包内按职责分文件；仅当规则可脱离父对象独立测试时再提取 `internal/` 子包。
2. **禁止按分支数删减安全与恢复保障**：Session、Checkpoint、Worktree、沙箱与权限检查均有独立故障场景，重构后外部行为、持久化格式与错误回执须保持等价。
3. **单一事实源**：新增抽象前需明确现有重复决策及其删除位置；仅增加转发层或再存一份相同状态的改动应撤回。

## 回归验证

在仓库根目录使用隔离 `HOME` 运行核心校验，避免污染个人会话目录：

```sh
go test -count=1 -exec="sh $PWD/scripts/test-home.sh" ./internal/architecture
go vet ./...
go test -exec="sh $PWD/scripts/test-home.sh" ./...
go test -race -exec="sh $PWD/scripts/test-home.sh" ./agent/... ./runtime/... ./internal/app/... ./client/tui/... ./tools/executor ./session/...
```
