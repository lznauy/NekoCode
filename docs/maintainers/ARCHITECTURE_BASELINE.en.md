# Architecture maintenance baseline

[简体中文](ARCHITECTURE_BASELINE.md) · [Overview](ARCHITECTURE.en.md) · [State ownership](ARCHITECTURE_BOUNDARIES.en.md)

This baseline records module maintenance boundaries, long-term invariants, and regression commands. Historical comparisons and live-model benchmarks live in [evals/docs/architecture-comparison.md](../../evals/docs/architecture-comparison.md) and [evals/docs/plan-overlap.md](../../evals/docs/plan-overlap.md).

## Module boundaries

| Module | Entry point | Invariants to preserve |
| --- | --- | --- |
| Super Agent & Todo | [agent/todo.go](../../agent/todo.go), [super_agent.md](../../agent/mode/super_agent.md) | Checklist updates and wait checks are scoped by `plan_id`; never mutate another plan or wait on another plan's active work. Sequential plans advance at most one new completion per call. |
| Subagent Handoff | [agent/subagent/internal/handoff/](../../agent/subagent/internal/handoff/) | Tool schema, decoding, and partial correction share one definition. Corrections may update only rejected fields without altering accepted evidence or exceeding 32 checks / 32 KiB. |
| Evidence | [protocol/task_evidence.go](../../protocol/task_evidence.go) | Full reports determine check counts; summary counts are stored separately only when previews are clipped. Model-facing `plan_id` and transport `group_id` remain consistent. |
| Agent Delivery & Recovery | [agent/delivery_recovery.go](../../agent/delivery_recovery.go) | Forced finalization never reopens model calls or regular tools. Formatting stays separate from streaming, and consecutive interruptions never reuse another request's format. |
| Goal Review | [internal/app/bot_goal_review.go](../../internal/app/bot_goal_review.go) | Stale receipts, same-batch failures, zero-test runs, and unread outputs cannot pass review. Evidence must bind to the current execution. |
| Background Scheduling | [runtime/internal/background/](../../runtime/internal/background/) | Slots are scheduled fairly per `(session, plan_id)`. Immutable result records (`background-results/`, 8 MiB max) and notification delivery state stay separate; crash recovery never replays committed runs. |
| Context Manager | [agent/contextmgr/](../../agent/contextmgr/) | Prefix fingerprints, compaction batching, and summary reserves stay aligned. Compaction backs up the manifest and active slot before replacing them, leaving `transcript.jsonl` intact. |
| Model Budget | [agent/budget/](../../agent/budget/) | Context window, call count, and token budget are enforced independently; regular calls never consume coordinator or handoff reserves. |
| Tool Runtime | [tools/executor/](../../tools/executor/) | Locks, permissions, sandbox, and checkpoints bind to authorized target paths. `BindInteractionMode` always restores the previous policy on exit. |
| Compose | [tools/compose/](../../tools/compose/) | Scripts receive raw inputs, keep in-script correction and pre-save validation, and test record formatting independently of the JS engine. |
| TUI Views & Panels | [client/tui/internal/taskpanel/](../../client/tui/internal/taskpanel/), [commandpanel/](../../client/tui/internal/commandpanel/) | Runtime owns active attempt and report truth. Late previews or dismissed panel callbacks never overwrite completed results or switched sessions. |
| Policy / Decision | [agent/policy/](../../agent/policy/) | Hooks check registration before execution and both session and registration on write-back; unregistered callbacks are skipped. |
| Session / Checkpoint | [session/](../../session/), [session/checkpoint/](../../session/checkpoint/) | Turn and checkpoint numbers advance under one lock and are never reused after rewind or restart. |
| Runtime / Bot / Agent | [runtime/internal/runhost/](../../runtime/internal/runhost/) | Commands and model turns share RunHost lifecycle; finished hosts cannot emit events or cancel newer session work. |
| ACP / Headless / HTTP | [adapter/](../../adapter/), [runtime/capabilities.go](../../runtime/capabilities.go) | Share payload validation while preserving protocol IDs, capability negotiation, and SSE cursor semantics. |

## Refactoring rules

1. **Split by duplicated decisions, not line count**: Identify rules decided in multiple places or forcing lockstep edits. Split files inside the package first; extract an `internal/` subpackage only when the rule runs and tests independently of its parent.
2. **Preserve safety and recovery checks**: Session, checkpoint, worktree, sandbox, and permission guards cover distinct failure modes and must remain behaviorally equivalent.
3. **Single source of truth**: Every new abstraction must remove a concrete duplicate decision; revert changes that only add forwarding layers or copy state.

## Regression checks

Run from the repository root with an isolated `HOME` so personal sessions are untouched:

```sh
go test -count=1 -exec="sh $PWD/scripts/test-home.sh" ./internal/architecture
go vet ./...
go test -exec="sh $PWD/scripts/test-home.sh" ./...
go test -race -exec="sh $PWD/scripts/test-home.sh" ./agent/... ./runtime/... ./internal/app/... ./client/tui/... ./tools/executor ./session/...
```
