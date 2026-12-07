# Architecture boundaries and state ownership

[简体中文](ARCHITECTURE_BOUNDARIES.md)

`protocol` defines neutral values and events. Bot and Agent stay independent of Runtime and clients. Runtime core depends on a runner and explicit service groups. `runtime/standard` and `runtime/agentrunner` connect domain implementations. Transports validate input and project events. `go test ./internal/architecture` checks local imports and off-platform files. [Module map](ARCHITECTURE.en.md)

## Runs, sessions and configuration

- Clients in one app share one runtime. The run lock protects callback binding and restoration. Models and tools inherit the earlier constructor or caller deadline. Steering replaces the current attempt and cancellation prevents subsequent attempts. `ExecutionIdentity` is observational. Each owner allocates its run, task or attempt ID. Identity grants no permissions.
- `ApplySessionSettings` snapshots, applies and rolls back under one mutation lock. Return rollback errors alongside the original error. Clone config before validation, write a private sibling temporary file, sync, close and rename. For a persistent model change, save before replacing the live config and agent.
- Session managers copy snapshots on input and output. v4 checks revision, appends the transcript and commits the manifest under a cross-process lock. Conflicts return `session.ErrSessionConflict`. `MutationCommitted()` distinguishes pre-commit and post-commit errors. Publish the actual binding and error after a committed change. Restore usage by replacing totals and resetting the turn baseline.
- `connect.FileStore` compares each IM channel’s `_revision` under a file lock. Refresh a stale snapshot for the same channel. Other channels can commit independently. Background execution, notification and review have separate state. [Subtask handoff](../developers/AGENT_HARNESS.en.md) · [A2A lifecycle](A2A.en.md)

## Model context, sampling and compaction

Shared providers take per-call `RequestOptions` for output and reasoning overrides. Each physical request gets its own call ID. Main agents, subtasks and compaction share `llm.ReadStream`. A late normal completion cannot overwrite truncation or refusal. Text deltas are previews. Replace them with confirmed messages by ID and deliver the true terminal result after retraction.

`PrepareRequest` and automatic compaction share a pressure threshold. Under pressure, first try an artifact checkpoint that needs no model call, then summary compaction and a final budget check. Preserve the prefix otherwise. Validate deferred replacements as one net size change before committing. Back up the manifest and active slot before summary commit. Preserve the original active context on failure. Allow up to 250 ms for trailing usage after cancellation.

Compaction preserves the current user turn and paired tool calls. Pack the old archive and messages chronologically. Split oversized records on character boundaries and identify their original digest. Allow up to eight batches and eight physical calls, including empty-response retries. Each batch must return a complete nonempty `<summary>`. Check revision and candidate budget under lock before committing. Cancellation, concurrent input, overflow or malformed output leaves context uncommitted while actual calls remain metered.

## Files and processes

Read evidence is scoped to the executor, workspace and file version. Editing an existing file requires that executor’s valid read. Reread a missing path before recreating it. Rewind checks the whole target batch and containing directories before mutation and reports actual changes on failure. Shell, external editors and MCP have independent side effects. Directory observations, artifact paths or other agents’ reads cannot authorize writes.

The registry owns managed processes. Wait/watch waits for output or exit events. Cancelling the call ends the wait only. Record a known exit code, wait timeout, observation failure and unknown process state distinctly. The process owner handles close and explicit stop.

## Execution evidence and references

The executor creates a receipt for a physical tool call. Permission denial, mode rejection and pre-dispatch cancellation record non-execution separately. Previews, denials and synthetic terminal updates cannot create successful receipts. Transport events carry delivery snapshots and the transcript owns the canonical record. Report execution, history persistence and recording outcomes separately. `evidence_incomplete` marks a gap and cannot authorize replay.

Only bounded references to tasks, skills, artifacts and recent receipts enter the model context. `evidence` reads execution records. `context_refs` looks up admitted skills and OutputStore artifacts by original sequence. Recheck scope and current read permissions on lookup. A ready skill means the host accepted its full text. Deferred, failed, incomplete or absent metadata cannot imply ready. Lookup does not verify comprehension, test success or unchanged file contents. [Tool queries](../developers/TOOL_GUIDE.en.md)

Preserve source, field and reason for Policy, Profile and Skill loading failures. Distinguish valid, optional-missing and invalid entries. Exercise concurrency, legacy data, cancellation, storage failure and partial commit through real entry points in regression tests. Adapters use existing events and public DTOs.
