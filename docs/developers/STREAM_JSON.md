# Headless 双向协议 v2

[English](STREAM_JSON.en.md)

从项目目录启动 `nekocode-tui --headless`。stdout 每行一个 `nekocode-headless/2` JSON 对象，诊断写 stderr。`--resume SESSION_ID` 在读取输入前绑定会话，宿主先核对 `system/session_bound`。`--include-partial-messages` 开启增量预览。[命令行与宿主示例](../../adapter/headless/README.md)

## 初始化与能力发现

```json
{"type":"control_request","request_id":"init-1","request":{"subtype":"initialize","protocol_version":"nekocode-headless/2"}}
```

`initialize` 可省略，使用时须在首条 user 前，只能成功一次。control 请求按 `request_id` 关联，成功数据在 `response.response`，错误在 `response.error`。读取返回的 `capabilities` 和 `server`，未知方法返回错误。`text` 等功能标记不能作为方法调用。

| 控制方法 | 参数与约束 |
| --- | --- |
| `tasks.list` | `kind` 传 `worker` 或 `shell`，`offset` 从 0 开始，`limit` 默认 25、最大 100。当前会话在运行期间及结束后均可查询。 |
| `tasks.cancel` | 传当前 `session_id` 和列表中的 `task_id`（如 `worker:abc`、`shell:abc`）。只用于后台子任务或受管进程。收到停止请求后，再查列表确认终态。 |
| `server.info`、`context.snapshot` | 服务器元数据，或上下文、会话 ID 及活动运行绑定。运行中可查。 |
| `observe.overview`、`observe.runs`、`observe.run` | 聚合视图、按 limit/state/source 筛选的运行列表、按 run_id 取详情。[观测字段](RUNTIME_HTTP_API.zh-CN.md) |
| `models.list`、`model.set`、`permissions.set` | 列模型；空闲时用 model 或 full_access 设置当前会话。 |
| `mode.set` | 空闲时传当前 session_id 和 mode，返回更新后的工作模式。可选项见 server.info 的 interaction_mode.options。单次 /plan 通过 system/init 的 one_shot_mode 标记，不改变会话选择。 |
| `session.rename` | 空闲时传入 session_id 和 name 修改已保存会话的名称，不切换会话。最多 80 个字符，空字符串清除名称。 |
| `sessions.list`、`session.new`、`session.resume`、`session.delete` | 列表或空闲时变更会话，恢复和删除传 session_id。禁止删除当前会话。绑定变化发 `system/session_changed`。 |
| `session.history`、`extensions.list` | 空闲时分页读历史（offset 从 0 开始，limit 默认 100，最大 1000）；扩展只返回摘要。 |
| `workspace.checkpoints`、`workspace.rewind` | 空闲时列检查点或用 checkpoint_id 回退。 |
| `run.steer`、`interrupt`、`shutdown` | 运行中以 text 追加；interrupt 可传 cancel_queued；shutdown 选择 drain 或 cancel。 |

请求 `context.snapshot` 时可传 `include_background: true`。读取成功时，`background_task_count` 和 `background_settlement` 来自同一快照。后者取值为 `pending`、`delivery_failed` 或 `settled`。字段缺失表示未知，后台处理结束不代表任务通过验收。

## 子任务工作树

从能力列表确认方法可用后，在空闲时调用 `worktrees.list`，可传 `all: true` 跨会话查询。用列表中的原始任务 ID 调用 `worktrees.diff`、`worktrees.apply`、`worktrees.verify` 和 `worktrees.remove`。传入所属的当前 `session_id` 和 `task_id`。分页的 `cursor`、应用时必需的 `patch_id` 或显式丢弃开关 `discard` 均放在 `request` 中。[结果字段和保护措施](RUNTIME_HTTP_API.zh-CN.md#子任务工作树) 与 HTTP 一致。

空闲时调用 `worktrees.prune` 预览当前仓库的孤立副本。传 `execute: true` 复查并移除符合条件的副本，或在审查后传 `discard_target: "session/task"` 永久丢弃一个指定副本。请逐项检查返回状态。

```json
{"type":"control_request","request_id":"wt-1","request":{"subtype":"worktrees.list"}}
{"type":"control_request","request_id":"wt-2","request":{"subtype":"worktrees.diff","session_id":"parent","task_id":"child"}}
```

## 输入与终态

```json
{"type":"user","uuid":"u1","message":{"role":"user","content":"Describe this project"}}
```

单连接独占 Runtime，输入按 FIFO 排队。UUID 省略时自动生成，同连接重复 UUID 返回 `system/input_duplicate`。`system/input_queued.accepted_uuid` 关联输入；拒绝的输入返回非致命错误且没有 result。content 可为字符串或文本、[图片部件](IMAGE_ATTACHMENTS.md)数组。

已启动轮次以 `system/init` 开始，关联 `run_id` 和 `user_message_uuid`，清理后发一条 `result`。增量用于预览，按 `message.id` 用完整 assistant 消息替换，空文本可撤回旧块。`tool_use` 与 `tool_result` 按本轮唯一 wire ID 配对，拒绝和中断也结算。子任务输出按 `nekocode_subagent_id` 或子任务帧独立显示。

`result.subtype` 有 `success`、`error_during_execution`、`error_cancelled`、`error_step_limit`、`error_token_limit`、`error_incomplete`、`error_call_budget`。分别读取 `result` 正文、`is_error`、`errors` 和 `stop_reason`，部分结果可能有正文。`nekocode_usage` 为运行指标，`step_count` 缺失表示未知。[一次性 JSON Schema 与退出码](../users/integrations/CONNECTION_GUIDE.md)

`system/nekocode_event` 的 `event_type`、`payload` 传递运行阶段、工具预览、待办和子任务状态。`subagent` 帧的 `event` 为 `text_delta`、`reasoning_delta` 或 `message`，按 `subagent_id` 和运行关联。完整非空 message 替换本次文本预览；纯工具或思考步骤可能没有 message。自动协调轮次以 `init.nekocode_source.kind=task_completion` 标识，`user_message_uuid` 使用协调轮的 run ID。[后台调度](INTERACTION_MODES.md)

## 审批、提问与关闭

```json
{"type":"control_request","request_id":"nc-1","request":{"subtype":"can_use_tool","tool_name":"shell","tool_use_id":"tool-1","input":{"command":"go test ./..."}}}
{"type":"control_response","response":{"subtype":"success","request_id":"nc-1","response":{"behavior":"allow"}}}
```

`allow` 或 `deny` 仅处理本次审批。展示 `nekocode_approval`；不能修改工具参数或写入权限规则。`nekocode_question` 的回复按问题顺序提供二维 `answers` 或 `{"rejected":true}`。`control_cancel_request` 作废请求，迟到或重复回复忽略。绑定会话的后台交互可在前台结束后到达，使用 `nekocode_subagent_id`、`nekocode_run_id` 关联。

保持 stdin 打开才能交互。EOF 排空已受理输入，拒绝待答和后续交互。drain 停止新输入并继续接受回复；cancel 取消运行和排队工作。中断 ACK 后仍需读取已启动轮次的 result，排队时取消的输入没有 result。遇到输出失败或可靠订阅中断时处理进程退出。

## 预算与限额

可选的 `initialize.run_token_limit` 是每次运行和每个子任务尝试的正整数额度。输入、输出、重试、压缩、识图和收尾按实际调用累计。发送前估算输入（含工具定义），估算值达到或超过剩余额度时拒绝请求，不扣调用次数。**已获准的请求可能超额**，实际用量取决于输出长度、并发请求和服务商计量。该值不限制整个连接的总费用。跨窗口恢复排队请求时保留原上限，恢复方的上限更低时采用较低值。

启用后查看 `token_budget` 中的 `limit`、`used`、`source`、`estimated`（已计入的估算用量）及 `overage`。缺少用量时按请求与输出估算。因额度不足停止时主任务返回 `error_token_limit`，`stop_reason` 为 `token_limit`，子任务可返回部分交付。

当本轮有待办更新或协调通知时，结果帧可包含 `todos`。`open`、`blocked`、`cancelled` 分别统计未结束、受阻、已取消的条目，`sync_failed` 表示同步失败。零值省略。部分交付或清单同步失败时可能附上待办说明，合法 JSON 保持原样。

可选 `initialize.model_call_budget` 为 1–1000000，覆盖该连接的主任务、子任务、压缩、识图和协调请求，发出前计数，失败、重试也占用。最多为不同 attempt 的交接预留 8 次、协调预留 4 次，小预算按比例缩减。额度耗尽保留已受理工作。`execution_budget` 可查余额。`parallel_step_sharing` 为可选的并行步数分配。

设置调用预算后，还可用 `initialize.external_token_limit` 告知主 Agent 宿主对整个连接执行的 token 上限。工具返回且当前计划没有待处理的子任务或报告时，主 Agent 按自己上次请求的输入和输出用量估算剩余轮次。如果余额预计不足以再调用一次工具并回复，就直接根据已有证据回复，说明未完成项。余额只计入已上报的用量，宿主仍负责执行上限。

单帧约 8 MiB，连续 assistant 聚合块限 4 MiB。ID 限 256 字节。排队最多 32 轮、16 MiB；连接最多保留 10000 个输入 ID。输出队列限 128 帧、16 MiB，超限终止连接。Go 宿主 `headless.Serve` 独占 Backend 与可关闭流，Close 必须解除阻塞读写。[集成示例](../../adapter/headless/README.md)
