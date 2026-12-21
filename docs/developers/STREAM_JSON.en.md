# Headless bidirectional protocol v2

[简体中文](STREAM_JSON.md)

Start `nekocode-tui --headless` in the project directory. Stdout carries one `nekocode-headless/2` JSON object per line. Diagnostics go to stderr. `--resume SESSION_ID` binds the session before reading input. Check `system/session_bound` first. Use `--include-partial-messages` for incremental previews. [CLI and host examples](../../adapter/headless/README.md)

## Initialization and capability discovery

```json
{"type":"control_request","request_id":"init-1","request":{"subtype":"initialize","protocol_version":"nekocode-headless/2"}}
```

Initialization is optional and can succeed once before the first user message. Correlate controls by `request_id`. Success data is in `response.response` and errors in `response.error`. Read returned `capabilities` and `server`. Unknown methods return errors. Feature flags such as `text` are not callable methods.

| Control method | Arguments and constraints |
| --- | --- |
| `tasks.list` | Use `kind` of `worker` or `shell`. Offset starts at 0. Limit defaults to 25 and accepts up to 100. Query the current session during or after a run. |
| `tasks.cancel` | Supply the current `session_id` and the row ID as `task_id`, such as `worker:abc` or `shell:abc`. For background workers or managed processes only. Poll the list to confirm termination. |
| `server.info`, `context.snapshot` | Server metadata, or context with session and active run binding. Available during a run. |
| `observe.overview`, `observe.runs`, `observe.run` | Overview, runs filtered by limit/state/source, and details by run_id. [Observation fields](RUNTIME_HTTP_API.md) |
| `models.list`, `model.set`, `permissions.set` | List models. When idle, set the current session’s model or full_access. |
| `mode.set` | Pass the current session_id and mode while idle. Returns the updated interaction mode. See interaction_mode.options in server.info. A one-shot /plan sets one_shot_mode in system/init without changing the session selection. |
| `session.rename` | While idle, pass session_id and name to rename a saved session without switching. Up to 80 characters. An empty string clears the name. |
| `sessions.list`, `session.new`, `session.resume`, `session.delete` | List sessions or mutate while idle. Resume and delete take session_id. The active session cannot be deleted. A binding change emits `system/session_changed`. |
| `session.history`, `extensions.list` | Read paged history while idle (offset starts at 0, limit defaults to 100, maximum 1000). Extension discovery returns summaries. |
| `workspace.checkpoints`, `workspace.rewind` | While idle, list checkpoints or rewind by checkpoint_id. |
| `run.steer`, `interrupt`, `shutdown` | Steer with text during a run. Interrupt accepts cancel_queued. Shutdown accepts drain or cancel. |

Pass `include_background: true` to `context.snapshot` to read `background_task_count` and `background_settlement` together. The latter is `pending` while work or notifications are outstanding, `delivery_failed` when only notification errors remain, or `settled` otherwise. Missing fields indicate unknown state. Settlement does not establish task quality.

## Task worktrees

Check the advertised methods and wait for an idle connection. Use `worktrees.list` (optional `all: true`) to find the raw task ID. For `worktrees.diff`, `worktrees.apply`, `worktrees.verify` and `worktrees.remove`, send the owning current `session_id` and `task_id`. Pass `cursor`, `patch_id` or explicit `discard` directly in `request`. [Results and safety checks](RUNTIME_HTTP_API.md#task-worktrees) match HTTP.

Use `worktrees.prune` without arguments to preview orphaned copies in the current repository. Pass `execute: true` to remove eligible copies, or `discard_target: "session/task"` to permanently discard a single orphan after review. Read the result of each item.

```json
{"type":"control_request","request_id":"wt-1","request":{"subtype":"worktrees.list"}}
{"type":"control_request","request_id":"wt-2","request":{"subtype":"worktrees.diff","session_id":"parent","task_id":"child"}}
```

## Input and terminal results

```json
{"type":"user","uuid":"u1","message":{"role":"user","content":"Describe this project"}}
```

Each connection owns a runtime with a FIFO input queue. Missing UUIDs are assigned. Duplicate UUIDs on a connection produce `system/input_duplicate`. Correlate admission with `system/input_queued.accepted_uuid`. Rejected input returns a nonfatal error and no result. Content may be a string or an array of text and [image blocks](IMAGE_ATTACHMENTS.en.md).

Started turns emit `system/init` with `run_id` and `user_message_uuid` and one `result` after cleanup. Render deltas as previews and replace them with full assistant messages by `message.id`. Empty text can retract a block. Pair `tool_use` and `tool_result` by turn-unique wire ID, including denied and interrupted calls. Display subtask output separately using `nekocode_subagent_id` or subtask frames.

`result.subtype` can be `success`, `error_during_execution`, `error_cancelled`, `error_step_limit`, `error_token_limit`, `error_incomplete` or `error_call_budget`. Read output in `result` alongside `is_error`, `errors` and `stop_reason`. A partial result can contain text. `nekocode_usage` reports runtime metrics. A missing `step_count` means unknown. [One-shot schema validation and exit codes](../users/integrations/CONNECTION_GUIDE.en.md)

`system/nekocode_event` carries phase changes, tool previews, todos and subtask status in `event_type` and `payload`. A `subagent` frame has `event` set to `text_delta`, `reasoning_delta` or `message`. Correlate by `subagent_id` and run. A complete nonempty message replaces the text preview. Tool-only or reasoning-only steps may have no message. Automatic coordinator turns set `init.nekocode_source.kind=task_completion` and use the coordinator run ID for `user_message_uuid`. [Background scheduling](INTERACTION_MODES.en.md)

## Approvals, questions and shutdown

```json
{"type":"control_request","request_id":"nc-1","request":{"subtype":"can_use_tool","tool_name":"shell","tool_use_id":"tool-1","input":{"command":"go test ./..."}}}
{"type":"control_response","response":{"subtype":"success","request_id":"nc-1","response":{"behavior":"allow"}}}
```

`allow` or `deny` decides this request only. Display `nekocode_approval`. Changing tool arguments or writing permission rules is disallowed. Reply to `nekocode_question` with ordered two-dimensional `answers` or `{"rejected":true}`. `control_cancel_request` invalidates pending interactions. Late or repeated replies are ignored. Background interactions can arrive after foreground completion. Correlate them by `nekocode_subagent_id` and `nekocode_run_id`.

Keep stdin open for interaction. EOF drains accepted input and rejects pending and future interactions. Drain stops new input but accepts replies. Cancel stops active and queued work. After an interrupt ACK keep reading results for started turns. Input cancelled in the queue has no result. Handle process exit on output failure or broken reliable subscription.

## Budgets and limits

Optional `initialize.run_token_limit` sets a positive integer limit for each run and each child attempt. Count input and output across requests, retries, compaction, image understanding and finalization. If estimated input including tool definitions meets or exceeds the remaining budget, the request is blocked without spending a call slot. **An admitted request can exceed the limit** due to output length, concurrent calls or provider accounting. This setting does not cap the entire connection’s cost. Queued requests keep their original ceiling across windows. A lower ceiling supplied at resume takes precedence.

When enabled, `token_budget` reports `limit`, `used`, `source`, `estimated` (the estimated portion of usage) and `overage`. Missing usage is estimated from requests and output. Insufficient budget produces `error_token_limit` with `stop_reason` set to `token_limit`. A child may deliver a partial result.

After a checklist update or coordination notification, the result frame may include `todos`. Counts appear in `open`, `blocked` and `cancelled`. `sync_failed` flags a failed update. Zero values are omitted. Checklist diagnostics may accompany partial reports and sync failures. Valid JSON remains unchanged.

Optional `initialize.model_call_budget` (1–1000000) counts main, subtask, compaction, vision and coordination requests before dispatch, including failures and retries. It reserves up to eight distinct attempt handoffs and four coordination calls, scaled down for small budgets. Exhaustion preserves admitted work. Read balances in `execution_budget`. `parallel_step_sharing` enables optional parallel step allocation.

With a call budget, the host can also pass its connection-wide token limit in `initialize.external_token_limit`. After tools return and the current plan has no pending workers or reports, the coordinator estimates how many requests remain using its own previous input and output usage. If another tool round and a final reply would likely exceed the balance, it replies from the available evidence and identifies any unfinished work. The balance reflects reported usage only. The host still enforces the limit.

Frames are about 8 MiB maximum and contiguous assistant aggregates are limited to 4 MiB. IDs are limited to 256 bytes. The input queue holds 32 turns or 16 MiB and a connection retains up to 10000 input IDs. The output queue is bounded at 128 frames or 16 MiB. Overflow terminates the connection. Go hosts give `headless.Serve` exclusive use of a backend and closeable streams whose Close unblocks I/O. [Integration examples](../../adapter/headless/README.md)
