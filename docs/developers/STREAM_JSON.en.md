# Headless bidirectional protocol v2

[简体中文](STREAM_JSON.md)

Start `nekocode-tui --headless` in the project directory. Stdout carries one `nekocode-headless/2` JSON object per line. Diagnostics go to stderr. `--resume SESSION_ID` binds the session before reading input. Check `system/session_bound` first. Use `--include-partial-messages` for incremental previews. [CLI and host examples](../../headless/README.md)

## Initialization and capability discovery

```json
{"type":"control_request","request_id":"init-1","request":{"subtype":"initialize","protocol_version":"nekocode-headless/2"}}
```

Initialization is optional and can succeed once before the first user message. Correlate controls by `request_id`. Success data is in `response.response` and errors in `response.error`. Read returned `capabilities` and `server`. Unknown methods return errors. Feature flags such as `text` are not callable methods.

| Control method | Arguments and constraints |
| --- | --- |
| `server.info`, `context.snapshot` | Server metadata, or context with session and active run binding. Available during a run. |
| `observe.overview`, `observe.runs`, `observe.run` | Overview, runs filtered by limit/state/source, and details by run_id. [Observation fields](RUNTIME_HTTP_API.md) |
| `models.list`, `model.set`, `permissions.set` | List models. When idle, set the current session’s model or full_access. |
| `sessions.list`, `session.new`, `session.resume`, `session.delete` | List sessions or mutate while idle. Resume and delete take session_id. The active session cannot be deleted. A binding change emits `system/session_changed`. |
| `session.history`, `extensions.list` | Read paged history while idle (offset starts at 0, limit defaults to 100, maximum 1000). Extension discovery returns summaries. |
| `workspace.checkpoints`, `workspace.rewind` | While idle, list checkpoints or rewind by checkpoint_id. |
| `run.steer`, `interrupt`, `shutdown` | Steer with text during a run. Interrupt accepts cancel_queued. Shutdown accepts drain or cancel. |

## Input and terminal results

```json
{"type":"user","uuid":"u1","message":{"role":"user","content":"Describe this project"}}
```

Each connection owns a runtime with a FIFO input queue. Missing UUIDs are assigned. Duplicate UUIDs on a connection produce `system/input_duplicate`. Correlate admission with `system/input_queued.accepted_uuid`. Rejected input returns a nonfatal error and no result. Content may be a string or an array of text and [image blocks](IMAGE_ATTACHMENTS.en.md).

Started turns emit `system/init` with `run_id` and `user_message_uuid` and one `result` after cleanup. Render deltas as previews and replace them with full assistant messages by `message.id`. Empty text can retract a block. Pair `tool_use` and `tool_result` by turn-unique wire ID, including denied and interrupted calls. Display subtask output separately using `nekocode_subagent_id` or subtask frames.

`result.subtype` can be `success`, `error_during_execution`, `error_cancelled`, `error_step_limit`, `error_incomplete` or `error_call_budget`. Read output in `result` alongside `is_error`, `errors` and `stop_reason`. A partial result can contain text. `nekocode_usage` reports runtime metrics. A missing `step_count` means unknown. [One-shot schema validation and exit codes](../users/integrations/CONNECTION_GUIDE.en.md)

`system/nekocode_event` carries phase changes, tool previews, todos and subtask status in `event_type` and `payload`. A `subagent` frame has `event` set to `text_delta`, `reasoning_delta` or `message`. Correlate by `subagent_id` and run. A complete nonempty message replaces the text preview. Tool-only or reasoning-only steps may have no message. Automatic coordinator turns set `init.nekocode_source.kind=task_completion` and use the coordinator run ID for `user_message_uuid`. [Background scheduling](INTERACTION_MODES.en.md)

## Approvals, questions and shutdown

```json
{"type":"control_request","request_id":"nc-1","request":{"subtype":"can_use_tool","tool_name":"shell","tool_use_id":"tool-1","input":{"command":"go test ./..."}}}
{"type":"control_response","response":{"subtype":"success","request_id":"nc-1","response":{"behavior":"allow"}}}
```

`allow` or `deny` decides this request only. Display `nekocode_approval`. Changing tool arguments or writing permission rules is disallowed. Reply to `nekocode_question` with ordered two-dimensional `answers` or `{"rejected":true}`. `control_cancel_request` invalidates pending interactions. Late or repeated replies are ignored. Background interactions can arrive after foreground completion. Correlate them by `nekocode_subagent_id` and `nekocode_run_id`.

Keep stdin open for interaction. EOF drains accepted input and rejects pending and future interactions. Drain stops new input but accepts replies. Cancel stops active and queued work. After an interrupt ACK keep reading results for started turns. Input cancelled in the queue has no result. Handle process exit on output failure or broken reliable subscription.

## Budgets and limits

Optional `initialize.model_call_budget` (1–1000000) counts main, subtask, compaction, vision and coordination requests before dispatch, including failures and retries. It reserves up to eight distinct attempt handoffs and four coordination calls, scaled down for small budgets. Exhaustion preserves admitted work. Read balances in `execution_budget`. `external_token_limit` reports a host-enforced token limit. `parallel_step_sharing` enables optional parallel step allocation.

Frames are about 8 MiB maximum and contiguous assistant aggregates are limited to 4 MiB. IDs are limited to 256 bytes. The input queue holds 32 turns or 16 MiB and a connection retains up to 10000 input IDs. The output queue is bounded at 128 frames or 16 MiB. Overflow terminates the connection. Go hosts give `headless.Serve` exclusive use of a backend and closeable streams whose Close unblocks I/O. [Integration examples](../../headless/README.md)
