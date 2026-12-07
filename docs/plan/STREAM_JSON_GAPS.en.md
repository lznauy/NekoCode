# Remaining Headless protocol work

[简体中文](STREAM_JSON_GAPS.md)

See the [protocol reference](../developers/STREAM_JSON.en.md) for current `nekocode-headless/2` behavior. The following work remains open.

| Area | Contract to define |
| --- | --- |
| Background work | Unify shell and subtask IDs, views, per-task cancellation and event draining after the turn. |
| Queue priority | Define priority insertion, starvation protection and cancellation/shutdown interactions on top of FIFO. |
| Tool scope | Declare allow/deny sets per connection and enforce them consistently for subtasks and extensions. |
| Per-run budgets | The connection already limits call count. See [run budgets](RUN_BUDGET.en.md) for per-run and per-attempt step/token finalization. |

Deferred candidates include dynamic MCP management, document and external tool_result input, append-only history input, directed subtask delivery, and schema output and retries on persistent connections. Keep independent versioning and cross-provider synthetic streams. Exclude simulated provider events or costs, host injection of prompts or extensions, and approval-time parameter or permission rewriting.
