# Headless 双向协议 v3

[English](STREAM_JSON.en.md)

从项目目录启动 `nekocode-headless` 或 `nekocode-tui --headless`。stdout 每行一个 `nekocode-headless/3` JSON 对象，诊断写 stderr。`--resume SESSION_ID` 在读输入前绑定会话（先核对 `system/session_bound`）；`--include-partial-messages` 开启 `delta` 增量预览。[接入指南与示例](../../adapter/headless/README.md)

## 控制信封与方法

请求与响应共用对称扁平信封，按 `request_id` 关联；所有方法按各自参数严格解码（拒绝未知字段），无参可省略 `params`：

```json
{"type":"control_request","request_id":"init-1","method":"initialize","params":{"protocol_version":"nekocode-headless/3"}}
{"type":"control_response","request_id":"init-1","ok":true,"result":{"protocol_version":"nekocode-headless/3","version":"...","cwd":"/path","session_id":"...","model":{"provider":"openai","model":"..."},"permission_mode":"manual","methods":["server.info","model.set","interrupt","shutdown"]}}
{"type":"control_response","request_id":"bad-1","ok":false,"error":"unsupported method","error_code":"..."}
```

`initialize` 可省略；使用时须在首条 `user` 前且仅能成功一次。`initialize` 与 `server.info` 返回同一份扁平元数据（含 `protocol_version`、`version`、`cwd`、`session_id`、`model`、`permission_mode`、`methods` 及可选的 `interaction_mode`、`tools`、`commands`、`run_token_limit`、`execution_budget`）。可调用方法以 `methods` 为准。

| 方法 | 参数与约束 |
| --- | --- |
| `server.info`、`context.snapshot` | 元数据或上下文快照（运行中可查）。`context.snapshot` 可传 `include_background: true` 一并返回 `background_task_count`、`background_settlement`（`pending` / `delivery_failed` / `settled`）及可选 `background_role_mismatch`；运行中附带 `run_id`/`input_id`。 |
| `observe.overview`、`observe.runs`、`observe.run` | 运行观测（运行中可查）：总览、按 `limit`/`state`/`source` 筛选列表、按 `run_id` 取详情。[字段说明](RUNTIME_HTTP_API.zh-CN.md) |
| `models.list`、`model.set`、`permissions.set` | 列模型；空闲时切模型/思考强度（`model` / `reasoning_effort` 至少一项）或设置 `full_access`。`model`: 省略不变、`""` 恢复配置默认；`reasoning_effort`: 省略不变、`""` 恢复目标模型配置默认、`"auto"` 显式自动。 |
| `mode.set` | 空闲时传当前 `session_id` 和 `mode`（可选项见 `server.info.interaction_mode.options`）。单次 `/plan` 仅设 `system/init.one_shot_mode`。 |
| `sessions.list`、`session.new`、`session.resume`、`session.rename`、`session.delete`、`session.history` | 列会话或空闲时变更/读分页历史（`offset`≥0，`limit` 默认 100 最大 1000）。`rename` 最多 80 字符、`""` 清除名称；禁止删除当前会话；绑定变更发 `system/session_changed`。 |
| `extensions.list`、`workspace.checkpoints`、`workspace.rewind` | 扩展摘要；空闲时列检查点或按 `checkpoint_id` 回退。 |
| `tasks.list`、`tasks.cancel`、`interactions.pending` | 查后台 `worker`/`shell`（`offset`≥0，`limit` 1..100，`worker` 支持 `group_id`/`attention_only`）；传 `session_id` + `task_id`（`worker:...`/`shell:...`）取消；查当前待答审批/提问。 |
| `worktrees.{list,diff,apply,verify,remove,prune}` | 空闲时管理子任务工作树：传当前 `session_id`、`task_id` 及可选 `all`/`cursor`/`patch_id`/`discard`；`prune` 支持预览、`execute: true` 或 `discard_target: "session/task"`。[字段与保护](RUNTIME_HTTP_API.zh-CN.md#子任务工作树) |
| `run.steer`、`interrupt`、`shutdown` | 运行中以 `text` 追加；`interrupt` 可传 `cancel_queued`；`shutdown` 传 `mode: "drain" \| "cancel"`。响应返回 `queued_input_ids` / `cancelled_input_ids`。 |

## 输入与输出流

```json
{"type":"user","id":"u1","content":"Describe this project"}
{"type":"user","id":"u2","content":[{"type":"text","text":"Describe this image"},{"type":"image","path":"uploads/shot.jpg"}]}
```

单连接独占 Runtime，输入按 FIFO 排队。`id` 省略时服务端生成，重复 `id` 发 `system/input_duplicate`；所有输入生命周期帧、轮次流帧与 `result` 统一用 `input_id` 关联。拒绝的输入回非致命 `system/error` 且无 `result`。`content` 为字符串或 `text`/[`image`](IMAGE_ATTACHMENTS.md) 块数组；提供 `session_id` 时须与当前会话一致。

| 帧 `type` | 关键字段与语义 |
| --- | --- |
| `system` | `init`（每轮轻量头：`protocol_version`、`session_id`、`run_id`、`input_id`、`model`、`permission_mode`、可选 `one_shot_mode`/`source`）；`session_bound`；`session_changed`；`input_queued`；`input_duplicate`；`input_accepted`；`message`（`text`）；`error`（`error`、可选 `error_code`/`fatal`/`input_id`）。 |
| `delta` | 仅 `--include-partial-messages`：`message_id`、`kind`（`text`/`thinking`）、增量 `text`。 |
| `assistant` | `message_id`、`kind`（`text`/`thinking`）、完整 `text`（按 `message_id` 替换预览，空文本撤回）。 |
| `tool_use` | `id`（本轮唯一）、`name`、`input`（结构化对象）、可选 `subagent_id`。 |
| `tool_result` | `tool_use_id`、`content`、`is_error`、可选 `subagent_id`、`evidence`、`non_execution`（拒绝/中断也配对结算）。 |
| `event` | `event`（`phase_changed`、`context_updated`、`todos_updated`、`tool_preview`、`subagent_started`/`ended`）+ `payload`（`context_updated` 直接为 `ContextSnapshot`）。 |
| `subagent` | `subagent_id`、`event`（`text_delta`/`reasoning_delta`/`message`）、`text`。 |
| `result` | 每轮一条：`ok`（`stop_reason == "completed"`）、`stop_reason`（`completed` / `cancelled` / `step_limit` / `token_limit` / `call_budget` / `incomplete` / `output_validation` / `execution_error`）、`result`、可选 `error`、`duration_ms`、`step_count`、`usage`、`permission_denials`、`todos`、`token_budget`、`execution_budget`、`delivery`、`evidence_incomplete`、`structured_output`。[一次性模式与退出码](../users/integrations/CONNECTION_GUIDE.md) |

后台自动协调轮次以 `system/init.source.kind = "task_completion"` 标识，`input_id` 取协调轮 `run_id`。[后台调度](INTERACTION_MODES.md)

## 审批、提问与关闭

```json
{"type":"control_request","request_id":"nc-1","method":"approval","params":{"tool_name":"shell","tool_use_id":"tool-1","input":{"command":"go test ./..."}}}
{"type":"control_response","request_id":"nc-1","ok":true,"result":{"behavior":"allow"}}
```

- `approval` 仅接受 `{"behavior":"allow"|"deny"}`（严格解码，不支持改参或落权限规则）；展示 `params.approval`。
- `question` 回复 `{"answers":[[...]]}` 或 `{"rejected":true}`。
- 服务端通过 `{"type":"control_cancel","request_id":"nc-1"}` 作废待答请求，迟到或重复回复忽略。后台交互通过 `params.subagent_id`、`params.run_id` 关联。
- 保持 stdin 打开以支持交互；EOF 排空已受理输入并拒绝待答交互。中断 ACK 后须继续读到已启动轮次的 `result`。

## 预算与限额

- `initialize` 可选参数：`run_token_limit`（正整数，按单轮/单次子任务尝试累计，发送前按估算拦截，已获准请求仍可能超额，超限报 `stop_reason: "token_limit"`，明细见 `token_budget`）；`model_call_budget`（1–1000000，连接级调用预算，为交接/协调预留配额，余额见 `execution_budget`）；`parallel_step_sharing` 与 `external_token_limit`（须配合 `model_call_budget`）。
- 协议硬限：单帧约 8 MiB，连续 assistant 块限 4 MiB；ID 限 256 字节；输入队列限 32 轮 / 16 MiB，单连接最多 10000 个输入 ID；输出队列限 128 帧 / 16 MiB（溢出终止连接）。
