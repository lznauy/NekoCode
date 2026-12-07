# Subtask execution and handoff

[简体中文](AGENT_HARNESS.md)

`task_submit` accepts independent work. `resume_id` reuses the task, context, workspace and capability ceiling. `max_steps` limits ordinary model turns in one attempt. The background default is 12. Synchronous tasks use their profile limit. Handoff occurs at a complete tool-batch boundary. The delegation or skill defines quality criteria.

| `outcome` | Handoff and scheduling |
| --- | --- |
| `complete` | Delegated scope complete, with empty `unfinished`. Eligible for batch review. |
| `continue` | Save remaining work and `next_action`. Batch as partial and let the coordinator decide whether to resume. |
| `blocked`, `decision` | Record the missing prerequisite or decision and promptly wake the coordinator with a partial result. |

Host errors and cancellation take precedence. A partial result cannot satisfy an `after` success dependency. New tasks default to batch review and may request immediate review. Resume preserves a saved `review_policy` when omitted. Legacy executors without an outcome retain their earlier behavior.

## Results and recovery

A handoff includes summary, evidence, files, checks performed, risks and `unfinished`. Record environmental limits and unverified assumptions in `verification_gaps`. The parent checks up to 16 `evidence_ids` against the task and attempt. A match establishes provenance only.

Runtime persists the attempt identity before starting the executor. `BackgroundWork.Run` returns a `BackgroundResult` with its `Review`. Immutable per-attempt records in `background-results/` are limited to 8 MiB each. `background.json` stores references and bounded previews. Failed or oversized writes settle as failed. After the record commits, a notification failure retries delivery only.

On restart, match the canonical attempt record to reconstruct a committed settlement. Uncommitted work stays interrupted without replay. Cancellation does not wait for the storage lock. Settlement ownership marks the cancellation boundary. Test admission failure, shutdown between commit and delivery, legacy and corrupt records, and partial dependencies. [Coordination and paged reads](INTERACTION_MODES.en.md)
