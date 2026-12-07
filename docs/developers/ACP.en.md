# ACP editor integration

[简体中文](ACP.md)

Start `nekocode-tui --acp` in the project directory. The agent exchanges ACP v1 JSON-RPC messages over stdio. Negotiate version, session configuration and capabilities with `initialize`. Preserve integer precision for request IDs.

| Method | NekoCode behavior |
| --- | --- | --- |
| `session/new`, `session/load` | Return `configOptions`. Load replays reasoning, tool calls and images (8 MiB replay image limit), then sends `usage_update`. Persistence starts with the first message. |
| `session/list`, `session/delete` | Operate on sessions in the current working directory. |
| `session/prompt`, `session/cancel` | One prompt at a time. Cancellation uses a separate slot. Keep receiving `session/update`, including final tool updates, until the terminal response. |
| `session/set_config_option` | model, reasoning_effort and full_access are session-scoped for this connection. Changes during a run return -32000. |
| `session/request_permission` | Bind `allow_once`, project-scoped `allow_always` or `reject_once` to the tool call ID. Answer Cancelled on cancellation. |

`session/update` carries text, thoughts, tool calls, plans and usage. Blocked tools still produce a call and failed update. `_meta["nekocode/evidence"]` records actual tool delivery. `nekocode/non_execution` records a call that did not execute. History or recording failures can set `nekocode/evidence_incomplete` in response `_meta` or error `data`. Preserve the original status and stopReason.

Images are supported. Audio and embedded context are unavailable. Client stdio MCP requires explicit `--allow-client-mcp`. Each replacement permits 16 servers and 64 KiB of configuration and preserves the old set on failure. Remote client MCP, client filesystem and terminal, elicitation, multiple roots, `session/resume` and `session/set_mode` are unimplemented. [Implementation and error codes](../../acp/README.md) · [Image format](IMAGE_ATTACHMENTS.en.md)
