# Work mode execution boundaries

[简体中文](INTERACTION_MODES.md)

`mode.Definition` contains the prompt and a per-run `Snapshot`. At admission, Runtime captures ID, Version, Role, Strategy and ToolPolicy and checks them against the full built-in definition. Unknown or altered snapshots are rejected. The dynamic `runtime_policy_state` is separate from the base system prompt. [Selecting and overriding a mode](../users/tasks/INTERACTION_MODES.en.md)

| ID | Role | Strategy | ToolPolicy |
| --- | --- | --- | --- |
| `standard` | `general` | `direct` | `all` |
| `plan` | `planner` | `direct` | `read_only` |
| `super-agent` | `coordinator` | `delegated` | `coordination` |

The registry replaces a tool’s implementation, schema and metadata as a single entry. Mode checks run before tool hooks, preview and dispatch. Plan uses `PlanAllowed`. Super Agent offers coordination tools to its coordinator. Workspace, sandbox and permission checks still apply. A new mode needs a registry definition, prompt, policy, host binding and restore validation. Test direct execution, previews, cancellation and cleanup. [Mode definitions](../../mode)

## Background submission, dependencies and results

`task_submit` uses the executor role and captures tools, workspace and MCP connections at submission. `required_tools` declares prerequisites. `read_tools_only` excludes shell, writes and MCP. Worktree executors have no MCP binding. Resume reuses the original bindings and capability ceiling. Lower approvals cannot replay higher-privilege private history. Background workers cannot create subtasks.

`inputs` explicitly shares version-bound `result_ref` values. `after` accepts distinct, previously admitted task IDs in the same parent session, excluding self. The combined inputs and dependencies limit is eight. Waiting consumes no worker slot. All upstream tasks must succeed to pass terminal results downstream. Failure, partial completion or cancellation blocks dependents. Resume cannot add dependencies.

Notifications use `group_id` to identify the request and include `group_tasks` and `pending_tasks`. Report bodies share a 64 KiB budget. For `result_complete=false`, call `task_result` with `read_result` and follow `next_call` until `has_more=false`. Verification checks retain entry point, scope, method, status and limitations. `workspace_base` pins the working copy baseline and `source_head` identifies the original commit. [Handoff state and persistence](AGENT_HARNESS.en.md)

## Scheduling and recovery

`delivery=pending` waits for an idle coordinator and `claimed` marks a review in progress. Retrying failed notification queues review only. `background.json` persists receipts and usage. Accumulate per-attempt deltas and retain spent usage for deleted tasks. Foreground switches do not change the owning parent session. Release each resource lease once on admission failure, cancellation, dependency failure or completion. Restart preserves interrupted and pending states without replaying writes. [User controls](../users/tasks/TASK_GUIDE.en.md)
