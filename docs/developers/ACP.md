# ACP 编辑器接入

[English](ACP.en.md)

在项目目录启动 `nekocode-tui --acp`。通过标准输入输出传输 ACP v1 的 JSON-RPC 消息；客户端以 `initialize` 协商版本、会话配置和能力。保留请求 ID 的整数精度。

| 方法 | NekoCode 行为 |
| --- | --- | --- |
| `session/new`、`session/load` | 返回 `configOptions`；load 回放推理、工具和图片（回放图片限 8 MiB），再发送 `usage_update`。首条消息后会话才落盘。 |
| `session/list`、`session/delete` | 只操作当前工作目录的会话。 |
| `session/prompt`、`session/cancel` | 每次一轮 prompt，取消通过独立槽处理。收到终态响应前继续接收 `session/update`，包括迟到的工具结算。 |
| `session/set_config_option` | model、reasoning_effort、full_access 按会话隔离，只在当前连接有效；运行中修改返回 -32000。 |
| `session/request_permission` | 按工具调用 ID 关联 `allow_once`、`allow_always`（项目范围）或 `reject_once`，取消时回复 Cancelled。 |

`session/update` 包含文本、思考、工具调用、计划和用量。已有工具被拦截时仍发送调用及 failed 更新。`_meta["nekocode/evidence"]` 表示实际工具交付记录，`nekocode/non_execution` 表示未执行。历史保存或录制失败可在响应的 `_meta` 或错误 `data` 中标记 `nekocode/evidence_incomplete`。保留原状态与 stopReason。

支持图片，未开放音频和嵌入式上下文。客户端 stdio MCP 需显式 `--allow-client-mcp`，每次替换最多 16 个服务、64 KiB 配置，失败保留原集合。远程 MCP、客户端文件系统或终端、elicitation、多根工作区、`session/resume` 和 `session/set_mode` 未实现。[实现与错误码](../../acp/README.md) · [图片格式](IMAGE_ATTACHMENTS.md)
