# Choosing a work mode

[简体中文](INTERACTION_MODES.md)

| Mode | When to use it | Who does the work |
| --- | --- | --- |
| Standard | Day-to-day development, debugging and implementation. | The main agent can use tools directly or delegate. |
| Plan | Investigate, compare designs or draft acceptance criteria. | The main agent uses read-only tools. Shell commands, writes and delegation are blocked. |
| Super Agent | Coordinate background work and answer questions about known files. | The coordinator uses `read`, `edit` and `write` to integrate changes and resolve conflicts in the current workspace. On Linux with native sandbox support, it can run offline tests directly via `shell` with a read-only workspace. It delegates implementation, searches, independent reviews, commands requiring workspace writes or network access, and explicitly delegated work. |

Press Ctrl+O or enter `/mode` while the TUI is idle. You can also enter `/mode standard`, `/mode plan` or `/mode super-agent`. New sessions start in Standard. Restored and forked sessions keep their mode. `/plan <task>` applies to one turn. After approving a plan in persistent Plan mode, switch modes to implement it.

Mode, model and approval settings are independent. Full approval still respects tool restrictions and explicit deny rules. Wait for foreground runs and interactions to finish before switching. Background tasks stay with their original session and role. Return to that role in Super Agent mode for review. Select a supported mode before continuing a session with an unrecognized mode.

Super Agent treats new input as a separate request. Esc stops the foreground turn. For follow-ups, results, review retries and cancellation, see [Managing tasks](TASK_GUIDE.en.md). For tool bindings, dependencies and handoff, see [Mode implementation](../../developers/INTERACTION_MODES.en.md).
