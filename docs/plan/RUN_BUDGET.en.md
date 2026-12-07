# Per-run and subtask budgets

[简体中文](RUN_BUDGET.md)

Give each main run and child attempt its own ordinary-step and cumulative-token budget. Resume creates a new attempt with new limits. Connection-level call counts and per-request context windows remain independent. [Connection budget](../developers/STREAM_JSON.en.md)

## Configuration and accounting

- Inject `Limits{MaxSteps, MaxTokens}`. Main runs default to 150 steps, with zero tokens meaning unlimited. Profile `max_steps` accepts 1–200 and inherits when omitted or zero. Omitted `max_tokens` inherits, explicit zero uncaps the attempt and negative values are invalid.
- Count ordinary loop iterations as steps. Track actual model usage for retries, compaction and finalization. Check remaining capacity before a call, then charge prompt and completion tokens. Conservatively estimate missing usage and mark it estimated. Replace estimates when actual usage arrives. Parent aggregation must avoid double-charging.
- The last admitted call may exceed the cap. Report actual usage and overage. Inject per-turn reminders through transient `ExtraMessages` without changing the stable system prompt or persisted history. Compaction does not reduce cumulative consumption.

## Exhaustion, rollout and acceptance

At the step limit, stop ordinary tools. If tokens remain, allow one controlled finalization with tool-free synthesis for the main agent or only `nekocode_submit_result` for a child. Once tokens are exhausted, deliver valid existing text or a partial result with unfinished work and reason, without another paid summary call. Distinguish `step_limit` from `token_limit` and retain the actual blocking reason and full snapshot when both apply.

Implement step limits, reminders and finalization first, then charge ordinary requests, retries, compaction and finalization to the token ledger. Finally expose actual usage, budget source and terminal state. Test step boundaries, missing usage, overshoot, cancellation, resume and independent child accounting. Verify reminders preserve prompt prefixes and history for both executors.
