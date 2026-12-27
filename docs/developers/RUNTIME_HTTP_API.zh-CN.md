# Runtime HTTP API

[English](RUNTIME_HTTP_API.md)

## 启动与认证

从项目启动 daemon，默认监听 `127.0.0.1:8765`，读取与 TUI 相同的模型配置。`-addr` 设置监听地址，`NEKOCODE_DAEMON_TOKEN` 或 `-token` 为除 `/health` 外的管理接口启用 Bearer 认证。[A2A 服务](A2A.md) 需另加 `-a2a`。

```bash
NEKOCODE_DAEMON_TOKEN=replace-me go run ./cmd/daemon -addr 127.0.0.1:8765
```

`-cors` 或 `NEKOCODE_DAEMON_CORS` 接受逗号分隔的来源或 `*`，只开放跨域 GET 和预检。浏览器显式传 token；无法设置请求头的 GET 客户端可用 `?token=`。

每次启动用 `NEKOCODE_CONNECTORS` 指定逗号分隔的 IM 渠道，省略时不启动，`none` 显式关闭。首次启动按需设置下列变量。保持服务用户 HOME 稳定以恢复配对，更换飞书 App ID 或企业微信 Bot ID 需重新配对。[配对流程](../users/integrations/CONNECTION_GUIDE.md)

```text
NEKOCODE_FEISHU_APP_ID=cli_xxx
NEKOCODE_FEISHU_APP_SECRET=xxx
NEKOCODE_TELEGRAM_BOT_TOKEN=123456:xxx
NEKOCODE_QQBOT_APP_ID=xxx
NEKOCODE_QQBOT_APP_SECRET=xxx
NEKOCODE_QQBOT_SANDBOX=false
NEKOCODE_WECOM_BOT_ID=xxx
NEKOCODE_WECOM_BOT_SECRET=xxx
```

## 接口

请求须为单个 JSON 值，不接受未知字段。请求体限 1 MiB，超出返回 413；追加后台指示限 16 KiB。错误带稳定 `code`。先查 `/capabilities`，可选能力缺失返回 501。命令菜单、上下文、记忆、会话列表和消息各自检查对应能力。

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/health` | 进程健康与协议版本 |
| GET | `/status` | 运行时状态与活动运行 |
| GET | `/capabilities` | 可选能力清单 |
| GET | `/observe/overview` | 聚合观测快照 |
| GET | `/observe/runs` | 按 state、source、limit 筛选运行 |
| GET | `/observe/runs/{runID}` | 单次运行的工具名称、状态和耗时 |
| GET | `/observe/metrics` | Prometheus 文本指标 |
| GET | `/observe/models` | 可选模型和活动模型 |
| GET | `/observe/tools` | 工具目录（仅名称） |
| GET | `/observe/sources` | 可筛选的输入来源 |
| POST | `/input` | 启动运行 |
| GET | `/events?run_id=&after=&replay=1` | 订阅运行时事件 |
| GET | `/runs?limit=50` | 近期运行快照 |
| GET | `/runs/current` | 最新运行快照 |
| GET | `/runs/{runID}` | 指定运行快照 |
| POST | `/runs/{runID}/abort` | 取消活动运行 |
| POST | `/approvals/{approvalID}` | 处理审批 |
| POST | `/questions/{questionID}` | 回答或拒绝提问 |
| GET | `/connect` | 连接器状态 |
| POST | `/connect/{name}` | 配置或启动连接器 |
| POST | `/disconnect/{name}` | 停止连接器 |
| GET | `/model` | 活动服务与模型 |
| GET | `/mode` | 所选模式和可选定义 |
| POST | `/mode` | 空闲时切换会话模式 |
| GET | `/commands` | 由 / 和 $ 根菜单生成的命令列表 |
| GET | `/commands/menu?input=/model` | 解析客户端通用菜单 |
| GET | `/metrics` | 最近运行指标 |
| GET | `/context` | 上下文快照 |
| GET | `/memory?scope=project` | 项目记忆 |
| GET | `/sessions` | 会话列表 |
| GET | `/sessions/current/messages` | 当前会话消息 |

## 提交、交互与事件

`POST /input` 接受以下对象，成功返回 202 和 `run_id`。准入至多 30 秒，取消返回 408，超时返回 504。接受后断开 HTTP 连接不会停止运行。`source.kind` 只标记来源，默认 `http`。[图片输入](IMAGE_ATTACHMENTS.md)

```json
{
  "text": "hello",
  "source": {"kind": "http", "id": "client-1"},
  "sender": {"id": "user-1"}
}
```

审批回复 `{"allowed":true,"remember":false}`，问题回复 `{"answers":[["choice-a"]],"rejected":false}`。审批的 `args` 是工具原始参数，`approval` 提供原因、能力、作用域、工作区和可写路径。连接器命令可传 `{"args":["status"]}`。

SSE 的 `id` 单调递增，`replay=1` 先重放保留历史，重连取 `after` 和 `Last-Event-ID` 中较大的有效游标。按 `run_id` 区分事件。已知事件的载荷未通过运行时校验时，服务端会在发送该事件及其 ID 之前关闭事件流。未知事件类型仍可透传。`GET /mode` 返回 `selected`、`options`；具备 `interaction_modes` 时可 POST `{"mode":"plan"}`。运行或等待交互时返回 409；运行保留受理时的模式快照。

```text
id: evt_12
event: run_done
data: {"version":"2.0","id":"evt_12","sequence":12,"run_id":"run_1","type":"run_done","payload":{"output":"done"}}
```

## 只读观测

启用录制时，启动索引最近最多 100 份日志。`/observe/runs` 先筛选再按 `limit` 截取（最大 1000）。`overview.window="retained"` 统计保留窗口；`*_window` 为 gauge。`Metrics.turn*` 只描述最近一轮。逐轮 token 使用 Headless `result.nekocode_usage` 或调用日志。

只读视图省略工具参数、输出和运行错误正文，待办只给数量。子任务摘要可能含自由文本。运行状态为 `idle/running/waiting/done/failed/cancelled`。`context_updated` 只在快照变化时实时发送，不录制。[Headless 对应控制方法](STREAM_JSON.md)

## 子任务工作树

通过 `GET /capabilities` 确认 `worktrees: true`。前台空闲时调用，直接返回 JSON，无需启动模型或订阅事件。用列表中的原始 `task_id` 替换 `{id}`。单项操作必须附加 `?session_id=<当前会话>`。会话不匹配、工作树正在使用或补丁冲突时返回 409。API 会先检查整份补丁，预检发现冲突时不写入任何文件。未提供能力的宿主返回 501。

| 方法 | 路径 | 请求与结果 |
| --- | --- | --- |
| GET | `/worktrees` | 返回当前会话的 `session_id` 和 `items`。加 `?all=1` 跨会话查看归属、Git 登记和变更状态。 |
| GET | `/worktrees/{id}/diff` | 审查 `patch`，缺省为空。非 UTF-8 页使用 `patch_base64`。将 `next_cursor` 作为查询参数 `cursor` 继续读取，末页返回 `patch_id`。 |
| POST | `/worktrees/{id}/apply` | 请求体为 `{"patch_id":"<diff 返回的摘要>"}`，返回 `applied`。空补丁返回 false。只写入工作区文件，不提交 Git。 |
| GET | `/worktrees/{id}/verify` | 返回 `verification`，含 `empty`、`forward` 和 `reverse`。仅反向检查通过表示补丁可撤销，功能仍需测试。 |
| POST | `/worktrees/prune` | 传 `{}` 预览当前仓库的孤立副本。传 `{"execute":true}` 复查并批量回收符合条件的副本，或传 `{"discard_target":"session/task"}` 永久丢弃单个孤立副本。两种操作互斥。返回 `items`，含路径、状态 `status`（`eligible`、`retained` 或 `removed`）和可选的 `reason`。 |
| DELETE | `/worktrees/{id}` | 默认仅移除干净副本，成功返回 `removed: true`。仅在明确丢弃所有内容时传 JSON 请求体 `{"discard":true}`。删除后任务无法恢复。 |

当前会话列表可包含任务标题 `title`、任务状态 `status`、仓库 `repository` 和交接或应用时记录的 `summary`。其中 `files`、`added`、`deleted`、`binary` 统计相对初始副本的增量。`state` 取 `none`、`changed`、`applied` 或 `unknown`。`changed`（旧版 `pending`）只表示副本存在增量。任务是否完成由 `status` 表示，手动整合后仍可能有副本增量。缺少摘要时按未知处理。`applied_patch_id` 是最近一次应用的补丁摘要。主 Agent 只合入部分文件时，摘要仅覆盖已合入的部分，状态仍为 `changed`。后续编辑不会实时更新记录，请用 `verify` 检查当前文件。

应用前会检查所有目标文件的可写范围和写入、编辑权限。超出范围或需要额外审批时返回 409。补丁每页编码前最多 256 KiB。补丁变化会使游标和摘要失效，发生冲突后重新审查。若提示写入后检查点保存失败，先验证工作区再决定是否重试。[Headless 对应方法](STREAM_JSON.md#控制信封与方法)

## 任务与后台管理

详情和写操作须传 `?session_id=<parent-id>`。列表省略时使用请求开始时的当前会话。`waiting_dependencies` 不占执行槽位，上游未成功时下游为 `blocked`。

| 方法与路径 | 参数与行为 |
| --- | --- |
| `GET /tasks` | `all=1` 跨会话；`offset`、`limit`（1–1000）、`query`、`status` |
| `GET /tasks/{taskID}/history` | `before`、`limit` |
| `GET /tasks/{taskID}/attempts` | `before`、`limit` |
| `GET /tasks/{taskID}/output` | `sequence`、字节 `offset`。若位置落在 UTF-8 字符内部，从下一个字符边界开始；响应的 `offset` 为实际起点，继续读取用 `next_offset`。 |
| `GET /tasks/{taskID}/search` | `query`、`after`（消息序号）、`limit`（1–100）；返回 hits、next、has_more |
| `GET /tasks/{taskID}/export` | 流式纯文本导出所有已提交工具输出；中途失败通过 `X-Export-Error` trailer 标记，首字节前失败返回错误 |
| `DELETE /tasks/{taskID}` | 删除任务和专属输出；活动/依赖任务拒绝删除；可幂等重试 |
| `GET /background` | 返回 tasks 与累计 usage |
| `POST /background/{taskID}/append` | JSON `{"text":"追加内容"}` |
| `POST /background/{taskID}/cancel` | 取消指定任务 |
| `POST /background/{taskID}/retry` | 只重新排队失败的结果验收 |
| `POST /background/stop` | 停止该会话全部协调、任务和排队需求 |
| `GET /demands` | 持久需求收件箱 |
| `POST /demands/{demandID}/resume` | 显式恢复未开始的需求 |
| `POST /demands/{demandID}/discard` | 忽略可丢弃的恢复记录 |
