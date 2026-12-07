# Chat platforms, scripts and editors

[简体中文](CONNECTION_GUIDE.md)

## Connect a chat platform

Enter `/im` in the TUI to connect or disconnect a platform. Credentials and pairing state live in `~/.nekocode/connect.json`. On each daemon start, select channels with `NEKOCODE_CONNECTORS`, for example `telegram,feishu`. Use `none` for HTTP or A2A alone.

| Platform | Platform setup | Connect in NekoCode |
| --- | --- | --- |
| Telegram | Send `/newbot` to @BotFather to get a token. | Run `/im connect telegram add <token>`, then `/im connect telegram pair`. Open the link and press Start. Manage bots with `profiles`, `use` or `unpair`. |
| Feishu | Enable the bot in an enterprise app, subscribe to `im.message.receive_v1` and enable long connections. | Run `/im connect feishu add <app-id> <secret>`, then `/im connect feishu pair`. Send the code in a private chat. |
| QQ | Create a bot and set access controls on the platform. | Run `/im connect qqbot add <app-id> <secret>`, then message or mention the bot. For a legacy config missing `_revision`, use `/im connect qqbot reset` and enter that channel’s credentials again. |
| WeCom | Create an API-mode intelligent bot with a long connection. Run one instance per credential set. | Run `/im connect wecom add <bot-id> <secret>`, then `/im connect wecom pair`. Send the code privately or mention the bot in an internal group. |

Codes and menus expire after five minutes. Inspect the connection with `/im connect <platform> status`. In chat, use `/help` for menus, `/stop` to stop a task, `/approve <id>`, `/always <id>` or `/reject <id>` for approvals, and `/answer <text>` or `/dismiss` for questions. Telegram and Feishu show buttons. Text channels accept numbered replies.

## Scripts and editors

```sh
nekocode-tui -p "Explain this project"
printf '%s\n' 'Explain this project' | nekocode-tui exec - --output-format json
nekocode-tui exec "Review this code" --output-schema result.schema.json --output-format json
nekocode-tui --headless
nekocode-tui --acp
```

One-shot runs default to text. JSON includes `result` and a `session_id` for `--resume`. Successful `--output-schema` validation adds `structured_output`. The schema limit is 1 MiB with same-document references only. Input is limited to 8 MiB. Exit codes are 0 for success, 1 for run or output validation failure, 2 for setup errors and 130 for cancellation. One-shot mode stops if interaction is needed. A failure preserves changes already made.

For multi-turn hosts, use the [bidirectional Headless protocol](../../developers/STREAM_JSON.en.md). For editors, use [ACP](../../developers/ACP.en.md).
