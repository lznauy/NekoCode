# Architecture maintenance baseline

[简体中文](ARCHITECTURE_BASELINE.md) · [Overview](ARCHITECTURE.en.md) · [State ownership](ARCHITECTURE_BOUNDARIES.en.md)

This comparison uses the working tree before and after the December 14, 2026 refactor, including local changes. The [earlier model experiments](../../evals/docs/architecture-comparison.md) cover previous versions. New live measurements cover only Super Agent scheduling with two plans.

## Review of 16 modules

**10 modules return to routine maintenance, 5 have specific failure modes to monitor and 1 needs follow-up review.** Six of the previous eleven monitored modules now share a decision or have shed duplicate state. They join the four modules with distinct safeguards. Monitoring alone does not warrant another package split.

A single rating for model choices, host implementation cost and independent checks can overstate overengineering. Execution authorization and delivery acceptance both inspect evidence but prevent different failures. This review asks where the same fact is stored twice, where the same decision is made twice and whether removing a layer preserves observable behavior.

| Module | Action | Representative regression | Boundary and reason to revisit |
| --- | --- | --- | --- |
| [Super Agent](../../agent/mode/super_agent.md) | Review continuation | [Overlapping plans complete their own first steps](../../agent/todo_test.go) | [Live dispatch comparison](../../evals/docs/plan-overlap.md#读取后交付的真实模型对照) found no duplicate answers in either build. The new yield path did not trigger. One dispatch edited another active plan. The guard against implicit switching still needs live evaluation. |
| [Subagent Handoff](../../agent/subagent/internal/handoff/) | Monitor | [Size check after a field repair](../../agent/subagent/internal/handoff/correction_test.go) | A repaired table can still exceed 32 KiB. Review feedback and remaining space if this consumes all repair attempts. |
| [Evidence](../../protocol/task_evidence.go) | Routine | [Restart with full and clipped reports](../../runtime/internal/background/review_test.go) | Full reports supply their own counts. Store totals for clipped reports. Check attempt identity if notices disagree with totals before pagination. |
| [Agent delivery and recovery](../../agent/delivery_recovery.go) | Monitor | [JSON format from the originating request](../../agent/delivery_recovery_test.go) | Check run identification if repeated interruptions change the format or replay side effects. |
| [Compose](../../tools/compose/records.go) | Routine | [Named script input and errors](../../agent/compose_script_test.go) | Scripts receive strings directly. Keep in-script feedback and final validation. Check existing record formats before adding return types. |
| [Goal](../../internal/app/bot_goal_review.go) | Monitor | [Success cannot hide a blocked sibling](../../internal/app/bot_goal_test.go) | Trace lost call IDs if verified work repeatedly requires review. Reject expired or mismatched receipts. |
| [Background tasks](../../runtime/internal/background/coordinator.go) | Monitor | [Crash between publication and receipt](../../runtime/internal/background/coordination_regression_test.go) | Recovery suppresses automatic replay. Explicit retries can duplicate delivery. Check publication and client acknowledgment if this occurs. |
| [Context Manager](../../agent/contextmgr/request_budget.go) | Routine | [Incremental batches match complete requests](../../agent/contextmgr/internal/compaction/batches_test.go) | Reuse estimates only during planning. Recheck after history changes. Inspect rounding and carry reserves if a request overflows or drops records. |
| [Todo](../../agent/todo.go) | Monitor | [Mixed batches preserve failures and retry limits](../../agent/todo_progress_test.go) | If a waiting plan repeats corrections, distinguish failed synchronization, unfinished steps and newly dispatched work. |
| [Model Budget](../../agent/budget/) | Routine | [Concurrent calls preserve final capacity](../../agent/budget/budget_test.go) | Window size, calls and token balances constrain different resources. Check admission order if concurrency consumes the reserve. |
| [Tool Runtime](../../tools/executor/) | Routine | [Writes and edits retire only old versions](../../tools/executor/executor_integration_test.go) | Locks and checkpoints use the authorized path. Recheck target binding if proxy and direct access diverge. |
| [TUI](../../client/tui/internal/taskpanel/model.go) | Routine | [Three views share result precedence](../../client/tui/internal/taskpanel/activity_test.go) | Keep one replay cursor and preserve history selection. Check event ordering if late previews overwrite completed results. |
| [Policy / Decision](../../agent/policy/decision.go) | Routine | [Skip hooks removed during evaluation](../../agent/policy/hooks_test.go) | Check registration before execution and session and registration before writes. Revisit if retired callbacks can write state. |
| [Session / Checkpoint](../../session/commit.go) | Routine | [Rewind and restart preserve reserved numbers](../../session/checkpoint/checkpoint_test.go) | Read turns and the highest reserved number under one lock. Inspect the manifest and index if a number is reused. |
| [Runtime / Bot / Agent](../../runtime/internal/runhost/host.go) | Routine | [Expired host cannot cancel new session tasks](../../runtime/internal/foreground/run_test.go) | Commands and model calls share a host. Check the lease if callbacks can publish or cancel after completion. |
| [ACP / Headless / HTTP](../../runtime/capabilities.go) | Routine | [SSE lifecycle contract](../../adapter/http/events_contract_test.go) | Share payload checks. Retain host-specific call IDs, capability negotiation and SSE cursors. Revisit if hosts disagree on event meaning. |

**Keep the per-plan waiting instruction.** The [live comparison](../../evals/docs/plan-overlap.md) ran each of three scenarios twice per version, for 12 sessions. Removing “Wait only for this plan.” from the [mode prompt](../../agent/mode/super_agent.md) left the combined pass count at 7 of 12 plans per version. Three replies in the shortened version contained another plan’s result compared with zero in the original. The sample cannot establish causation.

The scheduler rejected all seven cross-plan resume attempts in the [follow-up trials](../../evals/docs/plan-overlap.md#续做复测). A fresh submission without an ID can still mix plans. Workers did not overlap in either current build session. The [early answer comparison](../../evals/docs/plan-overlap.md#提前答复复测) found that all 11 duplicate answers across 30 sessions started during dispatch. Neither prompt variant improved the combined checks. Preserve [completion notices](../../runtime/internal/background/result/notice.go) and the [live Todo check](../../agent/todo.go).

[Task list](../../tools/task/tool_task_list.go) compares results before clipping. The runtime adapter no longer decides which preview to omit. [The trial](../../evals/docs/plan-overlap.md#列表预览复测) did not support suppressing pending result previews.

[Retry trials](../../evals/docs/plan-overlap.md#连续续做复测) found that ten rejected resumes formed two streaks of four and six. The additional reminder was dropped. Replay reports both total calls and the longest streak without changing scores.

[Repeated pending resumes](../../evals/docs/plan-overlap.md#重复续做后等待通知) can now yield through the usual stop checks when the rejected `resume_id` appears in this run’s accepted receipts for the current plan, the host confirms pending work on that plan and no actionable checklist remains. The scripted coordinator used 4 calls instead of 13. The four live sessions did not trigger this branch.

After a standalone ID-only `task_result` lookup during dispatch, the [agent](../../agent/tools.go) can return progress through normal stop checks. The [scheduler](../../runtime/internal/background/service.go) must confirm a complete structured report ready for review in the same session, plan and role scope. The lookup does not claim it. Hosts without the optional `BackgroundReviewStatus` query keep the existing behavior. Pinned attempts, explicit pagination, mixed calls and notification turns bypass this path. See the [replay and integration tests](../../evals/docs/plan-overlap.md#派发阶段读取已完成报告).

[Checklist updates](../../agent/agent.go) use the foreground run's admissions even after another saved plan is selected or resumed. Selecting C after dispatching B does not authorize an implicit switch to a busy A. Reopen A explicitly before editing it. [Yielding after a read or rejected resume](../../agent/tools.go) requires the exact task ID in the current run's admissions and the original plan still selected. The host must also confirm the pending review or plan activity. See the [overlap regressions](../../evals/docs/plan-overlap.md#切换清单后仍按原请求核对派发记录).

## Coordinator and worker wording

The coordinator mode prompt and first-step example measured 2351 + 389, then 1740 + 216, then 1476 + 157 and 1476 + 127. The current pair measures 1529 + 127 UTF-8 bytes. The example omits both the title and the default isolation choice. The mode covers coordination and workspace safety. The unchanged `task_submit` definition (2739 bytes) covers individual isolation and dependency parameters. Tool descriptions affect [role history](../../internal/app/role_history.go), and executor instructions affect [worker bindings](../../internal/app/delegation/binding.go).

The [model request](../../agent/model.go) checks the tools exposed to this role. When `task_submit` is hidden, the agent skips the example and leaves submitted arguments untouched, including explicit `$request` references. Execution still checks permissions separately. After repeated invalid submissions, the [correction](../../agent/internal/toolpolicy/submission.go) suggests a prompt for independent work or the owner's ID for continuation. Look up the ID only if missing.

Super Agent omits the `task_submit` definition and example when the shared budget has at most one ordinary call left. The current request spends ordinary capacity first. Delivery and handoff reserves cannot start workers. Existing task queries retain their usual permissions. [Queue admission](../../runtime/internal/background/admission.go) rechecks the live budget to account for retries and concurrent workers.

On 2026-12-14, 56 local two-plan traces showed 52 rejected coordinator submissions. Seven exhausted the shared call budget. Five of those runs started with at most one ordinary call left. These historical counts give an estimate of coverage. The change in rejection rate remains unmeasured.

Worker guidance now identifies missing tools as a blocker and requests remaining tasks for incomplete outcomes. Compared with the earlier table below, four normal definitions grew by 17 bytes each. The two repair definitions, field sets, required fields and validation rules are unchanged.

[Completion notices](../../runtime/internal/background/result/notice.go) and [Todo closeout](../../agent/todo.go) use the same plan counts and pending-work check at dispatch. A notice asks for progress or delivery after verification. Step updates may omit `plan_id`. The agent binds them to the notification plan and rejects cross-plan updates. Instructions for fetching full reports appear only when a current result contains `read_result`.

For one completed plain-text report, instructions fell from 461 to 309 bytes on a settled plan and from 374 to 222 with another worker pending. Clipped reports now use 398 and 311 bytes respectively. A temporary comparison covered 32 combinations of status, clipping and pending counts. The aggregate SHA-256 prefix for the JSON trailers remained `12c0e8a42515`. A scripted model updated step 1 of two plans in sequence without plan IDs. Both results reached their intended plans.

```sh
go test -count=1 -v -run '^Test(DeliveryGuidanceFollowsCurrentPlan|NoticeOnlyAdvertisesDeliveredFormat|OverlappingNotificationsUpdateOnlyTheirOwnStep|CompletionCannotResumeAnotherDemandPlan)$' ./runtime/internal/background/result ./agent
go test -count=1 -v -run '^Test(CoordinatorInspectionForwarding|HiddenSubmitLeavesExplicitRequestUntouched|DefaultInspectionRequest|ExpandTaskRequest|SubmissionFailures|ReportToolSurface|SubmitToolSurface)$' ./agent ./agent/internal/toolpolicy ./agent/subagent/internal/handoff ./tools/task
```

### Todo progress and sequential updates

The [progress reminder](../../agent/tools.go) now uses 115 UTF-8 bytes instead of 341. It leaves the field rules to the tool definition. After six executed batches without a successful update, an eligible request can receive this reminder only if it exposes `todo_update` and no sync error is outstanding. Failed updates retain their own correction path. The measurement covers one reminder only.

The [plan context](../../agent/contextmgr/todo.go) and [validator](../../protocol/todo/plan.go) agree on one new completion per sequential update. A single call can finish the current step and start the next. Completing both in one call still rejects the entire update. Saved plans remain visible for explicit resumption.

The [Todo callback](../../agent/agent.go) applies each transaction and notifies the host after a successful save. The [batch observer](../../agent/tools.go) updates run-level sync status once after all tool results arrive. A mixed batch retains committed changes and the first Todo error (up to 512 UTF-8 bytes) in either call order. Repeating that batch cannot reset the two-correction limit. A later batch with at least one successful Todo call and no Todo error clears the failure. Other tools alone cannot clear it.

Keep separate counters for distinct events. A successful Todo call resets the progress reminder even in a mixed batch. The per-plan correction count resets when the number of completed steps exceeds its previous maximum. The run can also end with a partial report after an empty response or forced delivery, independently of Todo errors.

Both unfinished steps and failed writes now use [the same wait check](../../agent/todo.go) for ordinary notifications on the active plan. A notification with outstanding workers or reviews already directs the coordinator to wait. Otherwise, check [live activity](../../runtime/internal/background/service.go) for work started during the turn. Only hosts without that query use the run's per-plan dispatch records.

[Dispatch tracking](../../agent/tools.go) uses the [receipt accepted by the Bot](../../internal/app/bot_background.go). The agent keeps accepted task IDs by plan for the current run only. Successful resumes select the saved checklist. Forks leave the selection unchanged. Rejections leave ownership untouched. Custom runners bypassing the Bot should call `Agent.BackgroundAccepted` on successful sequential submission. Receipts without a plan ID do not justify yielding the current plan.

The [batch regression](../../agent/guidance_test.go) resumes A and B before a third submission fails on a host without live activity queries. Previously the original plan skipped correction and both resumed plans requested it. Now only the original plan needs correction. A separate case confirms that a fork owned by another plan cannot trigger an early yield for the current request.

While waiting, the agent spends no correction attempts. Text progress retains the failed write and unfinished items. Structured answers keep their format and the run summary carries `SyncFailed`. This does not schedule an automatic retry. Goal runs and writes outside the notification's plan still require reconciliation. [Progress reminders, delivery checks, closeout text and run summaries](../../agent/todo.go) share one plan scope check. If the notification has no plan ID or its ID differs from the active checklist, the agent retains sync failures and skips reminders, details and counts for that checklist. This rule also applies to forced closeout.

```sh
go test -count=1 -run '^Test(MixedTodoBatchRetainsFailureAndCorrectionLimit|SequentialAdvanceCanStartNextStep|SequentialChecklistRejectsBatchAndRecoversInAgentLoop|PlanProgress|TodoReminder.*|OverlappingNotificationsUpdateOnlyTheirOwnStep|CoordinatorSyncFailureKeepsDeliverySeparateFromProgress)$' ./agent ./tools/todo
go test -count=1 -run '^Test(NotificationWaitsForNewWorkBeforeTodoCorrection|NotificationSyncWaitIsScopedToPlan|NotificationYieldStillReportsFailedTodoWrite|NotificationCannotRequestWorkFromAnotherChecklist|ResumeAfterNextAttemptFinishesDuringNotification)$' ./agent ./runtime/internal/background
```

## When to split a module

Identify a decision duplicated across components or a dependency that forces unrelated edits. Record who owns the state, who makes the decision and what the model sees before and after the change. Start with files in the same package. Extract an internal package when the rules can run and be tested with their own inputs and outputs. Use file length and subjective ratings only as leads for investigation.

| Entry point | Ownership and behavior to preserve |
| --- | --- |
| [Handoff](../../agent/subagent/internal/handoff/) | The package defines the tool, parses reports and merges corrections. Only rejected fields may change. Preserve accepted evidence and accompanying text. The engine controls retries, history and budgets. |
| [Background submission](../../internal/app/bot_background.go) | [Origin resolution](../../internal/app/bot_background_origin.go) separates new, resumed and forked tasks. Forks inherit tool limits. Resumes also [check the execution binding](../../internal/app/bot_background_access.go). The [worker](../../internal/app/bot_background_worker.go) reads dependencies after admission and releases its checkout lease and child session on exit. |
| [Task browser](../../client/tui/internal/taskpanel/model.go) | Runtime selects the current attempt and report. TUI handles [history](../../client/tui/internal/taskpanel/history.go), [subscriptions](../../client/tui/internal/taskpanel/subscription.go), [selection](../../client/tui/internal/taskpanel/selection.go) and [rendering](../../client/tui/internal/taskpanel/transcript.go). Late events cannot reopen a past attempt. |
| [Command panel](../../client/tui/internal/commandpanel/model.go) | The [directory](../../client/tui/internal/commandpanel/directory.go) owns menu navigation and session selection. The panel handles [keys](../../client/tui/internal/commandpanel/keys.go) and the [inbox](../../client/tui/internal/commandpanel/inbox.go). Task forms and slash commands share [execution and pagination](../../client/tui/internal/taskpanel/actions.go). The host routes focus and ignores results for replaced panels. |
| [Delivery](../../agent/delivery_format.go) and [goals](../../internal/app/bot_goal_review.go) | Normalize text separately from stream updates. Forced delivery cannot trigger another call. [Acceptance evidence](../../internal/app/bot_goal_evidence.go) must match the current execution. |
| [References](../../agent/contextmgr/record_references.go) | The manager checks role and artifact integrity under its lock. [Rendering](../../agent/contextmgr/references.go) applies the budget. A path in a summary cannot create a receipt. |
| [Compose](../../tools/compose/compose.go) | The tool selects the program. The [VM](../../tools/compose/vm.go) owns execution and bindings. [Records](../../tools/compose/records.go) handles persistence, sources and previews. |

## Task forwarding and per-turn handoff

Foreground workers [check the execution and workspace binding](../../internal/app/delegation/binding.go) before restoring history and starting an attempt. After the attempt starts, foreground and background workers share [BindAttempt](../../internal/app/delegation/run.go) for attempt identity, history references and checkpoint callbacks. Background workers report usage only after a successful checkpoint. Each path still configures its own skill source and permission inheritance.

[Reading the current attempt ID and sequence](../../session/subagent.go) returns two values directly. A temporary Go benchmark used 100 context messages and 300 transcript records, all zero-valued. Across three runs, allocations per identity lookup fell from about 321 KB in five allocations for the snapshot copy to zero. This measures identity lookup alone. Resuming a task still takes a separate copy of its context.

The [coordinator](../../agent/model.go) resolves `task_submit` prompts before recording history, applying policy and dispatching calls. Only a single fresh first-step inspection inherits the request by omission. Explicit `$request` must occupy the first line. Resuming a task does not resend the request through this marker.

The host supplies [recovery options](../../agent/delivery_recovery.go) through `RunOptions.Delivery` or `WithDeliveryOptions`. Only the latest unanswered turn with complete tool call and result pairs under the same role qualifies. An interruption marker must share the preceding result’s run and role. Background notifications, requests with images and automatic goal continuations cannot activate recovery.

[Recovery requests](../../agent/delivery.go) skip the first-step delegation example. Resumed work includes guidance to reuse evidence and avoid repeating side effects. Only requests with `task_submit` mention task IDs. Both `ReceiptOnly` and reserved final calls disable tools. Final delivery and step-limit synthesis carry the latest approved desktop observation while access remains available. Images and descriptions stay in transient messages.

[Answer formatting](../../agent/delivery_format.go) unwraps a valid JSON payload only with explicit `JSONAnswer`. Recovery and background notifications never infer formatting from conversation history.

| Recovery message | Previous UTF-8 bytes | Current UTF-8 bytes |
| --- | ---: | ---: |
| Delegation available | 424 | 353 |
| Delegation unavailable | 424 | 291 |
| Delivery only | 429 | 402 |

These figures cover one message. Scripted tests check instructions against available tools. Live model calls and task success rates were not measured.

The [worker request builder](../../agent/subagent/model.go) reads phase, standalone answer and correction draft directly from the current run. The tool definition and history write share the same report options. The [correction module](../../agent/subagent/internal/handoff/correction.go) selects instructions and context together. A missing summary requires the original task. Other repairs see only relevant excerpts.

Temporary comparisons gave identical aggregate SHA-256 prefixes before and after the change. The 1680 forwarding cases yielded `d628ff8bc202`, and the 144 worker requests yielded `ab037c693b6f`. Worker cases varied phase, foreground execution, review mode, saved answer, skills and correction type. The following tests cover key branches.

```sh
go test -count=1 -run '^Test(BindAttemptCheckpointsBeforeReportingUsage|SubagentCompletionForwardsEvidenceWithAttemptIdentity|ForegroundWorktreeRejectedResumeKeepsPreviousAttempt|SubagentAttemptsPreserveResultsUsageAndRanges)$' ./internal/app/... ./session
go test -count=1 -run '^Test(CoordinatorInspectionForwarding|DeliveryRecoveryRequiresUnansweredPair|CallbackJSONFormatBelongsToOriginatingRun|ExplicitCallbackFormatSkipsOriginalRequest|RecoveryGuidanceFollowsAvailableTools|DeliveryRecoveryAfterReload|UnansweredToolRequestTracksSettledBatches)$' ./agent ./agent/contextmgr
go test -count=1 -run 'Test(ExpandTaskRequest|DefaultInspectionRequest|MissingSummaryCorrectionKeepsDelegatedTask|HandoffCorrectionBlocksOrdinaryToolsAndKeepsRetryLimit|CorrectionCannotReplaceValidEvidence)$' ./agent ./agent/subagent
```

## Reproducing the handoff measurements

Run the command below from the repository root. The test checks top-level field counts and logs byte counts and SHA-256 for each JSON-encoded tool definition. Provider framing, prompts and responses are excluded.

```sh
go test -count=1 -v -run '^TestReportToolSurface$' ./agent/subagent/internal/handoff
```

| Case | Fields | Earlier bytes | Earlier SHA-256 prefix | Current bytes | Current SHA-256 prefix |
| --- | ---: | ---: | --- | ---: | --- |
| background_read | 4 | 754 | cb047d320405 | 771 | 3db1d6b0ab4b |
| background_write | 6 | 1353 | f19a3367f527 | 1370 | cedd5f9d552b |
| foreground | 8 | 1560 | 4ca0f2353565 | 1577 | 115730eb5fdd |
| saved_answer | 6 | 1355 | 84867b7fa815 | 1372 | a7ce4d541d03 |
| summary_repair | 1 | 231 | a824a1b6d17c | 231 | a824a1b6d17c |
| status_repair | 1 | 322 | 8a80e7b057a6 | 322 | 8a80e7b057a6 |

The earlier measurements were identical before and after the package split. The current measurements include the subsequent wording change. Both repair definitions remain unchanged.

### Verification check repairs

The [validator](../../agent/subagent/internal/handoff/verification.go) counts valid checks toward the byte limit. It validates the merged list again against the limits of 32 checks and 32 KiB. If an indexed correction crosses the limit, the retry stays confined to the original fields. The regression covers a shorter ninth entry succeeding and a replacement that discards eight failed checks leaving a partial result.

Check rows expose only `name`, `status` and `evidence`. The individual first-row repair tools serialize to 271, 322 and 279 bytes respectively. These figures cover the JSON tool definition alone. Undeclared fields do not get a repair tool.

Local historical samples came from `evals/runs/*/trials/*/trace/events.jsonl`. After deduplication by `non_execution.id`, 7 of 83 `tool_blocked` events for `nekocode_submit_result` contained error paths for legacy check fields. These rejections span versions and cannot establish usage across all reports.

```sh
go test -count=1 -run '^Test(RejectedCheckFieldCannotReopenOtherEvidence|VerificationCheckByteLimitAfterRepair|CompactCheckRepairsExcludeUndeclaredMetadata)$' ./agent/subagent/internal/handoff
go test -count=1 -run '^Test(UndeclaredHandoffFieldsNeverOpenARepairTool|UnknownCheckKeyCannotReopenAnAcceptedDraft|OversizeRepairNeverUnlocksTheOtherChecks|StoredReportRetainsMetadataAndLimitations)$' ./agent/subagent
```

## Background stop and recovery

The [task receipt](../../runtime/internal/background/state/receipts.go) answers two separate questions. `InFlight` covers active workers and claimed reviews for coordinator and remote goal checks. `Unsettled` also includes unclaimed reports and failed deliveries. It drives the stop menu, the batch stop operation and session settlement. A worker may still be running after a stop request. A failed delivery remains available for explicit recovery and cannot trigger automatic replay.

| Task state | InFlight | Unsettled | Session settlement for this task alone |
| --- | --- | --- | --- |
| Worker waiting for dependencies | Yes | Yes | pending |
| Finished, report unclaimed | No | Yes | pending |
| Review claimed | Yes | Yes | pending |
| Finished, delivery failed | No | Yes | delivery_failed |
| Worker stopped running and delivery stopped or acknowledged | No | No | settled |

[Batch stop](../../runtime/internal/background/stop.go) leaves acknowledged receipts with unknown delivery values intact. Single cancellation, batch stop, shutdown and [orphan recovery](../../runtime/internal/background/state/recovery.go) clear stale queue reasons when interrupting a task. Orphan recovery marks a claimed review as failed, preserving the explicit retry requirement.

```sh
go test -count=1 -run '^Test(BatchStopPreservesAcknowledgementsAndClearsQueueReason|TaskSettlementAndOrphanRecovery|SettlementPrecedenceAndLegacyReceipts|RecoveredClaimRequiresExplicitReviewRetry|BatchStopOnlyOfferedForUnfinishedSessionWork)$' ./runtime/internal/{background/state,background} ./client/tui
```

## Background submission and cleanup

[Executor role discovery](../../extension/extension_agents.go) and [worker tool selection](../../internal/app/bot_background_access.go) share one MCP snapshot per submission. The worker intersects the role with any saved ceiling and checks delegation and read permissions in its independent registry. Only selected service methods supply virtual names. Worktrees, inspections and read-only tasks carry no MCP services. Invocation still checks service liveness.

On December 14, 2026, a temporary Go overlay combined three MCP catalog sizes, two isolation choices, three task origins, three saved ceilings, three tool scopes and four required-tool inputs. With a fixed catalog, the aggregate hash of tool names, MCP identities, read-only flags and error messages matched across all 648 cases. For shared workspace resumes with unchanged ceilings, median selection time with 0, 32 and 256 simulated methods fell from 5.13, 33.97 and 389.69 µs to 1.75, 14.55 and 108.08 µs respectively. Each measurement used three runs and excluded discovery, toolbox creation and model execution. The [regression test](../../internal/app/bot_background_access_test.go) uses a local MCP service to compare role permissions, saved ceilings and bound methods.

[Background execution bindings](../../internal/app/delegation/binding.go) sample MCP services once per check. New workers and live grant changes compute only the current binding. Resume also derives compatible bindings for lower approval modes from the same service digest, keeping the workspace, rules, grants and tools fixed. Admission, execution and live authority changes each resample services. An unreadable permission store yields no reusable binding.

[Regression tests](../../internal/app/delegation/binding_test.go) compare four historical digests. A temporary Go overlay measured allocations per binding check in `full` mode. With no MCP tools, allocations fell from 47 to 15 for a new worker and from 47 to 38 on resume. With 32 tools from one simulated service, resume allocations fell from 628 to 232. All three runs gave the same counts. Removing the simulated service changed all three bindings on the next check. These measurements exclude network, model and task execution.

```sh
go test -count=1 -run '^Test(BackgroundBindingsPreserveSavedAuthority|RunningBackgroundWorkerFollowsSessionApprovalChanges|BackgroundSnapshotResumesSameAttemptHistoryAfterApprovalUpgrade|BackgroundResumeUsesCanonicalDemandWithoutRetainedRuntimeHistory|CapturedToolSetDoesNotFollowReplacementOrExpansion)$' ./internal/app/delegation ./internal/app ./extension/mcp
```

After checking the workspace and permission binding, the [worker](../../internal/app/bot_background_worker.go) [commits](../../session/subagent.go) plan ownership, isolation, Git baselines, tool scope and result references with the attempt record. Rejected validation leaves the previous attempt intact. New tasks that fail during setup still retain a diagnostic plan record. Permission expansions during execution still require persistence before use.

On December 14, 2026, a temporary Go overlay counted `replaceSessionManifest` calls for the original sequence of setters and the combined commit. First attempts went from five replacements to one for shared workspaces and six to one for snapshots. Resuming a completed task with unchanged settings took one replacement in both paths. Recovery after interruption went from two to one. These counts cover manifest replacement during attempt registration only. End-to-end latency was not measured.

```sh
go test -count=1 -run '^Test(BackgroundSetupCommitsOnceWithAttempt|BackgroundBeginCanRetryFailedManifest|BackgroundResumeUsesCanonicalDemandWithoutRetainedRuntimeHistory|BackgroundSnapshotResumesSameAttemptHistoryAfterApprovalUpgrade|BackgroundAutomaticIsolationAndSavedWorkspace)$' ./session ./internal/app
```

For a single fresh local inspection on the first step, the example now passes only `{"tool_scope":"inspect"}`. The agent forwards the original request. The [workspace planner](../../internal/app/bot_background_workspace.go) honors the role's isolation policy and otherwise uses the current workspace. Explicit workspace requests still apply within the role's limits. New tasks with dependencies, report inputs or a fork source require explicit isolation.

The [background isolation preflight](../../internal/worktree/automatic.go) checks for a Git working tree and a committed HEAD before admitting a new isolated task. Explicit and role-required worktrees also require the current directory in HEAD and allow local changes. Snapshots check the index and allow new directories. An unavailable requested checkout fails admission without switching to shared access. Shared and resumed tasks skip new-checkout checks. Execution still validates the actual checkout and snapshot after queueing.

[Regression tests](../../internal/app/bot_background_isolation_test.go) cover non-Git directories, repositories without a commit, role-required isolation and cancellation. A temporary Git wrapper counted processes during automatic selection at a repository root. The count fell from 8 to 7 with a clean tree and from 15 to 7 with one modified tracked file. Explicit isolation now incurs an admission check. The counts exclude execution and do not measure end-to-end latency.

The [integration test](../../runtime/standard/background_test.go) drives two overlapping requests with a scripted provider and real file reads. Both tasks retain their original prompts, see uncommitted changes and use batch review. They finish in reverse order. This tests runtime behavior given the single-field submission. Live model selection of that submission remains unmeasured.

On December 14, 2026, the [tool](../../tools/task/tool_background.go), [Bot](../../internal/app/bot_background_origin.go) and [Runtime admission](../../runtime/internal/background/admission.go) began sharing review policy values and the input limit. [Taskbridge](../../tools/taskbridge/task.go) checks fork conflicts. Each entry point still validates its inputs and keeps its own omission semantics.

| Case | Behavior |
| --- | --- |
| New work with no review policy | The model tool defaults to batching. A direct Runtime submission defaults to immediate delivery. |
| Resume with no review policy | Inherit the previous policy. The tool rejects an explicit empty string. |
| Fork with after | The tool rejects an explicit empty array and reports null as a type error. A Go host checks the decoded dependency count. |
| Shared reports | At most eight inputs and dependencies combined. Check again after adding a missing fork source. |

The task_submit definition had 12 fields and 2,739 bytes before and after the change. Its SHA-256 prefix was `196eeb28c660`. A temporary comparison covered 2,800 combinations of review policy, isolation, fork, resume, dependencies and input count. The aggregate hash of parsed specifications and error messages matched. The following permanent tests cover field count, argument boundaries and cleanup.

The [task receipt](../../runtime/internal/background/state/receipts.go) owns admitted metadata. The queue retains execution and release callbacks. Completion, cancellation, stop, dependency failure and shutdown use [releaseWorkLocked](../../runtime/internal/background/management.go). Preserve callbacks for retry if persisting a dependency failure fails.

In the [dependency regression test](../../runtime/internal/background/recovery_test.go), two tasks become blocked and one becomes runnable. Snapshot writes for this phase fell from three to one. The scheduler resolves the cascade before committing each session. Only a successful commit updates live receipts, releases resources and schedules blocked events in task history order. A failed write leaves other sessions free to commit. Execution admission still requires a separate commit.

[Dependency resolution](../../runtime/internal/background/management.go) checks history once, then propagates new failures to unresolved dependents only if both exist. Each newly blocked task enters the queue at most once. A temporary comparison of 5000 randomized graphs matched prior task states and within-session event order. The [128-task benchmark](../../runtime/internal/background/dependency_bench_test.go) includes snapshot assembly and excludes disk writes. Across three runs, median time fell from 1104 µs to 94 µs for a reverse chain and from 135 µs to 98 µs for branches. A forward chain took about 95–96 µs. Reverse-chain allocations increased from 218 KB to 233 KB per operation. Waiting alone still allocated zero bytes.

The [queue reason](../../runtime/internal/background/scheduling_test.go) is saved with submission or dependency resolution. With all slots occupied and the same concurrency limit, submission and the first dispatch pass together write one snapshot instead of two. Dispatch rechecks available slots and persists a reason update only when it changes. A failed save preserves the earlier receipt for retry. Other windows read the last committed reason.

The [snapshot builder](../../runtime/internal/background/store.go) substitutes a single task or demand while copying session history in order. Updates fail if the receipt is missing. First admission can still append a new task. [Review claims and settlement](../../runtime/internal/background/coordinator.go) share delivery field updates. Every selected review must be present and eligible at claim time. Settlement skips replaced or stopped tasks. Live worker progress survives storage writes.

On amd64, `unsafe.Sizeof` measured 1,168 bytes per `backgroundEntry` before this change and 968 after it. These figures exclude referenced objects and allocator overhead.

```sh
go test -count=1 -run '^Test(InspectionWorkspaceDefaults|BackgroundDependenciesRequireExplicitWorkspace|SuperAgentBackgroundRealBotAndAutomaticReview)$' ./internal/app ./runtime/standard
go test -count=1 -v -run '^TestSubmit(ToolSurface|DependencyBoundaries)$' ./tools/task
go test -run '^TestDependencyCascade' -bench '^BenchmarkDependencyCascade$' -benchmem -benchtime=200ms -count=3 ./runtime/internal/background
go test -race -count=1 ./runtime/internal/background ./runtime/internal/scheduler
```

## Request budgets and history compaction

[Session setup](../../internal/app/bot_session.go) supplies `Config.Compaction` when creating the context manager. The session ID, policy, host and command handler are resolved when used. A failed backup stops the attempt before the summarizer runs. The app forwards the same [compaction events](../../agent/contextmgr/compaction.go) to the host and uses only the start and terminal events for policy hooks. Batches and retries share one event ID. Terminal callbacks receive a bounded cleanup context even after cancellation.

Only a committed history replacement clears read receipts and invalidates skill indexes. Dropping stale hints alone can replace history without calling the model or emitting summary events. The [summary stream](../../agent/contextmgr/manager.go) uses the model and window captured together. Edits and model switches invalidate the candidate before another batch, retry or commit. Completed calls still count against the run budget. In the [model-switch regression](../../agent/contextmgr/summary_test.go), switching windows during batch two previously allowed four calls and a stale commit. The same input now stops after two calls and preserves history.

```sh
go test -exec="sh '$PWD/scripts/test-home.sh'" -race -count=10 -shuffle=on -run '^Test(CompactionPolicyAndHost|ModelSwitchStopsSummaryRetry|SummaryBatchFailureIsAtomic|CompactionEmitsBeforeStream|BackupFailurePrevents|AfterCompactionRunsWhenOnly)' ./agent/contextmgr ./internal/app
```

The [context manager](../../agent/contextmgr/request_budget.go) shortens archived retrieval previews using the larger of the complete request overflow and the automatic compaction threshold excess. `Remaining()` returns -1 for every overflow, so its magnitude cannot size a checkpoint. Each rebuilt request goes through deferred-result checks and output fitting.

In a 60000-token window with an 8000-token deficit, both a normal request and a fixed-output handoff used to invoke the summarizer once each. Both now fit without summarization and retain the original transcript.

[Delivery planning](../../agent/delivery.go) and [model admission](../../agent/internal/llmstream/llmstream.go) reuse the estimate for unchanged messages and tool definitions. Switching to tool-free delivery creates a fresh request. Every attempt still checks live token availability. Check call capacity again after compaction.

[Automatic compaction](../../agent/contextmgr/compaction.go) checks deferred results and the threshold before copying history and the compaction strategy. Manual summarization can still restore deferred results below the threshold. [Shortening archived previews](../../agent/contextmgr/working_set.go) changes only the token cost of tool content. Subtract those savings from the provider estimate and use the updated local estimate as a floor. An unchanged checkpoint skips the full history estimate.

[Tool pairing](../../agent/contextmgr/working_set.go) indexes names by message position and validates call IDs within each batch. This index can cost more than a sparse map when few messages are tool results. Validating 256 single-tool batches reduced allocations per operation from about 31.2 KB to 13.5 KB. Pruning takes the first 240 Unicode code points of candidate text and copies the history prefix only on the first replacement. Keeping both 384 KiB records reduced allocations from about 3.15 MB to 1.54 KB per operation. Figures are medians of three [local benchmark runs](../../agent/contextmgr/prune_test.go) with fixed pruning decisions.

Local medians over five benchmark runs follow. The first case uses 512 short messages. The other cases use 24 archived tool batches and a one-token deficit. Timings exclude model calls.

| Case | Before | After |
| --- | ---: | ---: |
| Automatic compaction check below threshold | 182 µs, 393264 B | 28 µs, 0 B |
| Only shell logs, no eligible previews | 385 µs | 4.6 µs |
| Shorten the oldest read preview | 871 µs | 508 µs |

[Summary batch planning](../../agent/contextmgr/internal/compaction/batches.go) estimates fixed prompts and framing once. It accumulates text starting with the heading and rounds at the batch level. Each actual request still undergoes a full budget check with the preceding summary. A temporary comparison matched the old batches, fragments and errors across 144 inputs. For 600 mixed Chinese and English tool records in a 16000-token window, the median of three local runs fell from 129.6 ms to 3.76 ms and allocated bytes per plan from 180.5 MB to 4.02 MB. The benchmark excludes model calls.

[Request preparation](../../agent/contextmgr/request_budget.go) shares the encoded tool definitions between prefix hashing and token estimation within each projection. One pass counts message content, framing and tool call IDs. Rebuilding after checkpointing or compaction encodes tools again so a callback that expands a schema cannot bypass admission. Dispatch still checks the live balance. In a [local benchmark](../../agent/contextmgr/request_budget_test.go) with 64 tool definitions, the median of three runs fell from 259723 to 173926 bytes and from 277 to 145 allocations per operation. The benchmark excludes model calls.

```sh
go test -run '^$' -bench '^Benchmark(SettledHistory|PrunerPreview|ToolBudgetProjection)$' -benchmem -benchtime=100ms -count=3 ./agent/contextmgr
go test -run '^TestSummaryBatch' -bench '^BenchmarkSummaryBatchPlanning$' -benchmem -benchtime=300ms -count=3 ./agent/contextmgr/internal/compaction
go test -run '^$' -bench '^Benchmark(WarmAutoCompaction|WorkingSetCheckpoint)$' -benchmem -benchtime=300ms -count=5 ./agent/contextmgr
go test -count=1 -run 'Test(WarmCompactionStillChecksDeferredResults|WorkingSetCalibrationAfterMultiplePreviews|WorkingSetCoversRequestDeficitBeforeSummary|PlannedInputStillChecksLiveBudget|DeliveryReservePreservesToolResultAndJSON)$' ./agent/contextmgr ./agent/internal/llmstream ./agent
```

[Background step planning](../../internal/app/delegation/profile.go) and execution share [ResolveTokenBudget](../../agent/budget/tokens.go). Planning reads the effective limit without creating a temporary ledger. An explicit zero role limit clears inheritance. The host ceiling still applies and wins ties. [Resuming queued demands](../../runtime/internal/background/inbox.go) and nesting contexts both use the smaller positive ceiling.

With an inherited limit, local step planning went from 112 bytes in two allocations to zero allocations. Median time across five runs fell from 170 ns to 89 ns. This benchmark excludes task execution.

```sh
go test -run '^Test(ResolveTokenBudget|TokenCeilingCannotBeRelaxed|BackgroundBudget.*|OtherWindowResumesDemandUnderSubmittingRole)$' -bench '^BenchmarkBackgroundBudget$' -benchmem -benchtime=200ms -count=5 ./agent/budget ./internal/app/delegation ./runtime/internal/background
```

## Tool output and execution receipts

The [main agent](../../agent/tools.go) and [worker](../../agent/subagent/tools.go) share [tool events and history messages](../../agent/internal/toolpolicy/toolpolicy.go). Start and block events carry the original batch index in memory. A pre-dispatch block has no completion event. A refusal inside the executor closes the started call. Both retain the non-execution record. Completion events copy the evidence so observers cannot modify transcript receipts.

[Preview checks](../../tools/executor/executor_preview.go) determine the displayed text and target. A delegated target's own `_preview` cannot override the prepared text. Previewing grants no execution authority. The main agent owns interaction, Compose and plan feedback. Workers enforce role limits, observe sequential waits and keep rejected handoff arguments out of events and result messages.

Go callers of `subagent.RunConfig.OnToolCall` and `Executor.SetPreviewDecisionFn` use `func(protocol.StepEvent)`. The separate `ToolCallEvent` type and preview argument map are gone. The [host](../../internal/app/delegation/run.go) stamps the task and attempt identity.

```sh
go test -exec="sh $PWD/scripts/test-home.sh" -run '^Test(ToolStartUsesPreparedPerCallPreviews|PreviewReportsResolvedTarget|ToolBatchKeepsBlockedAndDispatchedResultsInOrder|CompletionProtocolRejectionPreservesEffectiveToolIdentity|CancelledSequentialCallNeverInvokesTool)$' ./agent ./agent/subagent ./tools/executor
```

[Permission retries](../../tools/executor/executor_permission.go) use the capability scope shown and accepted in the combined prompt. The caller no longer passes a separate preapproval flag. The runner checks cancellation, policy and file targets before retrying and repeats these checks after persisting a grant. Only a physical invocation creates another receipt.

[Cancellation regressions](../../tools/executor/dispatch_boundary_test.go) cancel inside the approval callback before returning approval. Initial approval leaves no saved rule or execution. A late escalation approval preserves the first blocked receipt and the cancellation cause without persisting a grant or starting another invocation. Both tests failed on the previous implementation. They cover late replies only. They do not test revoking committed grants or rolling back a running tool.

[Workspace approval tests](../../tools/executor/workspace_approval_test.go) cover both one-time and remembered approvals. When cancellation precedes the reply, the runner stops at the workspace stage without adding a session root or saving a project grant. Preview and execution share path normalization and keep separate argument copies. The display label of a two-file diff stays outside path resolution.

```sh
go test -count=10 -run '^Test(ModeChangeDuringFileLockStopsBeforeCheckpoint|LexicalAskSurvivesCanonicalAllow|DiffCanonicalInputStillHonorsPathDeny|CancelledWorkspaceApprovalDoesNotGrantAccess|FilePolicyPathsKeepCallerArguments|CancelledCommandApprovalDoesNotSaveRule|CancellationDuringEscalationPreservesOnlyFirstReceipt|ReceiptsIdentifyPhysicalRetriesAndPreserveRawFacts|PrivilegedRetryRejectsChangedFileTargetBeforeRemembering|PreApprovalDoesNotCoverBroaderActualRequest)$' ./tools/executor
```

The [executor](../../tools/executor/executor_execute_one.go) shares the success path for ordinary execution and approved retries. Each physical invocation keeps its own receipt. Preserve file cache invalidation, display diffs, read receipts and process state on both paths.

Compare target keys, paths and prefixes in order before and after workspace resolution. Recheck policy if the targets change. A deny on the resolved path stops the call. An allow on that path preserves any explicit approval requirement on the alias. Locks and checkpoints share the bound canonical path. After acquiring the lock, the runner [checks cancellation, target bindings and policy](../../tools/executor/executor_execute_one.go) before checkpoint capture and again before invocation. Calls without a checkpoint run this check only before invocation. The built-in `write` and `edit` tools [invalidate old read receipts and cached lines](../../tools/execution/mutation_output.go) when they publish new bytes, including when a subsequent durability check fails. Unchanged content keeps its cache. The executor no longer evicts entries by tool name.

[Tool result admission](../../agent/contextmgr/history.go) reuses the original rendered text. The transcript retains the original up to its own limit. Evidence records the `VisibleHash` of the actual model input. An oversized result can use a shorter preview only after artifact authorization succeeds and the preview fits. Deferral still checks artifact ownership and access.

Across five local runs, creating a context manager and adding a 12000-byte tool result with an artifact and execution receipt went from a median of 65857 bytes in 28 allocations to 28427 bytes in 16 allocations. The benchmark excludes artifact creation and tool execution.

```sh
go test -count=1 -run '^Test(ExecutorCacheFollowsPublishedFileChanges|ExecutorCheckpointsWriteBeforeMutation|DiffCanonicalInputStillHonorsPathDeny|DiffBindsSecondInputAcrossApproval|ApprovalRejectsFileTargetChangedWhileWaiting)$' ./tools/executor
go test -run '^TestArtifactEvidenceAtPreviewBoundary$' -bench '^BenchmarkArtifactAdmission$' -benchmem -benchtime=200ms -count=5 ./agent/contextmgr
go test -race -count=1 ./tools/core ./tools/executor ./agent/contextmgr/...
```

## Compose record sources and TSV column order

Compose passes the dispatcher, the remaining-call query and tool signatures as QuickJS function arguments during setup. When a header is present and passes validation, the host passes it directly to the TSV formatter. Scripts use `tools` to access these features. Assigning to the former `__compose*` globals cannot change the budget or header.

[Single and batch calls](../../tools/compose/tools.js) share one encoding and dispatch function. Batches return an ordered list of `{output}` or `{error}` rows. A single call throws only when the row has its own `error` property. An empty string is a successful output.

[Named scripts](../../tools/compose/vm.go) receive a string through the QuickJS function call API. Input stays separate from source code. Inline code receives no arguments. Named scripts default to an empty string unless `input_pattern` requires an explicit matching input. Source and input each have an 8192-byte limit.

[Script execution and return decoding](../../tools/compose/records.go) share one source list per invocation. JavaScript getters can call tools when reading `answer` and `record`. Save sources only after both fields decode successfully. Ordinary scripts skip source tracking.

[Column reordering](../../tools/compose/internal/table/table.go) reuses one row of cell views after validating row widths. Keep redaction before reordering and final validation before saving. Across 2700 temporary combinations of headers, cells, line endings and row counts, the aggregate SHA-256 prefix for output, counts and errors remained `2aeeab40f0bd`. In a local benchmark with 12000 rows and three columns, allocations per reorder fell from 12004 to 4 and allocated bytes from about 1.07 MB to 0.49 MB.

Reordering now validates each row while writing to an in-memory buffer. Diagnostics refer to the original row and column. Any error discards the partial output. Across 15120 temporary cases the aggregate SHA-256 prefix for output, counts and errors remained `30dcaca116da`. In five local runs with 12000 rows and three columns, median reorder time fell from 2.00 ms to 1.68 ms. Validation alone measured 0.64 ms before and 0.61 ms after with zero allocations.

[Source rechecks](../../tools/execution/record_sources.go) merge observations only when the requested path, resolved path and content version all match. Distinct aliases and versions remain separate. With 48 copies of one observation, median registration and recheck time over three runs fell from 335 µs to 24 µs and allocations per operation fell from 883 to 37. The benchmark excludes script execution and initial file reads.

```sh
go test -count=1 -run 'TestCompose(NativeArgumentsAndBatch|NamedScript|ScriptConditions|TracksReadsDuringReturnDecoding|AnswerAndRecord|RecordHeader)$' ./agent
go test -bench '^Benchmark(OrderColumns|ValidateTSV|RepeatSource)$' -benchmem ./tools/compose/internal/table ./tools/execution
```

## Goal review and continuation accounting

[Process evidence](../../protocol/tool_evidence.go) supplies a common check for goal review, delivery counts and repeated lookups. Require a known zero exit and reject pending, unreadable, empty or contradictory test reports. A plain command can succeed without test metadata. Only an explicit passing test contributes to the delivery count. The goal audit still matches the requested command and test. A blocked checklist call in the same batch invalidates a command that must run alone. Delegated review continues to ignore checklist bookkeeping.

[Checklist review](../../agent/todo.go) reconciles failed updates first. Open work can carry over with `GOAL NEXT` or `GOAL REVIEW`. A `GOAL DONE` answer still goes through checklist review. Checklist corrections and goal continuations have separate budgets.

[Goal commands](../../internal/app/bot_goal.go) and the menu share action availability and argument requirements. Editing a private copy keeps invalid commands from clearing a pending continuation. The command handler checks the mode and saves the change before starting a run.

[Progress and acceptance](../../internal/app/bot_goal_evidence.go) use the same foreground receipt. Run and call IDs must be present. The run, call, tool and input hash must match the current event. A child receipt cannot advance the parent goal. A new test failure can inform another attempt, while an empty poll earns no progress. An explicit check takes precedence over delegation. Delegation also requires a report ending in `GOAL DONE`. Starting another work tool revokes approval. A later successful receipt requires another review.

[Regression cases](../../internal/app/bot_goal_test.go) cover both modes, missing IDs, marker conflicts and tool event ordering. With a successful receipt, `GOAL REVIEW` still requests human review and `GOAL NEXT` clears the receipt before checking continuation eligibility. Progress, attempt limits and host commit results still govern continuation.

[Tool events](../../agent/tools.go) carry the original zero-based position of each start or block in the batch. The [event field](../../protocol/protocol.go) stays local to synchronous observers and is excluded from JSON. A blocked work call invalidates acceptance for that batch in either order. A fresh standalone check can still succeed. The same validity flag covers parallel calls during explicit command acceptance and failed siblings during delegated acceptance. A matching receipt from a failed batch can still show progress.

Review determines why a requested continuation stopped. At the attempt limit the outcome is `budget_limited`. Below it, a repeated attempt without new progress yields `blocked`. Neither consumes another attempt. Closeout preserves this decision unless a higher priority failure pauses the goal or a late preservation issue requires review.

[Goal review](../../internal/app/bot_goal_review.go) determines whether more work is needed. The two host paths account for continuations at different points.

- Within a run, the [agent](../../agent/turn.go) triggers `OnGoalRetry` when it accepts a goal correction with a work step available. The host then increments the count, resets progress and notifies the UI. Reserved delivery still permits review.
- For scheduled runs, a successful closeout records the count alongside `PendingFrom`. Interruptions, partial results, checkpoint failures, superseded answers and missing run identities consume no allowance. The [foreground scheduler](../../runtime/internal/foreground/run.go) rechecks session, role and goal before starting. The count tracks approved continuations. A user may revoke one before the next model call.

```sh
go test -count=1 -run 'Goal|Checklist|Todo|EmitStartCallbacksMarksBlockedCalls' ./agent ./internal/app
cd evals && python3 -m unittest discover -s tests -p 'test_goal*.py'
```

## Delivery and recovery call limits

[Request preparation](../../agent/delivery.go) decides whether the current request can continue work. [Answer review](../../agent/turn.go) checks the checklist, preserved files and goal in order. When retries are available, the first correction takes priority. Reserved delivery still audits all three. Reserved delivery and final synthesis share the Stop decision and discard rejected drafts while preserving the reason.

A scripted model calls a tool once and enters reserved delivery. Previously, an empty answer, leaked tool markup and a policy rejection each triggered a third model call. All three now stop after two calls and one tool execution. The first two return an incomplete response error. Rejection retains the policy reason. With the same unanswered tool history and ample budget, a rejected first draft ends `ReceiptOnly` while `ResumeWork` can still revise it.

During reserved delivery, advisory Stop hints cannot trigger a revision. The answer still goes through normal review. The [receipt-only regression](../../agent/delivery_test.go) reuses an existing tool result. When goal review requests more verification, the run reports `incomplete` and emits the original JSON in one chat event. The model runs once and no tools execute.

Normal answers, reserved delivery, Stop hook completion, the hint limit and final synthesis share the [checklist decision](../../agent/todo.go). An actionable plan that still requires work, or a failed sync that still needs reconciliation after two corrections, yields `incomplete` on closeout. A coordinator waiting for workers can still end a progress turn normally. The forced paths spend no checklist correction attempts. The JSON tests check that status travels separately from the answer. A new revision discards the draft's partial status and keeps the correction counts.

The [run summary](../../agent/loop.go) preserves the more specific `step_limit` when the step budget caused synthesis. Errors and cancellation retain priority. Stop hooks and synthesis recognize goal handoffs without invoking the goal callback or scheduling more work.

```sh
go test -count=1 -run '^Test(ForcedCloseoutReportsUnfinishedChecklist|GoalCorrectionDiscardsPartialDraftStatus|ReservedDeliveryCannotReopenWork|DeliveryAdvisoryHintKeepsFinalAnswer|ReceiptAdvisoryHintStillReviewsGoal|DeliveryRecoveryAfterReload|RecoveryFormatStopsAtTurnBoundaries|RejectedDraftRetryDependsOnDeliveryMode)$' ./agent
```

## Background notices and task lists

The [background service](../../runtime/internal/background/service.go) checks the coordinator, inputs and workers together. A transferred input still protects the session from deletion while local callers wait. Its new owner controls dispatch. Goal checks in another window use [durable receipts](../../runtime/internal/background/state/receipts.go) only while a scheduler owns the session. Queued and claimed inputs count as active. Recovered inputs awaiting manual resumption do not.

Workers that have finished can still hold a slot or be publishing an event. [Review selection](../../runtime/internal/scheduler/review.go) waits for release and checks the original budget binding. Explicit retry requires a failed, unsettled delivery. [Budget sharing and release](../../runtime/internal/background/coordinator.go) count workers that can still spend calls on the same budget across plans.

[Snapshot reads](../../runtime/internal/background/state/snapshot.go) treat an existing acknowledgement as final when the delivery field is empty, claimed or failed. Explicit stops and unknown states are preserved. This rule prevents reopening a settled notification. It cannot establish client receipt. An unacknowledged orphan claim still requires inspection before explicit retry.

```sh
go test -exec="sh $PWD/scripts/test-home.sh" -run '^Test(LocalActivityKeepsTransferredWaitersOutOfDispatch|GoalBusyFollowsRemoteOwnerAndReceipt|ReviewRetryRequiresIdleAttemptAndOriginalBudget|ReadLegacyDeliveryFlags|RecoveredClaimRequiresExplicitReviewRetry)$' ./runtime/internal/background ./runtime/internal/background/state
```

The [mode prompt](../../agent/mode/super_agent.md) now states when to yield for automatic delivery. Each new [acceptance receipt](../../internal/app/bot_background.go) keeps the plan, status and workspace details and drops 101 bytes of repeated instructions. The fixed prompt grows by 53 bytes. With one copy of the mode prompt and two new receipts, the combined text shrinks by 149 UTF-8 bytes. Requests without a receipt pay the extra 53 bytes. Historical receipts remain unchanged. The [scripted integration test](../../runtime/standard/background_test.go) counts the yield instruction in the model request after each of two submissions in one session.

An interruption can precede the first execution attempt. The [notice](../../runtime/internal/background/result/notice.go) directs the coordinator to verify authorization and check for resumable saved context when the user asks to continue. Only newly delivered interruptions trigger this instruction, once per notice. The scheduler, saved reports and resume checks are unchanged.

```sh
go test -count=1 -run '^Test(SuperAgentBackgroundRealBotAndAutomaticReview|InterruptedTaskReviewExplainsHowToContinueExistingTask|InterruptedNoticeDoesNotPromiseSavedContext|FollowUpGuidanceUsesOnlyCurrentResultsAndSurvivesBudget|DeliveryGuidanceFollowsCurrentPlan)$' ./runtime/standard ./runtime/internal/background ./runtime/internal/background/result
```

[Receipts](../../runtime/internal/background/state/evidence.go) recover evidence counts from saved reports. [GroupReview](../../protocol/task_evidence.go) aggregates tasks, delivery status and evidence for both notices and lists. A dependency test keeps the task list independent of receipt storage. The notice applies the same session, group and role checks to selected results and inventory. Selected results count toward group totals and have no duplicate inventory row.

The [current report](../../protocol/task_evidence.go) becomes visible after an attempt has started and settled. The task list clears stale report fields before aggregation and pagination while preserving attempt history. Tests with recorded rows alone cover queued, waiting for dependencies, running, waiting for approval, waiting for a reply, blocked before start and interrupted before start. The last two cases previously contributed one stale pass and one file each. Both counts now stay at zero.

New complete reports store only the details. Only clipped previews need separate totals from the original report. Existing snapshots require no migration. When legacy counts conflict with a complete report, notices, background task queries and group totals use the complete report. Failed checks remain visible even when the notice has no remaining body budget. These are worker claims. Execution receipts remain separate.

The [scheduler](../../runtime/internal/scheduler/review.go) selects reports matching the first eligible report’s plan and live budget instance before applying the 16-report limit. The coordinator no longer filters the batch again. In a test with 32 reports alternating between two budgets in one plan, simulated claims fell from four rounds (8, 12, 8, 4) to two (16, 16). The test measures batch counts only. Model latency and cost remain unmeasured. Todo wait counts use the same session, group and role checks as notices. Active tasks from other roles still count toward global activity.

The [delivery recovery test](../../runtime/internal/background/coordination_regression_test.go) starts from an unconfirmed claim. A read-only observer shows the failure reason and leaves the claim on disk. The session owner persists the failure. The coordinator runs zero times automatically and once on explicit retry. The worker result stays intact. A missing receipt leaves publication uncertain, so check the conversation before retrying. A second case runs a scripted Runner in a child process. It exits with code 73 after the foreground runtime records `EventRunDone` with the expected reply and before the coordinator returns to settle the claim. Both cases share the same recovery assertions. Client receipt is outside this test.

A temporary comparison covered 2880 combinations of status, outcome, budget, text length, completeness and repeat count. The aggregate SHA-256 prefix for prompts and remaining bytes was `c619995950ae` before and after the change. When the budget runs out, the builder skips serialization and cloning while retaining the outcome, evidence counts and pinned read reference. The benchmark below measures only creating a notice and adding one report with zero budget left. Local allocations fell from 10790 to 592 bytes and from 9 to 4 allocations per operation.

```sh
go test -count=1 -run '^Test(RecordedResumeExcludesArchivedReport|CompleteReportOverridesStaleCounts|SnapshotStoresCountsOnlyForClippedReports|BackgroundTasksReconcileSavedEvidence|TaskListOmitsArchivedEvidenceDuringExecution)$' ./runtime/internal/{taskview,background/result,background} ./tools/task
go test -count=1 -run 'Test(PublishedReviewCrashBeforeReceipt|RecoveredClaimRequiresExplicitReviewRetry|ReviewLimitAppliesWithinOneBudget|ReviewUsesSameScopeForResultsAndInventory|SkippedReviewLeavesBudgetForExactFit)$' ./runtime/internal/background ./runtime/internal/background/result
go test -run '^$' -bench '^BenchmarkExhaustedNotice$' -benchmem ./runtime/internal/background/result
```

## Task activity and review counts

[Task lifecycle handling](../../client/tui/tasks.go) routes worker events and refreshes the task list and board. Worker approvals and questions reach the foreground, while worker status updates stay out of foreground counts. The summary uses the [shared task predicates](../../protocol/background.go). A dependency wait counts as queued and accepts subsequent running or interaction updates. A late update cannot reopen a terminal task. A new start or run snapshot can.

[Request rows](../../runtime/internal/taskview/page.go) and the [progress board](../../client/tui/super_board.go) use task activity directly, so changes to sort order cannot change activity counts. [Group review](../../protocol/task_evidence.go) counts pending and claimed reports together for display. Admission still distinguishes them. A failed delivery remains visible in task details without keeping a settled group on the progress board.

[Task pagination](../../runtime/internal/taskview/page.go) sorts references to read-only snapshots. Only tasks with scheduler or live updates need a merged row. Group review precedes search and paging. Each request occupies its first worker's position. Only requests on the requested page get a summary, which includes every worker in that group. Returned tasks and resolved details own their skills, dependencies, reported files and attempt records. Search uses the same UTF-8-safe 1,024-byte prompt prefix as the display.

In the [local benchmark](../../runtime/internal/taskview/project_test.go) with 256 completed tasks and 10 rows per page, allocations fell from about 210 KB to 40 KB per operation for individual tasks and from 212 KB to 43 KB for grouped requests. This measures projection and paging only. Storage reads and scheduling are outside the benchmark.

```sh
go test -run '^TestProjected' -bench '^BenchmarkProjectTaskPage$' -benchmem -benchtime=200ms -count=3 ./runtime/internal/taskview
go test -count=1 -run '^Test(TaskSummaryTracksDependencyWaitThroughCompletion|WorkerEventsForwardOnlyInteractions|SuperBoardKeepsOnlyActiveWorkAndOpenReviews|RequestReviewCountsMatchWorkerStates|BatchStopOnlyOfferedForUnfinishedSessionWork)$' ./client/tui ./runtime/internal/taskview
```

## TUI task subscriptions and replay

For a foreground `task`, the [executor](../../tools/executor/executor_batch.go) records the child ID, attempt ID, sequence and first terminal status in [ToolEvidence.Task](../../protocol/tool_evidence.go). The parent call ID, executor identity and delivery error remain separate. The live event, durable transcript and [batch report](../../agent/task_batch.go) use the same observation. If saving a completed result fails, the summary retains completion and the detail reports delivery failure. The tool keeps the original model-facing headers.

[Live summaries](../../client/tui/tasks.go) and [transcript replay](../../runtime/standard/internal/viewmodel/messages.go) use the [same attempt selection, counts and error details](../../runtime/api/tasks.go). A queued resume supersedes the previous status. A delayed event from an older attempt cannot settle the new one. Earlier partial results remain visible. Only replay interprets fixed headers on old records without observations. Unidentified records stay separate and free-form text alone yields an unknown status.

The [live checklist](../../client/tui/components/processing/todos.go) selects the first blocked, in-progress or pending step in that order from the received snapshot. Markers inside titles and reasons are plain text. For a partial update in a task transcript, the card shows the first line of the latest successful receipt. The tool detail retains the original output.

[Handoff parsing](../../client/tui/internal/transcript/handoff.go) reads the current history page from newest to oldest. It matches replies by nonempty call ID within each exchange. Only the immediately following cached record can supply a reply across a page boundary. Incomplete attempts need a successful reply before a submitted summary replaces the saved result.

Press Enter in the overview to open [activity](../../client/tui/internal/taskpanel/activity.go), then Enter to inspect the selected tool. When the current history page contains handoffs, `?` shows results, rejection reasons and unconfirmed drafts. Handoffs do not count as tool calls. The first navigation away from the overview page preserves its records and cursor. Returning to the overview invalidates pending navigation requests. Only the latest page can evict live tool results.

Main and worker activity share [row sizing and paging](../../client/tui/components/process.go) and format only visible calls. Worker activity pins the selected call by ID and retains up to 2,048 calls. New calls count once on arrival even if browsing earlier pages evicts them. Polling adds any calls missed by the stream. The status card, activity view and inspector [resolve results in the same order](../../client/tui/internal/taskpanel/inspector.go). Current page results take precedence over saved cross-page results, then live completions or blocks, then previews. Even an empty completion replaces a preview.

[Status handling](../../client/tui/internal/taskpanel/stream.go) checks timestamps before adopting an attempt for a queued task. A start at or before the current snapshot advances only the replay cursor. The runtime and TUI use [StartAttempt](../../runtime/api/tasks.go) to switch execution details and clear the previous queue reason, delivery state and report. The scheduler then supplies delivery information for the new attempt. Live status and attempt changes invalidate outstanding list reads. Subsequent polls can still observe a new submission.

[Subscription management](../../client/tui/internal/taskpanel/subscription.go) cancels the previous subscription on exit, deletion, attempt switches and reconnection. Cross-session archives remain read-only. A disconnect preserves the replay cursor while polling continues. Each frame coalesces tool and text updates. Text alone refreshes only the output on the overview card. The activity view buffers text until the reader returns to the overview.

```sh
go test -exec="sh '$PWD/scripts/test-home.sh'" -count=10 -shuffle=on -run '^TestTask(Observation|SummaryResumes|HistoryUses|DeliveryFailure)' ./agent ./client/tui ./runtime/standard/internal/viewmodel
go test -exec="sh '$PWD/scripts/test-home.sh'" -count=1 -race ./client/tui/...
go test -exec="sh '$PWD/scripts/test-home.sh'" -count=10 -shuffle=on -run '^Test(Task|QueuedTask|Activity|MainStream|Process|RejectedTask|Paused)' ./client/tui/...
go test -exec="sh '$PWD/scripts/test-home.sh'" -run '^$' -bench '^BenchmarkTaskActivity' -benchmem -count=5 ./client/tui/internal/taskpanel
```

## Policy registration and state isolation

The [hook engine](../../agent/policy/hooks.go) keeps each definition, generation and private state together in registration order. Each evaluation takes references only to registrations at the current hook point. Replacement and removal retire the old registration. The engine checks registration and session validity before execution and again before committing state. Callbacks run outside the lock.

[Tool events](../../agent/policy/tools.go) share a field mapping. Audit records from other actors cannot satisfy local read or write authorization checks.

The table shows median allocations per evaluation over five local runs with 32 registered hooks. The pre-model callback returns immediately. Measurements include auditing.

| Hook point | Before | After |
| --- | ---: | ---: |
| Pre-tool, no matches | 5336 B in 10 allocations | 384 B in 5 allocations |
| Pre-model, one match | 8228 B in 41 allocations | 3278 B in 37 allocations |

```sh
go test -run '^$' -bench '^BenchmarkHookEvaluation$' -benchmem -count=5 -benchtime=200ms ./agent/policy
go test -race -count=1 ./agent/policy/... ./agent/decision ./agent/... ./tools/executor
```

## Session and checkpoint index

[Session saves](../../internal/app/bot_session.go) use [SnapshotIndex](../../session/checkpoint/checkpoint.go) to read the turn list and highest reserved number under one lock. Pruning and rewind preserve that number to prevent reuse after restart. The active manifest identifies its session. [Rewind](../../session/checkpoint/rewind.go) clears an active checkpoint only for the target session. Disk fields and manifest verification remain unchanged.

Read-only loading skips the deduplication map for strictly increasing numeric IDs. Legacy and unordered IDs retain their first occurrence in the original order, using exact string equality. The table gives local medians across five runs measuring in-memory index loading. Normal retention is 100 turns. The 1000-turn case is a stress test. Both sizes used one allocation before and after.

| Increasing turn IDs | Before | After |
| --- | ---: | ---: |
| 100 | 16.34 µs | 2.11 µs |
| 1000 | 1245.59 µs | 20.32 µs |

```sh
go test -run '^Test(SnapshotIndexPreservesOrderAndReservedNumbers|RewindReservesTurnNumberAcrossRestart|RewindPreservesOtherActiveSession|RetryRecoveryAfterCheckpointReadFailure|DeleteFailureRetainsActiveCheckpoint|RotateMessageFailureKeepsPreviousAnchorActive)$' -bench '^BenchmarkActivateCheckpointView$' -benchmem -benchtime=200ms -count=5 ./session/checkpoint
go test -race -count=1 ./session/checkpoint ./session ./internal/app
```

## Runtime, Bot and Agent callback lifetime

The [standard Bot](../../internal/app/bot_run.go) and [Agent Runner](../../runtime/agentrunner/agentrunner.go) use [HostOptions](../../agent/run_options.go) and one [host contract](../../protocol/protocol.go). Step events remain separate so the Bot can annotate goal progress before publication. Commands and compaction notifications still use the current operation’s host.

The [Agent](../../agent/agent.go) installs callbacks after acquiring run ownership and restores them before releasing it. Cancellation and rejected concurrent runs must preserve the original bindings. Only hosts implementing `RunTextResetter` can retract streamed text and replace it with normalized JSON. Append-only hosts retain the original stream. Both return the normalized answer to the caller.

The [admission path](../../runtime/internal/foreground/control.go) checks input before selecting a session. Goal continuations and coordinator turns acquire the session writer before execution so they can retry contention before claiming work. Interactive turns wait until local commands have been resolved. Each turn requests admission once, including when there is no cleanup callback. The writer is released on rejection and before a terminal event is published.

The [foreground runtime](../../runtime/internal/foreground/run.go) shares one [host](../../runtime/internal/runhost/host.go) between commands and model calls. Event publication, background submission and cancellation use the same run lease. Cancellation acquires the lease before reading the current session. A retained callback from a finished run cannot cancel a task with the same ID in a new session. The host receives only the background operations in `coordination.RunTasks`. The scheduler still checks session and role scope.

```sh
go test -count=10 -run '^Test(RunEventsShareLeaseAndIdentity|RunHostRejectsBackgroundCancellationAfterSessionSwitch|RunHostRejectsEventsAfterRunFinishes|BotSessionSwitchPublishesCompletePayload|ManagerCommandCanContinueToAgent|CancelDeadlineDefersTerminalUntilLeaseDrains|QueuedChildReleasesInteractionSlot|RetryBackgroundReviewDoesNotReplayWorker|BackgroundKeepsOriginOnSessionSwitch)$' ./runtime/internal/{runhost,foreground,background}
go test -count=10 -run '^Test(StreamResetCapabilityIsScopedToRun|CanceledRunRestoresOutputAndInteraction|RejectedRunDoesNotBindOrAbortOwner|CanceledCallbackRunNeverStarts|ReasonTextResponseStreamsAndClassifiesChat|ExplicitRunOptionsAreScoped|BindOutputRestoresPreviousCallbacks|BindInteractionRestoresPreviousCallbacks)$' ./runtime/agentrunner ./agent
go test -race -count=1 ./agent ./internal/app ./runtime/agentrunner ./runtime/standard ./runtime/internal/{runhost,foreground,background,runcontrol} ./protocol
```

## ACP, Headless and HTTP events

All three adapters use the same [event payload validation](../../runtime/internal/core/event_payload.go) and [lifecycle scenarios](../../internal/testutil/eventcontract/scenarios.go). ACP assigns invocation IDs only for known tool events and approval requests. HTTP validates known events before writing the SSE cursor. Headless preserves the handshake capability names and order while limiting management dispatch to callable methods.

[Headless background routing](../../adapter/headless/background_interactions.go) checks tasks in the bound session for both coordinator callbacks and worker interactions. Callbacks still require a recorded run and matching plan. Approvals and questions require a matching worker and any supplied attempt ID. Interrupts pass the run ID and source directly. A read error prevents routing even when partial results match, and session switching returns the error. [Regression tests](../../adapter/headless/background_interactions_test.go) cover reused IDs across sessions, stale attempts and partial read failures.

Headless checks for a JSON object directly and copies its bytes, preserving large integers. Missing input can use legacy argument text. Invalid or non-object input still yields `{}`. Across five local runs with an 8192-byte content field, median allocations per projection fell from 19486 bytes in 10 allocations to 9482 bytes in one allocation. Median time fell from 19.29 µs to 8.86 µs. The benchmark excludes transport and model execution.

```sh
go test -run '^Test(FutureToolEventDoesNotChangeInvocation|SSEValidatesBeforeWriting|SSELifecycleContract|TurnUpdatesCanonicalTextContract|SharedLifecycleContract|ToolInputObjectProjection|ManagementBusySteerAndShutdown|CapabilitiesAreNotControlMethods|ManagementCapabilitiesMatchIndividualServices)$' -bench '^BenchmarkToolInputProjection$' -benchmem -benchtime=200ms -count=5 ./adapter/headless ./adapter/acp ./adapter/http
go test -race -count=1 ./adapter/acp ./adapter/headless ./adapter/http ./runtime/internal/core ./runtime/integration
```

## Regression checks

On December 14, 2026, all 16 representative tests passed ten times each in the working tree. The full Go run passed 138 packages with 4888 top-level tests passing and 12 skipped. Race checks passed in 24 packages. The opening section summarizes separate live trials of dispatch and delivery.

```sh
go test -count=1 ./...
go test -race -count=1 ./agent/subagent/... ./agent ./internal/app ./agent/contextmgr/... ./client/tui/... \
  ./runtime/internal/background ./runtime/internal/runhost ./runtime/internal/foreground ./runtime/internal/taskview \
  ./tools/executor ./agent/budget ./agent/policy ./session ./session/checkpoint \
  ./adapter/acp ./adapter/headless ./adapter/http ./runtime/integration
go vet ./...
git diff --check
```

The full suite includes the [dependency test](../../internal/architecture/dependencies_test.go). For changes to model-visible protocols, prompts, budgets or scheduling behavior, repeat relevant cases from [harness](../../evals/suites/harness.json), [delivery](../../evals/suites/delivery.json) or [super-agent-mixed](../../evals/suites/super-agent-mixed.json) with fixed model settings, permissions, budgets and fresh workspaces. Compare delivery, explicit delegation, evidence retention, invalid calls, model calls and token usage per case. Record failed attempts and run IDs. A single run cannot establish a trend.
