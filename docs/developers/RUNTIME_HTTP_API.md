# Runtime HTTP API

[简体中文](RUNTIME_HTTP_API.zh-CN.md)

## Startup and authentication

Start the daemon in the project. It listens on `127.0.0.1:8765` by default and reads the TUI model configuration. Select a listener with `-addr`. Set `NEKOCODE_DAEMON_TOKEN` or `-token` to require bearer authentication on management endpoints except `/health`. The [A2A service](A2A.en.md) requires `-a2a`.

```bash
NEKOCODE_DAEMON_TOKEN=replace-me go run ./cmd/daemon -addr 127.0.0.1:8765
```

`-cors` or `NEKOCODE_DAEMON_CORS` accepts comma-separated origins or `*` for cross-origin GET and preflight. Browsers must supply the token explicitly. GET clients unable to set headers can use `?token=`.

Select comma-separated IM channels with `NEKOCODE_CONNECTORS` on every start. Omission starts none and `none` disables them explicitly. Set the applicable variables below on first boot. Keep the service user’s HOME stable to restore pairing. Changing a Feishu app ID or WeCom bot ID starts new pairing. [Pairing instructions](../users/integrations/CONNECTION_GUIDE.en.md)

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

## Endpoints

Requests must contain one JSON value and known fields. Bodies over 1 MiB return 413. Background appends are limited to 16 KiB. Errors include a stable `code`. Check `/capabilities` first. Missing optional capabilities return 501. Command menus, context, memory, sessions and session messages each require their own capability.

| Method | Path | Purpose |
| --- | --- | --- |
| GET | `/health` | Process health and protocol version |
| GET | `/status` | Runtime lifecycle and active run |
| GET | `/capabilities` | Optional capability manifest |
| GET | `/observe/overview` | Aggregated observation snapshot for external apps |
| GET | `/observe/runs` | Compact run projections (`state`, `source`, `limit`) |
| GET | `/observe/runs/{runID}` | One run with tool names/status/duration |
| GET | `/observe/metrics` | Prometheus text exposition |
| GET | `/observe/models` | Selectable models and the active one |
| GET | `/observe/tools` | Configured tool catalog (names only) |
| GET | `/observe/sources` | Distinct run source kinds for filter menus |
| POST | `/input` | Start a run |
| GET | `/events?run_id=&after=&replay=1` | Subscribe to runtime events |
| GET | `/runs?limit=50` | List recent run snapshots |
| GET | `/runs/current` | Read the latest run snapshot |
| GET | `/runs/{runID}` | Read one run snapshot |
| POST | `/runs/{runID}/abort` | Cancel the active run |
| POST | `/approvals/{approvalID}` | Resolve a pending approval |
| POST | `/questions/{questionID}` | Answer or reject a pending question |
| GET | `/connect` | Read connector state |
| POST | `/connect/{name}` | Configure or start a connector |
| POST | `/disconnect/{name}` | Stop a connector |
| GET | `/model` | Read the active provider and model |
| GET | `/mode` | Read selected interaction mode and available definitions |
| POST | `/mode` | Select a session interaction mode while idle |
| GET | `/commands` | Compatibility list derived from the `/` and `$` root menus |
| GET | `/commands/menu?input=/model` | Resolve a transport-neutral command menu |
| GET | `/metrics` | Read the latest operational metrics |
| GET | `/context` | Read the context snapshot |
| GET | `/memory?scope=project` | Read project memory |
| GET | `/sessions` | List sessions |
| GET | `/sessions/current/messages` | Read current session messages |

## Input, interactions and events

`POST /input` accepts the object below and returns 202 with a `run_id`. Admission has a 30-second cap. Cancellation returns 408 and timeout returns 504. Disconnecting after acceptance leaves the run active. `source.kind` labels the source and defaults to `http`. [Image input](IMAGE_ATTACHMENTS.en.md)

```json
{
  "text": "hello",
  "source": {"kind": "http", "id": "client-1"},
  "sender": {"id": "user-1"}
}
```

Reply to approvals with `{"allowed":true,"remember":false}` and to questions with `{"answers":[["choice-a"]],"rejected":false}`. Approval `args` contain the original tool parameters. The typed `approval` describes reason, capabilities, scope, workspace and write paths. Connector commands accept `{"args":["status"]}`.

SSE IDs increase monotonically. `replay=1` sends retained history first. Reconnecting uses the larger valid `after` or `Last-Event-ID` cursor. Use `run_id` to correlate events. If a known event fails runtime payload validation, the stream closes before sending that event or its ID. Unknown event types remain available to clients. `GET /mode` returns `selected` and `options`. With `interaction_modes`, POST `{"mode":"plan"}` to switch. Running or waiting returns 409. Each run keeps the mode snapshot taken at admission.

```text
id: evt_12
event: run_done
data: {"version":"2.0","id":"evt_12","sequence":12,"run_id":"run_1","type":"run_done","payload":{"output":"done"}}
```

## Read-only observation

With recording enabled, startup indexes up to 100 recent journals. `/observe/runs` filters before applying `limit` (maximum 1000). `overview.window="retained"` covers the retained window and `*_window` metrics are gauges. `Metrics.turn*` describes the latest turn only. Use Headless `result.nekocode_usage` or call logs for per-turn tokens.

Read-only views omit tool arguments, output and free-text run errors and report todos as a count. Subtask summaries can contain free text. Run states are `idle/running/waiting/done/failed/cancelled`. `context_updated` is transient and emitted only on snapshot changes. [Headless control methods](STREAM_JSON.en.md)

## Task worktrees

Check `GET /capabilities` for `worktrees: true`. Requests return JSON directly while the foreground is idle. No model turn or event subscription is required. Use the raw `task_id` from the list as `{id}`. All single-task requests require `?session_id=<current-session>`. A stale session, active checkout or conflicting patch returns 409. The API checks the entire patch before writing. A preflight conflict leaves all files unchanged. Unsupported hosts return 501.

| Method | Path | Request and result |
| --- | --- | --- |
| GET | `/worktrees` | Returns `session_id` and `items` for the current session. Use `?all=1` for cross-session inventory with session, Git registration and change status. |
| GET | `/worktrees/{id}/diff` | Review `patch` (empty if absent) or decode `patch_base64` for non-UTF-8 pages. Pass `next_cursor` as `cursor` until the last page returns `patch_id`. |
| POST | `/worktrees/{id}/apply` | Send `{"patch_id":"<digest from diff>"}`. Returns `applied`, false for an empty patch. Writes files without committing. |
| GET | `/worktrees/{id}/verify` | Returns `verification` with `empty`, `forward` and `reverse`. Reverse alone indicates that the patch can be undone. Run tests separately. |
| POST | `/worktrees/prune` | Send `{}` for a preview of orphaned copies in the current repository, `{"execute":true}` to recheck and remove eligible copies, or `{"discard_target":"session/task"}` to permanently discard one orphan. Mutually exclusive. Each item includes `status` (`eligible`, `retained` or `removed`), a path and optional `reason`. |
| DELETE | `/worktrees/{id}` | Removes a clean copy and returns `removed: true`. Only send the optional JSON body `{"discard":true}` to deliberately discard all contents. Removal prevents resume. |

Current-session items may include task `title`, task `status`, `repository` and a `summary` saved at handoff or application. Counts (`files`, `added`, `deleted`, `binary`) are relative to the initial checkout. The `state` is `none`, `changed`, `applied` or `unknown`. A checkout delta (`changed`, formerly `pending`) is independent of task completion and may already have been integrated manually. Treat missing summaries as unknown. The optional `applied_patch_id` identifies the last applied patch. When an agent integrated only a subset, this digest covers that subset and the summary remains `changed`. Later edits do not refresh this record. Use `verify` to check current files.

Apply returns 409 if any target lies outside the writable roots or needs additional write or edit approval. Diff pages are at most 256 KiB before encoding. A changed patch invalidates the cursor and digest. Restart review on conflict. If application reports a checkpoint failure, verify the workspace before retrying. [Headless equivalents](STREAM_JSON.en.md#control-envelope-and-methods)

## Tasks and background management

Details and mutations require `?session_id=<parent-id>`. Lists without a session ID use the session selected at request start. `waiting_dependencies` consumes no execution slot. Unsuccessful upstream work leaves its dependent `blocked`.

| Method and path | Parameters and behavior |
| --- | --- |
| `GET /tasks` | List across sessions with `all=1`. Accepts `offset`, `limit` (1–1000), `query` and `status`. |
| `GET /tasks/{taskID}/history` | Page with `before` and `limit`. |
| `GET /tasks/{taskID}/attempts` | Page with `before` and `limit`. |
| `GET /tasks/{taskID}/output` | Pass `sequence` and byte `offset`. The response rounds forward to a UTF-8 boundary and supplies `next_offset`. |
| `GET /tasks/{taskID}/search` | Pass `query`, message sequence `after`, and `limit` (1–100). Returns `hits`, `next`, `has_more`. |
| `GET /tasks/{taskID}/export` | Stream committed output as plain text. Check the `X-Export-Error` trailer for failure after streaming starts. |
| `DELETE /tasks/{taskID}` | Delete task and owned output. Active tasks and dependencies cannot be deleted. Retry is idempotent. |
| `GET /background` | Task state and cumulative usage. |
| `POST /background/{taskID}/append` | Append instructions with `{"text":"follow up"}`. |
| `POST /background/{taskID}/cancel` | Cancel one task. |
| `POST /background/{taskID}/retry` | Requeue a failed review only. |
| `POST /background/stop` | Stop coordination, tasks and queued requests for the session. |
| `GET /demands` | Persistent request inbox. |
| `POST /demands/{demandID}/resume` | Resume an unstarted request. |
| `POST /demands/{demandID}/discard` | Discard an eligible recovery record. |
