# Work mode execution boundaries

[简体中文](INTERACTION_MODES.md)

`mode.Definition` contains the prompt and a per-run `Snapshot`. At admission, Runtime captures ID, Version, Role, Strategy and ToolPolicy and checks them against the full built-in definition. Unknown or altered snapshots are rejected. The dynamic `runtime_policy_state` is separate from the base system prompt. [Selecting and overriding a mode](../users/tasks/INTERACTION_MODES.en.md)

| ID | Role | Strategy | ToolPolicy |
| --- | --- | --- | --- |
| `standard` | `general` | `direct` | `all` |
| `plan` | `planner` | `direct` | `read_only` |
| `super-agent` | `coordinator` | `delegated` | `coordination` |

The registry replaces a tool’s implementation, schema and metadata as a single entry. Mode checks run before tool hooks, preview and dispatch. Plan uses `PlanAllowed`. Super Agent uses `CoordinatorAllowed` for coordination and worktree tools plus the built-in `read`, `edit` and `write`. The coordinator can batch reads of known workspace files. The prompt recommends a small set without a numeric limit. Replacement tools do not inherit registration flags. Role restrictions still apply. Coordinators can integrate changes and resolve conflicts directly. The coordinator uses a restricted `shell` implementation and schema via `CoordinatorTool`. Checks run offline in the native Linux sandbox with a read-only workspace. They default to disposable temporary storage and build caches with a 120-second foreground timeout. The coordinator’s verification shell defaults to `set -e` and reports the command’s exit status. Handle expected nonzero exits explicitly. Execution fails if the sandbox is unavailable. Background tasks handle implementation, searches, independent reviews and commands requiring workspace writes or network access. For shared edits use `isolation=shared` and `tool_scope=general`. Resuming a read-only task preserves its permissions. Workspace, sandbox and permission checks still apply. A new mode needs a registry definition, prompt, policy, host binding and restore validation. Test direct execution, previews, cancellation and cleanup. [Mode definitions](../../agent/mode)

## Background submission, dependencies and results

`task_submit` uses the executor role and captures tools, workspace and MCP connections at submission. The optional `required_tools` checks prerequisites before dispatch. Omitting it preserves existing permissions and tool limits. `read_tools_only` excludes shell, writes and MCP. Worktree executors have no MCP binding. Resume reuses the original bindings and capability ceiling. Lower approvals cannot replay higher-privilege private history. Background workers cannot create subtasks.

Use `tool_scope=inspect` for read-only Git analysis. It defaults to the current workspace and exposes local reads and an offline shell. The native Linux sandbox recursively freezes mounts including the workspace, `.git` and `/tmp` before command execution. There is no persistent scratch, file editing, web access, language service or MCP. Unsupported kernels fail the command without host fallback. Resumes and forks inherit this restriction. The runtime still saves session records and tool output, and explicitly requested snapshots create Git metadata. Use `read_tools_only` for file reads without commands. An inspect shell call with `verify=true` mounts a fresh private filesystem after the read-only freeze. Use `$TMPDIR` for fixtures. Go temporary files and the Go build and XDG caches point there. Create and run the check in the same command. Cleanup follows process exit, including asynchronous commands. Use `general` for tests that must write into the project.

`inputs` explicitly shares version-bound `result_ref` values. `after` accepts distinct, previously admitted task IDs in the same parent session, excluding self. The combined inputs and dependencies limit is eight. Waiting consumes no worker slot. All upstream tasks must succeed to pass terminal results downstream. Failure, partial completion or cancellation blocks dependents. Resume cannot add dependencies.

Notifications identify the request by `plan_id`. The visible inventory combines this batch in `results` with other tasks in `group_tasks`. The counts in `pending_tasks` and `pending_reviews` cover the whole group. Report bodies share a 64 KiB budget. Full reports carry `review_complete` or `result_complete`. Only previews carry `read_result`. To retrieve missing evidence, pass it to `task_result` and follow `next_call` until `has_more=false`. Verification checks retain entry point, scope, method, status and limitations. `workspace_base` pins the working copy baseline and `source_head` identifies the original commit. [Handoff state and persistence](AGENT_HARNESS.en.md)

## Scheduling and recovery

`delivery=pending` waits for an idle coordinator and `claimed` marks a review in progress. Retrying failed notification queues review only. `background.json` persists receipts and usage. Accumulate per-attempt deltas and retain spent usage for deleted tasks. Foreground switches do not change the owning parent session. Release each resource lease once on admission failure, cancellation, dependency failure or completion. Restart preserves interrupted and pending states without replaying writes. [User controls](../users/tasks/TASK_GUIDE.en.md)
