# Todos, subtasks and worktrees

[简体中文](TASK_GUIDE.md)

## Track progress with todos

Press Alt+P or enter `/todos` to view the active role’s checklist. Completed items record an outcome. Blocked or cancelled items record a reason. Sequential plans advance one current item at a time. Set `sequential: false` at creation to update independent items together. Resume with the saved `plan_id` after switching modes or restarting.

For example, ask the agent to list implementation and tests as separate steps. Tool callers create the plan with `todo_create` and send results by step number with `todo_update`:

```json
{"titles":["Update configuration","Verify installation"],"sequential":true}
```

```json
{"updates":[{"step":1,"status":"completed","result":"Configuration validated"}]}
```

## Inspect subtasks

Press Ctrl+G or enter `/tasks`. Select a task with the arrow keys, press Enter for details, `[` / `]` to switch attempts, p for tool calls, / to search output and e to export to a new file. Press a to toggle all sessions or d to confirm deletion. Active tasks and records under review or needed downstream cannot be deleted. Deletion preserves file changes, worktrees and recorded usage.

Tab switches to shell processes. Enter shows recent output, End follows it, s requests a stop and p opens the originating turn. A missing exit record appears as unknown status. `/background [id]` reports state, unread instructions, review deliveries and usage.

| Action | Command |
| --- | --- |
| Queue instructions for the next model request or stop one task | `/task-add <id> <text>`, `/task-stop <id>`, or + and x in the task list. |
| Retry a failed review using the recorded result | `/task-review <id>` or v in the overview. |
| Search or export tool output across attempts | `/task-find <id> [--after=N] <text>`, `/task-export <id> <new-file>`. |
| Inspect queued requests, resume an unstarted one or discard its record | `/inbox`, `/demand-resume <id>`, `/demand-discard <id>`. |
| Stop coordination, background tasks, queued requests and automatic reviews | `/tasks-stop`. Check the list before confirming. Completed changes remain. |

## Batch and resume

Standard accepts 1–100 independent items per batch with distinct output paths. Concurrency defaults to eight and is configurable with `max_concurrent_subagents`. Cancellation preserves existing writes. After a restart, resubmit unstarted Standard items and inspect actual changes before continuing interrupted Super Agent tasks. Resume with the task ID and original role. An `attempt_id` identifies one execution.

## Worktrees

Find the owning session with `/worktree list --all`. In that session, inspect `/worktree diff <id>` before applying changes with `/worktree apply <id>`. A conflict preserves the worktree. In a shared workspace, reread a file after a version conflict before editing it.
