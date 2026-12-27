# Headless bidirectional protocol v3

[简体中文](STREAM_JSON.md)

Start `nekocode-headless` or `nekocode-tui --headless` in the project directory. Stdout emits one `nekocode-headless/3` JSON object per line; diagnostics go to stderr. `--resume SESSION_ID` binds the session before reading input (verify `system/session_bound` first); `--include-partial-messages` enables incremental `delta` frames. [Integration guide and examples](../../adapter/headless/README.md)

## Control envelope and methods

Requests and responses share a symmetrical flat envelope correlated by `request_id`. Every method strictly decodes its typed `params` (unknown fields are rejected); parameterless methods may omit `params`:

```json
{"type":"control_request","request_id":"init-1","method":"initialize","params":{"protocol_version":"nekocode-headless/3"}}
{"type":"control_response","request_id":"init-1","ok":true,"result":{"protocol_version":"nekocode-headless/3","version":"...","cwd":"/path","session_id":"...","model":{"provider":"openai","model":"..."},"permission_mode":"manual","methods":["server.info","model.set","interrupt","shutdown"]}}
{"type":"control_response","request_id":"bad-1","ok":false,"error":"unsupported method","error_code":"..."}
```

`initialize` is optional and can succeed once before the first `user` frame. `initialize` and `server.info` return the same flat metadata (`protocol_version`, `version`, `cwd`, `session_id`, `model`, `permission_mode`, `methods`, plus optional `interaction_mode`, `tools`, `commands`, `run_token_limit`, `execution_budget`). Callable methods are advertised in `methods`.

| Method | Parameters and constraints |
| --- | --- |
| `server.info`, `context.snapshot` | Metadata or context snapshot (callable during a run). `context.snapshot` accepts `include_background: true` for `background_task_count`, `background_settlement` (`pending` / `delivery_failed` / `settled`), and optional `background_role_mismatch`; active runs include `run_id`/`input_id`. |
| `observe.overview`, `observe.runs`, `observe.run` | Runtime observation (callable during a run): overview, filtered runs (`limit`/`state`/`source`), and details by `run_id`. [Field reference](RUNTIME_HTTP_API.md) |
| `models.list`, `model.set`, `permissions.set` | List models; when idle, set `model` and/or `reasoning_effort` (at least one) or `full_access`. `model`: omit to keep, `""` to reset to configured default; `reasoning_effort`: omit to keep, `""` to reset to target model’s configured default, `"auto"` for explicit auto. |
| `mode.set` | While idle, pass current `session_id` and `mode` (options in `server.info.interaction_mode.options`). One-shot `/plan` only sets `system/init.one_shot_mode`. |
| `sessions.list`, `session.new`, `session.resume`, `session.rename`, `session.delete`, `session.history` | List or mutate sessions and read paged history while idle (`offset`≥0, `limit` default 100, max 1000). `rename` allows up to 80 chars (`""` clears); the active session cannot be deleted; binding changes emit `system/session_changed`. |
| `extensions.list`, `workspace.checkpoints`, `workspace.rewind` | Extension summary; list checkpoints or rewind by `checkpoint_id` while idle. |
| `tasks.list`, `tasks.cancel`, `interactions.pending` | Query background `worker`/`shell` (`offset`≥0, `limit` 1..100; `worker` supports `group_id`/`attention_only`); cancel with `session_id` + `task_id` (`worker:...`/`shell:...`); list pending approvals/questions. |
| `worktrees.{list,diff,apply,verify,remove,prune}` | Manage task worktrees while idle: pass current `session_id`, `task_id`, and optional `all`/`cursor`/`patch_id`/`discard`; `prune` previews by default or takes `execute: true` / `discard_target: "session/task"`. [Fields and safety](RUNTIME_HTTP_API.md#task-worktrees) |
| `run.steer`, `interrupt`, `shutdown` | Steer an active run with `text`; `interrupt` accepts `cancel_queued`; `shutdown` takes `mode: "drain" \| "cancel"`. Responses report `queued_input_ids` / `cancelled_input_ids`. |

## Input and output stream

```json
{"type":"user","id":"u1","content":"Describe this project"}
{"type":"user","id":"u2","content":[{"type":"text","text":"Describe this image"},{"type":"image","path":"uploads/shot.jpg"}]}
```

Each connection owns one runtime with a FIFO queue. Missing `id` values are server-assigned; duplicate IDs emit `system/input_duplicate`. Every input lifecycle frame, turn stream frame, and `result` correlates via `input_id`. Rejected inputs emit a nonfatal `system/error` with no `result`. `content` is a string or an array of `text` and [`image`](IMAGE_ATTACHMENTS.en.md) blocks; if `session_id` is provided, it must match the bound session.

| Frame `type` | Key fields and semantics |
| --- | --- |
| `system` | `init` (lightweight per-turn header: `protocol_version`, `session_id`, `run_id`, `input_id`, `model`, `permission_mode`, optional `one_shot_mode`/`source`); `session_bound`; `session_changed`; `input_queued`; `input_duplicate`; `input_accepted`; `message` (`text`); `error` (`error`, optional `error_code`/`fatal`/`input_id`). |
| `delta` | Only with `--include-partial-messages`: `message_id`, `kind` (`text`/`thinking`), incremental `text`. |
| `assistant` | `message_id`, `kind` (`text`/`thinking`), full `text` (replaces preview by `message_id`; empty string retracts). |
| `tool_use` | `id` (unique per turn), `name`, `input` (structured object), optional `subagent_id`. |
| `tool_result` | `tool_use_id`, `content`, `is_error`, optional `subagent_id`, `evidence`, `non_execution` (denied/interrupted calls are paired too). |
| `event` | `event` (`phase_changed`, `context_updated`, `todos_updated`, `tool_preview`, `subagent_started`/`ended`) + `payload` (`context_updated` is `ContextSnapshot` directly). |
| `subagent` | `subagent_id`, `event` (`text_delta`/`reasoning_delta`/`message`), `text`. |
| `result` | One per turn: `ok` (`stop_reason == "completed"`), `stop_reason` (`completed` / `cancelled` / `step_limit` / `token_limit` / `call_budget` / `incomplete` / `output_validation` / `execution_error`), `result`, optional `error`, `duration_ms`, `step_count`, `usage`, `permission_denials`, `todos`, `token_budget`, `execution_budget`, `delivery`, `evidence_incomplete`, `structured_output`. [One-shot mode & exit codes](../users/integrations/CONNECTION_GUIDE.en.md) |

Automatic coordinator turns set `system/init.source.kind = "task_completion"` and use the coordinator `run_id` as `input_id`. [Background scheduling](INTERACTION_MODES.en.md)

## Approvals, questions and shutdown

```json
{"type":"control_request","request_id":"nc-1","method":"approval","params":{"tool_name":"shell","tool_use_id":"tool-1","input":{"command":"go test ./..."}}}
{"type":"control_response","request_id":"nc-1","ok":true,"result":{"behavior":"allow"}}
```

- `approval` strictly accepts `{"behavior":"allow"|"deny"}` (no input mutation or rule persistence); display `params.approval`.
- `question` replies with `{"answers":[[...]]}` or `{"rejected":true}`.
- The server cancels pending interactions with `{"type":"control_cancel","request_id":"nc-1"}`; late/duplicate replies are ignored. Background interactions carry `params.subagent_id` and `params.run_id`.
- Keep stdin open for interaction; EOF drains accepted inputs and rejects pending interactions. After an interrupt ACK, keep reading until the started turn’s `result`.

## Budgets and limits

- Optional `initialize` params: `run_token_limit` (positive integer per run/child attempt; estimated pre-dispatch, admitted requests may overrun; exhaustion yields `stop_reason: "token_limit"` and `token_budget`); `model_call_budget` (1–1000000 connection-wide calls, reserving handoff/coordination slots; balance in `execution_budget`); `parallel_step_sharing` and `external_token_limit` (require `model_call_budget`).
- Limits: ~8 MiB per frame, 4 MiB per contiguous assistant block, 256 bytes per ID, 32 queued turns / 16 MiB, 10000 input IDs per connection, and 128 frames / 16 MiB outbound queue (overflow terminates the connection).
