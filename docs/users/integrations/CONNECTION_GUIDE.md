# 聊天平台、脚本与编辑器

[English](CONNECTION_GUIDE.en.md)

## 连接 IM 平台

在 TUI 输入 `/im`，选择平台并连接或断开。凭据和配对状态保存在 `~/.nekocode/connect.json`。daemon 每次启动都要用 `NEKOCODE_CONNECTORS` 选择渠道，如 `telegram,feishu`；只开 HTTP 或 A2A 时可设 `none`。

| 平台 | 平台设置 | 在 NekoCode 中连接 |
| --- | --- | --- |
| Telegram | 向 @BotFather 发送 `/newbot` 获取 token。 | `/im connect telegram add <token>`，再用 `/im connect telegram pair`，打开链接并点「开始」。用 `profiles`、`use` 或 `unpair` 管理机器人。 |
| 飞书 | 企业自建应用启用机器人，订阅 `im.message.receive_v1`，开启长连接。 | `/im connect feishu add <app-id> <secret>`，再用 `/im connect feishu pair`，私聊机器人发送配对码。 |
| QQ | 创建 QQ 机器人，在平台侧设置访问范围。 | `/im connect qqbot add <app-id> <secret>` 后私聊或在群内 @ 机器人。旧配置缺 `_revision` 时用 `/im connect qqbot reset` 清除该渠道配置后重设。 |
| 企业微信 | 创建 API 模式智能机器人并选择长连接，每组凭据仅运行一个实例。 | `/im connect wecom add <bot-id> <secret>`，再用 `/im connect wecom pair`。私聊发送配对码，或在内部群 @ 机器人发送。 |

配对码和菜单在 5 分钟后过期。`/im connect <platform> status` 可检查连接。聊天中用 `/help` 打开菜单，`/stop` 停止任务，`/approve <id>`、`/always <id>`、`/reject <id>` 处理审批，`/answer <text>` 或 `/dismiss` 回应提问。Telegram 和飞书提供按钮，文本渠道支持编号回复。

## 脚本与编辑器接入

```sh
nekocode-tui -p "Explain this project"
printf '%s\n' 'Explain this project' | nekocode-tui exec - --output-format json
nekocode-tui exec "Review this code" --output-schema result.schema.json --output-format json
nekocode-tui --headless
nekocode-tui --acp
```

单次运行默认输出文本。JSON 包含 `result` 和可用于 `--resume` 的 `session_id`。`--output-schema` 校验成功后增加 `structured_output`。Schema 限 1 MiB，仅允许文档内引用；输入限 8 MiB。退出码为成功 0、运行或结果校验失败 1、启动配置错误 2、取消 130。单次模式需要交互时终止，失败不会撤销已发生的修改。

多轮宿主使用 [Headless 双向协议](../../developers/STREAM_JSON.md)，编辑器使用 [ACP](../../developers/ACP.md)。
