# A2A 客户端协议

[English](A2A.en.md)

NekoCode 接收 A2A 1.0 HTTP+JSON。读取公开的 `GET /.well-known/agent-card.json`，按 `supportedInterfaces` 选择地址。以下路径以名片公布的 `/a2a` 为例。入站支持文本和交互回复，不接受文件、推送、JSON-RPC 或 gRPC。部署与出站接入见[使用指南](../users/integrations/A2A_GUIDE.md)。

## 发送文本任务

```sh
curl http://127.0.0.1:8765/a2a/message:send \
  -H "Authorization: Bearer $NEKOCODE_DAEMON_TOKEN" \
  -H 'A2A-Version: 1.0' -H 'Content-Type: application/a2a+json' \
  -d '{"message":{"messageId":"m1","role":"ROLE_USER","parts":[{"text":"Describe this project"}]}}'
```

`POST /a2a/message:send` 默认等到结束或需要输入。顶层 `configuration.returnImmediately=true` 可提前返回。`GET /a2a/tasks` 列任务，`GET /a2a/tasks/{id}` 查状态，`POST /a2a/tasks/{id}:cancel` 取消。POST 认证用请求头。一个 Runtime 同时运行一个前台任务，A2A 不运行 Super Agent。

每条消息用新的 `messageId`。新对话省略 `contextId` 和 `taskId`；同一对话的新一轮只传原 `contextId`；回答交互时两者均传。Context 共用 daemon 工作区和权限。Task ID 与原生 Run ID 各自独立，淘汰或重启会丢失映射。

## 处理审批和问题

`TASK_STATE_INPUT_REQUIRED` 时展示 `status.message.parts`。审批用 `allowed` 布尔值，问题用按顺序排列的 `answers` 或 `rejected`。回复带原 `interactionId`（Data Part 或消息 `metadata`）；缺失、过期或冲突的 ID 会保留原请求。

```json
{"message":{"messageId":"m2","taskId":"task-id","contextId":"context-id","role":"ROLE_USER","parts":[{"data":{"interactionId":"approval-id","allowed":true}}]}}
```

## 流式结果与限制

`POST /a2a/message:stream` 发送任务并接收 SSE。Artifact 的 `append=false` 替换，`true` 追加。`POST /a2a/tasks/{id}:subscribe` 推送完整快照，直接替换本地状态。连接可在等待输入时结束，回复后重新订阅。检查 SSE 的 `error`、终态和 `system` 告警，以确认的 `result` 为最终输出。

请求体限 8 MiB，累计文本及单个 Data Part 各限 1 MiB，Task、Context、Message ID 各限 256 字节。失败或取消后先检查已产生的修改。`/new`、`/fork` 和带参数的 `/sessions` 会被拒绝，另开对话使用新 Context。[保留与清理](../maintainers/A2A.md)
