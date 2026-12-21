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

## Recover a missing final answer

In the same session, describe what to do next. For example, ask the model to reuse earlier results and check only unfinished steps, or to summarize existing evidence without calling tools. The model interprets these requests in context. Phrases like `continue` and `receipt only` do not switch execution modes or disable tools.

Allow time for verification if the workspace may have changed. Prior results cannot restore file access or apply worktree changes.

## Ask a question during a run

In the terminal, enter `/btw Which production release did you read earlier?` and press Enter. Esc cancels the question while it is running or closes the answer panel afterward. The exchange stays outside the main conversation and sends no instructions to the running task.

Each question makes a separate model request with a 90-second timeout. It sees excerpts from recent conversation and completed tool batches captured at submission. It cannot reread files, inspect live state or perform actions. Ask the main task to verify current results when freshness matters.

## Browse tasks

In Standard or Super Agent mode, press Ctrl+G or enter `/tasks`. Use ↑↓ to select, Enter to open and Esc to go back one level. Tab switches between tasks and shell processes.

Super Agent shows current progress in the sidebar on wide screens or above the composer on smaller screens. Requests waiting for approval or an answer take priority. Finished tasks remain available in Ctrl+G.

| Current view | Enter opens |
|---|---|
| Requests | Tasks for the request, or the overview for a standalone task |
| Tasks for a request | Selected task overview |
| Task overview | Execution activity |
| Activity | Selected tool call |

The current session lists background tasks together by request. Each row shows the original request when available and the completed and total task counts. The main composer submits a new request. From the task overview, press `+` to add instructions or `x` to request a stop. Once an isolated task finishes, `w` shows its diff and `i` checks the patch. Both checks leave changes unapplied.

### More actions

Press `?` in the list for shortcuts, `/` to search individual tasks or `a` to browse all sessions. Press `d` on an individual task to confirm deletion. Active tasks and records under review or needed downstream cannot be deleted. Deletion preserves current workspace edits and recorded usage.

In the overview, press `[` or `]` to switch attempts. In activity, press `/` to search output or `e` to export it to a new file.

When the current history page contains handoffs, press `?` in activity to see the latest entries first. A rejected handoff includes the original submission and the reason. Incomplete attempts mark submissions without a receipt as unconfirmed drafts. Press `c` to copy the full panel or Esc to return to the selected call. Press Esc again to return to the overview.

Press `f` to focus on tasks that need attention. Press it again to clear the filter. Combine it with group, search and session filters. Within each session, approval and question waits come first. The list also includes dependency blocks, failures, unavailable records, failed review delivery and worker-reported blocks or decisions. Task details show the worker’s suggestion. A task that resumes running leaves the filtered list while its open detail stays live. Tasks can still be running or awaiting review when the list is empty.

Open a request to list its task names and statuses. Duplicate names include short IDs. Press `?` for shortcuts or `v` for execution statistics and the group ID, then Esc to return to your selection. Search, pagination and `f` filter the list while statistics still cover the full group. Checks, gaps, risks and files come from worker reports. A file can appear in more than one task. Verify that changes from isolated workspaces reached the intended workspace. A completed task still appears in focus when it reports failed, blocked, unrun or unknown checks, or explicit verification gaps. Press Enter for task details. Tasks without recorded checks are counted separately.

When consecutive attempts of the same task report the same open issues, its details show the count starting with the second attempt. A routine continuation also appears under `f` at that point. Logs and summaries may change while the same work or checks remain open. The coordinator receives a cue to compare evidence, reuse results, change the verification approach or explain a blocker. The cue does not stop the task.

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

Super Agent task groups share the background concurrency limit. A single task group can use every free slot. When several groups have runnable work, the next slot goes to a group using fewer slots. Ties favor groups that have waited more scheduling turns. Active workers keep running. A resumed task queues according to its new submission, and tasks waiting on dependencies use no execution slots.

## Worktrees

The parent agent reviews isolated edits, resolves conflicts, integrates the selected changes and tests the result in the current workspace. Task completion leaves edits in the task checkout. The agent’s worktree tools try a three-way merge for divergent text. They can apply independent files while leaving conflicting paths for the parent agent to resolve. No commit is created.

When a worker deletes a file that the snapshot inherited with local edits or additions, the agent’s automatic merge keeps the original and reports a conflict. The merge also skips files recreated at paths you had already deleted or moved. Git identifies renames. To restore a file intentionally, review the patch and apply it manually. Files whose local content would change during Git line ending conversion stay pending for review.

Open `/worktree` in the terminal to see tasks, snapshot origins and last recorded change counts. Use the left and right arrow keys to select an action and Enter to run it. Diff is the default for completed tasks. Previously applied means the patch was written at some point. A resumed task rechecks that patch at handoff. The panel does not track later edits or undo in real time. Use `/worktree verify <id>` for a read-only check. A reverse-only match means Git can undo the patch. Run tests separately.

For manual intervention, find the repository and session with `/worktree list --all`. In that session, inspect `/worktree diff <id>` before applying changes with `/worktree apply <id>`. If manual preflight detects a conflict, the entire patch stays in the checkout and the current workspace remains unchanged. Every target must be inside a writable root and permitted by both write and edit rules.

Completed tasks retain their checkouts for resume. Deleting a task record or session only reclaims checkouts in this repository that still match their initial state and have no previous application record. Inherited snapshot edits are excluded from task counts. Cleanup compares file contents against the bytes originally checked out, so even a line ending change preserves the checkout. A changed index or HEAD, extra files (including ignored files), an active checkout or missing initial file or index records on older copies also prevent cleanup. The normal `/worktree remove <id>` command also checks the initial file digest.

Run `/worktree prune` in the original repository to preview orphaned copies, paths and retention reasons. `/worktree prune --apply` checks again and removes only eligible copies. To permanently discard one orphan after inspecting its files, run `/worktree prune --discard <session>/<task>` using the exact pair shown in the preview. This also discards unapplied edits and ignored files.
