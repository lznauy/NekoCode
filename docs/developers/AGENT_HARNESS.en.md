# Subtask execution and handoff

[简体中文](AGENT_HARNESS.md)

Synchronous `task` rejects the background options `tool_scope`, `inputs`, `after`, `fork_from` and `review_policy`, along with the retired `read_only` field.

`task_submit` accepts independent work. A `resume_id` preserves the task ID, context, workspace and capability ceiling. Omitting the title retains the original title. The task list counts logical tasks and keeps earlier attempts available. Similar titles never merge independent task IDs.

Without `max_steps`, workers check progress every 12 ordinary turns with a typical ceiling of 60. Shared call budgets can reduce the allocation. A new successful receipt anywhere in the interval permits continued work. Rechecks at the boundary preserve earlier progress. Each interval needs fresh evidence. A silent running process may receive one grace interval per attempt. Stalled work enters a `progress_checkpoint` handoff. Execution receipts indicate progress without proving acceptance. Explicit step limits, role ceilings and host budgets still apply. Synchronous tasks use their profile limit.

Read-only background reviewers own technical verification. Workers choose how to locate code and test claims. The runtime exposes searchable read previews without inferring search terms from the assignment. The coordinator checks scope and consistency for the current plan and asks its owner to resolve material gaps. Other plans can continue while this plan delivers.

For new Super Agent requests, the default role waits up to five seconds for MCP servers already starting before capturing its binding. Subsequent role changes remain subject to the existing authorization checks. Each tool call from the coordinator or a worker must supply one JSON object. The runtime compares decoded keys case-sensitively within each object. Duplicate keys, nesting beyond 64 levels or malformed arguments cause the entire batch to be rejected before dispatch. Each worker attempt allows at most one format recovery. Specify essential checks when delegating. Put outstanding requirements in `unfinished` and optional limitations in the answer.

Workers share a compact system prompt and retain project, role and skill instructions. Background attempts default to 60 steps without a call or token budget and up to 150 with one. A shared call budget also limits the default to the remaining ordinary calls, with a floor of 12 steps. Role limits and explicit step requests still apply. Each call requires separate admission.

At worker start, half the remaining ordinary calls (at least 12 steps) sets a sharing threshold. From that threshold onward, the worker checks for other pending tasks on the same budget before each ordinary turn. If any are pending, including queued or waiting work, the worker hands off. Hosts without peer visibility use the same conservative threshold. A lone worker can continue while progress and hard limits allow. Explicit step limits remain separate. Neither calculation spends calls or borrows from coordinator or emergency handoff reserves. When an ordinary request no longer fits the remaining token budget, a worker with prior work can attempt a report-only handoff under the same ledger.

After one text-only turn during ordinary work, the worker can still use tools. Returning to ordinary tool execution resets the miss counter. After two consecutive misses, the runtime exposes only the submission tool and explains how to reuse findings and identify remaining work. A missed stage handoff goes directly to report correction. Missed submissions, field validation failures and malformed report JSON share up to two retries per handoff sequence. The runtime counts retries for malformed ordinary tool arguments separately. All requests remain subject to the existing call and token budgets. If no correction budget remains, the worker returns a partial result with the unsubmitted text or draft.

The foreground agent and workers match receipts by effective tool name and call ID through the same batch check. Each tracks retries independently. Shell permission denials in one batch count once. A later batch with the same denial reason triggers at most one reminder. Matching tool, argument, error and output digests trigger one reminder per failure streak. Processes must have exited with a known exit code and complete output. Parallel batches, denials, cancellation and missing evidence break the streak. Task submission keeps its dedicated guidance. After repeated failure the first missed handoff gets field guidance. A different call or success restores the shorter reminder.

| `outcome` | Handoff and scheduling |
| --- | --- |
| `complete` | Delegated scope complete, with empty `unfinished`. Eligible for batch review. |
| `continue` | Save remaining work. `next_action` is optional. Batch as partial and let the coordinator decide whether to resume. |
| `blocked`, `decision` | Record the missing prerequisite or decision and promptly wake the coordinator with a partial result. |

Host errors and cancellation take precedence. A partial result cannot satisfy an `after` success dependency. New tasks default to batch review and may request immediate review. Resume preserves a saved `review_policy` when omitted. Legacy executors without an outcome retain their earlier behavior.

## Results and recovery

The coordinator groups results by `plan_id`. For complete handoffs, pass `results[].result_ref` directly to a downstream task via `inputs`. Incomplete reports provide `read_result` for reading the pinned attempt. A preview retains the file inventory only if the entire list fits. Worker-reported filenames do not establish integration into the target workspace.

The `nekocode_submit_result` tool accepts fields for the current execution mode. Read-only background workers can submit `outcome`, `summary`, `unfinished` and `next_action`. Background writers can also submit `files` and `verification_checks`. Synchronous foreground workers can additionally use `evidence` and `evidence_ids`. Every report requires an outcome and a nonempty answer. Background workers can send the answer alongside a single submission. The host uses this text for an omitted summary and retains both when they differ. Include risks and verification gaps in the answer.

Each `verification_checks` entry uses `name`, `status` and `evidence`. Name the target and describe the method, coverage, result and limitations in the evidence. Use `not_run` for checks you did not perform.

The host rejects a new submission containing undeclared fields and requests another submission using the current tool definition. Stored reports retain their risks, verification gaps and check metadata. Omitted evidence stays absent.

For a field correction, use the listed paths as literal JSON keys. If the second check was blocked by a missing dependency and only its status needs correction, send `{"verification_checks[1].status":"blocked"}`. Supply every requested field and leave accepted evidence unchanged. The merged list is limited to 32 checks and 32 KiB. A field correction that exceeds the limit can retry only the original fields. Exhausted retries leave unvalidated diagnostics. Text alone cannot mark a report successful.

Go hosts pass `RunOptions.Delivery` to `Agent.RunWithOptions`. Unset fields inherit `agent.WithDeliveryOptions`. The same `RunOptions` binds `Output`, `Interaction`, `ReviewGoal`, `OnGoalRetry` and `Preservation`. Goal review, retry and preservation callbacks belong to this run. Child tasks cannot inherit them through context. `JSONAnswer` unwraps valid JSON inside a fence or after a placeholder line. `VerbatimAnswer` preserves the reply. `ResumeWork` and `ReceiptOnly` require an unanswered tool turn with complete pairs under the current role. `FreshRequest` overrides recovery inherited from the host context. With neither field set, the agent runs a normal turn and preserves the model response. User wording cannot enable recovery or JSON unwrapping.

Go hosts that use the tool executor directly install the run policy with `Executor.BindInteractionMode(snapshot)`. Call `defer restore()` immediately after successful validation to restore the previous policy on early exits during role checks, attachment checks or model calls.

When submitting a child task, set `cfg.ConfigurePermissions = parent.ChildPermissions()` on its `subagent.RunConfig`. The parent executor captures the policy and judge callbacks at submission. The child follows the original session’s live permission mode, so revocations still apply if the foreground switches sessions while the task is queued.

The main agent and each worker track repeated lookups independently. Two consecutive batches containing only repeated evidence trigger a single reminder per run. Rechecking remains available.

After a standalone worker report, a malformed single submission can be corrected by omitting the summary to reuse that report. Further ordinary tool use invalidates it. When field repairs run out, the full text summary and any distinct accompanying answer remain unvalidated. Repeated malformed submissions leave the report available for coordinator review as partial work. The coordinator checks gaps relevant to the request and must never assume checks passed.

Include files, checks and risks where applicable. Each structured check requires only `name`, `status` and `evidence`. The host validates optional fields when supplied. An omitted scope or limitation gives no assurance of full coverage. Outcomes `continue`, `blocked` and `decision` require actionable `unfinished` items. Only `blocked` and `decision` also require `next_action` to identify a prerequisite or choice. A `complete` report cannot list unfinished work. Completion alone proves no check passed. Record environmental limits and unverified assumptions in the answer. For synchronous workers the parent checks up to 16 `evidence_ids` against the task and attempt. A match establishes provenance only.

Runtime persists the attempt identity before starting the executor. `BackgroundWork.Run` returns a `BackgroundResult` with its `Review`. Immutable per-attempt records in `background-results/` are limited to 8 MiB each. `background.json` stores references and bounded previews. Failed or oversized writes settle as failed. After the record commits, a notification failure retries delivery only.

On restart, match the canonical attempt record to reconstruct a committed settlement. Uncommitted work stays interrupted without replay. Cancellation does not wait for the storage lock. Settlement ownership marks the cancellation boundary. Test admission failure, shutdown between commit and delivery, legacy and corrupt records, and partial dependencies. [Coordination and paged reads](INTERACTION_MODES.en.md)

The model can check the original using an archived reference. Summary paths grant no read access. A fresh execution cannot replace missing historical evidence.

## Worklines and review context

Use the background receipt’s `plan_id` as the exact `plan_id` filter in `task_list` for one parent session. Legacy `group_id` is accepted unless the two values conflict. Role and group filtering precede sorting and pagination. Review turns receive task references for their own group. Legacy notifications without a group rely on the inventory in the notice. User turns retain session-wide visibility. Filtering changes neither permissions nor scheduling.

In `task_list`, `latest_attempt` includes `id`, `seq` and `status`. It includes a nonempty result only when the next attempt is queued or the result differs from the task result. The tool compares the supplied results before clipping previews. The runtime API retains the full attempt prompt and usage.

Model-facing items and `group_review` use `plan_id`. HTTP and Headless retain `group_id`. For `task_list`, `task_result`, `evidence` and `context_refs`, pass the returned `next_call` unchanged to the same tool. Even an empty page can have a continuation. Access is checked on each read.

`result_ref` and `reported_files` belong to the current terminal attempt. When an inventory is available, `reported_file_count` gives its size. The preview keeps whole paths of up to 256 bytes from the first eight entries. Neither a missing inventory nor a worker’s claims establish workspace state. Read the full handoff with `task_result` and delegate integration checks where needed. Start with `id` or `result_ref`, optionally pin `attempt_id`, and pass `next_call` verbatim for the next page.

`task_list(attention_only=true)` and `GET /tasks?attention_only=true` filter current states before pagination. Approval and question waits take precedence over failed review delivery, followed by task failures, blocks, unavailable records and partial handoffs requesting a decision or reporting a block. Routine continuations, queues and pending review alone do not trigger attention. A worker’s `next_action` is advisory. The TUI refreshes a resolved detail from the same read, scoped to parent, task, role visibility and group. This detail stays outside page counts and HTTP responses.

## Delivery summary

The host counts structured evidence before trimming the handoff and persists `reported_evidence` with the attempt receipt. Legacy receipts can recover check counts only from complete reports. List queries build `group_review` after role and group checks and before other filters or pagination. Notifications cover eligible group tasks still retained by the scheduler. Results delivered in the current notice are excluded from pending delivery. The two views can cover different histories.

- `active` includes queued tasks and interaction waits. `incomplete` counts inactive tasks outside completed status. `pending_delivery` and `failed_delivery` describe review notifications.
- `without_checks` counts completed or partial tasks without available structured checks. Failed checks bring completed tasks into focus. Unrun checks and verification gaps remain in the report. These signals do not require manual acceptance or change execution status or dependency semantics.
- `files` sums reported path entries across tasks. `isolated_file_tasks` counts isolated tasks reporting files. These counts cannot establish integration or authorize retries, merges or approval bypasses.

## Super Agent decision boundaries

- The tool parses arguments. Both the tool and host call `TaskSpec.ValidateBackground` for cross-field constraints. Resume by task ID and use `attempt_id` for an exact report lookup. An unknown ID directs the caller to `task_list` without scanning task history.
- The scheduler owns delivery. Known states use `delivery`. Snapshot loading reconciles historical acknowledgements. Saving projects `notified` for older readers. Unknown states retain their original value and acknowledgement.
- Tool policy identifies a wait target from the result and scheduler-provided task ID. The scheduler checks readiness and report completeness together for that task. Yielding after a report read requires a complete successful handoff. Repeated attempts to resume a pending task also require that task to remain ready for delivery. Another task in the same plan cannot satisfy this check.
- The foreground checks user input, corrections and open checklist work. Stable handoff instructions live in `agent/mode/super_agent.md`. Completion notices supply batch-specific status and evidence.

## Continuation and repeated issues

Before trimming a structured report, the scheduler hashes its outcome and non-passing structured checks only when such checks exist. Free text does not participate. Check identity includes status, name, method, entrypoint and scope. Ordering, duplicate entries, summaries and log changes do not affect comparison. Only adjacent attempts with distinct IDs on the same task under the same role configuration can extend a match. Replaying one receipt does not increase the count. Missing history starts a new comparison.

`same_issues_attempts` appears only for the current attempt after at least two matching reports. It prompts a comparison of evidence and cannot establish lack of progress. Follow-up cues use only the newly delivered batch. Older failures alone do not trigger fresh repair guidance. When the preview budget runs out, the notice retains the outcome, available check counts and a pinned read request. The coordinator remains responsible for authorization, ownership and sufficiency of evidence.

## Background workline scheduling

Slot accounting uses the parent session and group ID. Legacy ungrouped tasks share one line per session. Only queued tasks with executable callbacks compete for admission. The scheduler compares current occupancy, waiting turns and submission order. When occupancy and waiting turns tie, other lines precede the most recently admitted line. A turn advances only after the admission receipt is saved. Cancellation of a running task releases capacity when execution exits and settles.

Resuming a task assigns a fresh submission sequence while preserving its history position. Review selects eligible results in submission order and retains group, role, budget and batching constraints. Scheduling turns and submission sequences are local to the scheduler. After restart, pending receipts retain their stored order and interrupted executions are never replayed automatically.
