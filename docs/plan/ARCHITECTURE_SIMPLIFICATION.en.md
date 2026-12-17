# NekoCode architecture simplification

[简体中文](ARCHITECTURE_SIMPLIFICATION.md) · [Plans](README.en.md) · [Current architecture](../maintainers/ARCHITECTURE.en.md) · [State ownership](../maintainers/ARCHITECTURE_BOUNDARIES.en.md)

**Proposal based on the working tree on 2026-12-16.** Give each fact a clear owner so that live execution, history replay and recovery interpret it consistently. Preserve the directory structure, user workflows, model-facing tool contracts and independent harness checks.

## Problem

The remaining work covers plan resumption, goal acceptance and delivery recovery. Share a decision when its inputs, timing and failure consequences match. List summaries, historical snapshots and execution receipts can each retain the data they need.

The maintenance baseline covers [foreground tasks and replay](../maintainers/ARCHITECTURE_BASELINE.en.md#tui-task-subscriptions-and-replay), [context compaction and request budgets](../maintainers/ARCHITECTURE_BASELINE.en.md#request-budgets-and-history-compaction), [tool events and receipts](../maintainers/ARCHITECTURE_BASELINE.en.md#tool-output-and-execution-receipts) and [background scheduling](../maintainers/ARCHITECTURE_BASELINE.en.md#background-notices-and-task-lists).

At proposal time, the main Go module on Linux amd64 contained 173 packages and 6,308 functions and methods. Of these, 33 have cyclomatic complexity above 30. The counts include examples and Go scripts and exclude test functions, the separate evaluation module and the website. Complexity guides inspection. Acceptance depends on eliminating duplicate decisions and demonstrating behavior.

## Ownership

| Concern | Decision owner | Consumers |
| --- | --- | --- |
| Execution and evidence | The executor records execution, rejection and receipts. Workers submit reports. | Agent evaluates progress, Goal verifies acceptance, clients display results. |
| Plans and delivery | Agent decides whether the current plan can close. App verifies and persists the session goal. | Runtime coordinates notifications and resumptions. Clients show outstanding work. |
| Background tasks | The Runtime scheduler owns admission, execution ownership, notification claims and settlement. Session stores attempt records. | The Runtime task view reconciles saved records, live events and admissions. |
| Context | Context Manager owns request fit, compaction decisions and commits. | App provides backups, policy notifications and cleanup. Model budgets track requests and tokens separately. |
| Clients | Runtime supplies task facts, hosts encode their protocols, and the TUI owns selection, scrolling, folding and localization. | Clients can cache data and apply incremental updates. Missing events trigger a Runtime refresh. |

Follow the [dependency rules](../../internal/architecture/dependencies_test.go). Agent and Bot stay independent of Runtime. Clients have no direct access to scheduler internals. Extend existing contracts only with values that consumers need. The design requires no additional coordinator, general event bus or task store.

## Design decisions

### Plan resumption, goal acceptance and delivery recovery

The [overlap regressions](../../evals/docs/plan-overlap.md#切换清单后仍按原请求核对派发记录) cover checklist switches and dispatch ownership. Retest cross-plan writes, repeated resumes and duplicate delivery with the same model and budget. Distinguish necessary independent answers from redundant calls.

[Goal review](../maintainers/ARCHITECTURE_BASELINE.en.md#goal-review-and-continuation-accounting) now shares the process success rule. Check interruptions, persistence failures and new changes after review. Forced closeout must keep tools disabled. Recovery must avoid automatic resends after a crash between publication and persistence.

## Scope boundaries

| Area | Behavior to preserve and reasons to revisit |
| --- | --- |
| App / Bot, foreground Runtime, CLI, ACP, Headless, HTTP, Connect | Keep composition roots and host capabilities. Correct shared rules if hosts disagree on event meaning. |
| Handoff, Evidence, Goal, Todo, Model Budget | Retain field-level repairs, evidence scope, plan snapshots and separate budgets. Expand scope only for reproducible duplication or misclassification. |
| Session, Checkpoint, Worktree, sandbox and permissions | Preserve revision checks, file identity, isolation, revocation and crash recovery regardless of branch counts. |
| Compose, Policy, Decision, Provider, MCP, A2A, Skills, Roles, Index, LSP, file tools | Keep extension boundaries. Any proposed abstraction should identify an existing duplicate decision it would remove. |
| Evaluations, tests, documentation and website | Share repeated fixtures while retaining distinct failure cases. Leave website and build directories unchanged. |

## Acceptance and stopping criteria

Replay identical inputs and event sequences before and after the change. For intended fixes, reproduce the old behavior and specify the corrected assertion. Explain every other difference, especially model-visible content, tool execution counts, stop reasons and persisted results.

| Scenario | Pass condition |
| --- | --- |
| Live display, replay, pagination and restart | Known attempt identities and terminal outcomes agree. Partial, failed and unknown remain distinct. Language changes or marker-like text cannot alter new records. |
| Out-of-order, repeated or missing events and overlapping plans | Old events cannot reopen settled attempts. Refresh reconciles with authoritative records. Todo updates and claims respect plan ownership, with no duplicate delivery. |
| Compaction and recovery | Exercise failed backup, cancellation, concurrent edits, no change and successful commit. Check callback counts, revision, receipt invalidation and actual usage. |
| Tools and handoff | Verify batch order, rejection, execution counts and evidence ownership. Repairs cannot overwrite validated fields. Exhaustion cannot reopen ordinary tools or spend the coordinator reserve. |
| Goal and delivery | Stale receipts, sibling failures, zero selected tests or incomplete test output cannot establish success. Forced delivery cannot call the model again. |

Run these checks from the repository root with isolated test homes.

```sh
go test -count=1 -exec="sh $PWD/scripts/test-home.sh" ./internal/architecture
go test -exec="sh $PWD/scripts/test-home.sh" ./...
go test -race -exec="sh $PWD/scripts/test-home.sh" ./agent/... ./runtime/... ./internal/app/... ./client/tui/... ./tools/executor ./session/...
go vet ./...
(cd evals && go test -exec="sh $PWD/../scripts/test-home.sh" ./...)
```

For changes visible to the model, follow the [overlapping-plan evaluation](../../evals/docs/plan-overlap.md) with the same model, tasks, budgets and repeat count. Compare completion, cross-plan interference, repeated resumptions, duplicate deliveries and call cost. Report fixed traces and live-model outcomes separately and flag untested behavior.

Stop refactoring an area when duplicate decisions are gone, each remaining check protects a distinct failure case and the relevant scenarios pass. Withdraw changes that only move files, add forwarding layers or store another copy of a fact. After delivery, document the resulting contract in the [maintenance baseline](../maintainers/ARCHITECTURE_BASELINE.en.md) and remove completed items from this plan.
