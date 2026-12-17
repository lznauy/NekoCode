# ACP editor integration

[简体中文](ACP.md)

Start `nekocode-tui --acp` in the project directory. The agent exchanges ACP v1 JSON-RPC messages over stdio. Negotiate version, session configuration and capabilities with `initialize`. Preserve integer precision for request IDs.

| Method | NekoCode behavior |
| --- | --- | --- |
| `session/new`, `session/load` | Return `configOptions`. Load replays reasoning, tool calls and images (8 MiB replay image limit), then sends `usage_update`. Persistence starts with the first message. |
| `session/list`, `session/delete` | Operate on sessions in the current working directory. |
| `session/prompt`, `session/cancel` | One prompt at a time per connection. You can cancel using the same `sessionId` immediately after sending a prompt. After cancellation is acknowledged, keep receiving `session/update` until the original prompt returns its final response. |
| `session/set_config_option` | model, reasoning_effort and full_access are session-scoped for this connection. Changes during a run return -32000. |
| `session/request_permission` | Bind `allow_once`, project-scoped `allow_always` or `reject_once` to the tool call ID. Answer Cancelled on cancellation. |

`session/update` carries text, thoughts, tool calls, plans and usage. Blocked tools still produce a call and failed update. `_meta["nekocode/evidence"]` records actual tool delivery. `nekocode/non_execution` records a call that did not execute. History or recording failures can set `nekocode/evidence_incomplete` in response `_meta` or error `data`. Preserve the original status and stopReason.

Images are supported. Audio and embedded context are unavailable. Client stdio MCP requires explicit `--allow-client-mcp`. Each replacement permits 16 servers and 64 KiB of configuration and preserves the old set on failure. Remote client MCP, client filesystem and terminal, elicitation, multiple roots, `session/resume` and `session/set_mode` are unimplemented. [Implementation and error codes](../../adapter/acp/README.md) · [Image format](IMAGE_ATTACHMENTS.en.md)

## Read-only side question extension

Check `_meta.sideQuestion.supported` in the initialize result and use the advertised `method` and `cancelMethod`. The second request cancels the first if needed.

```jsonl
{"jsonrpc":"2.0","id":7,"method":"_session/side_question","params":{"sessionId":"s1","questionId":"q7","question":"Which release was production?"}}
{"jsonrpc":"2.0","id":8,"method":"_session/cancel_side_question","params":{"sessionId":"s1","questionId":"q7"}}
```

The current session supports one prompt and one side question concurrently. Questions accept up to 4096 bytes with `text` as an alias. The side request reads recent text excerpts without tools and returns only `result.answer`. It emits no `session/update`. Send a request with an ID. Question notifications are ignored.

To enable cancellation, assign a unique `questionId` of up to 128 bytes. Cancellation matches both session and question IDs and reports the match in `result.cancelled`. A cancelled request returns -32800. Session changes and disconnects also cancel the side request. Concurrent side requests and the 90-second timeout return -32000. Only the main turn responds to `session/cancel`.
